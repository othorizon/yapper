package server

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/assets"
	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/buildinfo"
	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/mcp"
	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/organize"
	"github.com/blurt/team-server/internal/projectevents"
	"github.com/blurt/team-server/internal/proxy"
	"github.com/blurt/team-server/internal/releases"
	"github.com/blurt/team-server/internal/reports"
	"github.com/blurt/team-server/internal/scheduler"
	"github.com/blurt/team-server/internal/storage"
	"github.com/blurt/team-server/internal/users"
	"github.com/blurt/team-server/internal/vocab"
	"github.com/blurt/team-server/internal/webui"
)

// App wires all services and background workers for the Blurt Cloud Team server.
type App struct {
	Config   *config.Config
	Pool     *pgxpool.Pool
	Auth     *auth.Service
	Users    *users.Service
	Storage  *storage.Service
	Assets   *assets.Pipeline
	Proxy    *proxy.Service
	Collab   *collab.Service
	Organize *organize.Service
	Memory   *memory.Service
	Reports  *reports.Service
	// Scheduler runs timed jobs; Tick runs one round at a given time.
	Scheduler *scheduler.Scheduler
	Vocab     *vocab.Service
	Releases  *releases.Service
	MCP       *mcp.Server
	Router    chi.Router
}

// NewApp constructs and connects all services and HTTP routes.
func NewApp(cfg *config.Config, pool *pgxpool.Pool, ossStore storage.ObjectStore, logger *slog.Logger) *App {
	if ossStore == nil {
		ossStore = storage.NewOSSV4Client(cfg.OSSRegion, cfg.OSSEndpoint, cfg.OSSBucket, cfg.OSSAccessKeyID, cfg.OSSAccessKeySecret)
	}
	authSvc := auth.NewService(cfg, pool)
	userSvc := users.NewService(cfg, pool)
	storeSvc := storage.NewService(pool, ossStore, cfg.OSSPrefix, cfg.OSSPresignTTL)
	assetPipe := assets.NewPipeline(pool, ossStore, cfg.OSSPrefix, cfg.AssetWorkers, logger)
	proxySvc := proxy.NewService(pool, userSvc, assetPipe)
	collabSvc := collab.NewService(pool)
	collabSvc.SetStorage(storeSvc)
	collabSvc.SetHandoffConfig(authSvc, cfg.PublicBaseURL, cfg.HandoffTokenTTL)
	collabSvc.SetPublicBaseURLFunc(func() string { return cfg.PublicBaseURL })
	storeSvc.SetSharedFileChecker(collabSvc.CanUserAccessSharedFile)
	orgSvc := organize.NewService(pool, proxySvc, collabSvc, storeSvc, cfg.OrganizeWorkers, logger)

	hsClient := memory.NewHTTPClient(cfg.HindsightBaseURL)
	memSvc := memory.NewService(pool, hsClient, proxySvc, assetPipe, collabSvc, memory.Options{
		WindowIdle:    cfg.MemoryWindowIdle,
		WindowMaxSpan: cfg.MemoryWindowMaxSpan,
		StartWorkers:  cfg.MemoryWorkerEnabled,
	}, logger)
	reportSvc := reports.NewService(pool, proxySvc, collabSvc, memSvc, reports.Options{
		Timezone:     cfg.TeamTimezone,
		FinalizeHour: cfg.DailyReportFinalizeHour,
	}, logger)
	sched := scheduler.New(reportSvc, logger)
	if cfg.MemoryWorkerEnabled {
		sched.Start()
	}
	vocabSvc := vocab.NewService(pool, cfg.MemoryWorkerEnabled, logger)
	proxySvc.SetVocabularyLookup(vocabSvc.ModelWords)
	sched.SetTeamVocab(vocabSvc)   // nightly team vocabulary pass (#17)
	sched.SetProjectPurger(memSvc) // retries deleted projects' memory purge (#15)

	memSvc.SetVocabHook(vocabSvc.IngestCandidates)
	assetPipe.SetRetractHook(memSvc.RetractOrReindexDoc)
	// A take goes into the client's current project only when the speaker can write there.
	assetPipe.SetProjectAccess(func(ctx context.Context, uid uuid.UUID, pid string) bool {
		acc, err := collabSvc.ResolveProjectAccess(ctx, uid, pid)
		return err == nil && acc.CanWrite()
	})
	collabSvc.SetMemoryHooks(memSvc.EnqueueItemSync, memSvc.EnqueueProjectSync)
	collabSvc.SetOverviewEnabledHook(reportSvc.EnsureOverview)
	collabSvc.SetProjectDeletedHook(memSvc.EnqueueProjectPurge)
	// Moves and deletes are recorded as project events, dated in the team timezone;
	// the scheduler consumes them.
	events := projectevents.NewRecorder(reportSvc.Location())
	assetPipe.SetEventRecorder(events)
	collabSvc.SetEventRecorder(events)

	// Desktop app updates (docs/design/updates.md)
	releaseSvc := releases.NewService(ossStore, authSvc, releases.Options{
		Prefix:        cfg.OSSReleasesPrefix,
		PublicBaseURL: cfg.PublicBaseURL,
		PresignTTL:    cfg.OSSPresignTTL,
		JWTSigningKey: cfg.JWTSigningKey,
	}, logger)

	mcpSrv := mcp.NewServer(collabSvc, storeSvc)
	mcpSrv.SetMemoryAndReports(memSvc, reportSvc)

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(corsMiddleware)

	build := buildinfo.Get()
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":                true,
			"hindsight_enabled": memSvc.Enabled(),
			"time":              time.Now().UTC().Format(time.RFC3339),
			// which source this deploy runs (internal/buildinfo): the image's GIT_COMMIT build arg
			"commit":   build.Commit,
			"built_at": build.BuiltAt,
		})
	})

	// Internal metered LLM/Embedding proxy for Hindsight Sidecar (authenticated via HINDSIGHT_INTERNAL_TOKEN)
	proxySvc.RegisterInternalRoutes(r, cfg.HindsightInternalToken, cfg.DefaultEmbeddingModel)

	// Public OIDC & auth endpoints
	authSvc.RegisterPublicRoutes(r)

	// Release downloads authenticate themselves: a signed ticket (Sparkle may download
	// after the access token expired) or the usual Bearer/cookie.
	releaseSvc.RegisterDownloadRoute(r)

	// Authenticated member API routes (JWT Bearer or Web Session Cookie)
	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireUser)
		authSvc.RegisterProtectedRoutes(pr)
		userSvc.RegisterMemberRoutes(pr)
		proxySvc.RegisterRoutes(pr)
		assetPipe.RegisterRoutes(pr)
		storeSvc.RegisterRoutes(pr)
		collabSvc.RegisterRoutes(pr)
		orgSvc.RegisterRoutes(pr)
		reportSvc.RegisterRoutes(pr)
		vocabSvc.RegisterMemberRoutes(pr)
		releaseSvc.RegisterRoutes(pr)

		// Admin-only routes
		pr.Group(func(ar chi.Router) {
			ar.Use(auth.RequireAdmin)
			userSvc.RegisterAdminRoutes(ar)
			assetPipe.RegisterAdminRoutes(ar)
			vocabSvc.RegisterAdminRoutes(ar)
			collabSvc.RegisterAdminRoutes(ar)
			reportSvc.RegisterAdminRoutes(ar)
		})
	})

	// Streamable HTTP MCP endpoint authenticated by personal `blt_mcp_...` Bearer token
	r.Group(func(mr chi.Router) {
		mr.Use(authSvc.RequireMCPToken)
		mcpSrv.RegisterRoutes(mr)
	})

	// Scoped Agent HTTP API authenticated by temporary `blt_ho_...` Bearer token (no MCP required)
	r.Group(func(ar chi.Router) {
		ar.Use(authSvc.RequireHandoffToken)
		collabSvc.RegisterAgentRoutes(ar)
	})

	// Short token-authenticated hand-off note and attachment redirect routes (`/h/{token}...`)
	collabSvc.RegisterPublicHandoffRoutes(r)

	// Embedded Admin & Member Web Portal (SPA); unmatched /api/* and /h/* routes return JSON 404.
	// Using NotFound preserves chi's 405 Method Not Allowed on real /api/* endpoints.
	spa := webui.SPAHandler()
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/h/") || r.URL.Path == "/h" {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
			httpx.WriteError(w, http.StatusNotFound, "not_found", "endpoint not found")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "endpoint not found")
			return
		}
		spa.ServeHTTP(w, r)
	})

	return &App{
		Config:    cfg,
		Pool:      pool,
		Auth:      authSvc,
		Users:     userSvc,
		Storage:   storeSvc,
		Assets:    assetPipe,
		Proxy:     proxySvc,
		Collab:    collabSvc,
		Organize:  orgSvc,
		Memory:    memSvc,
		Reports:   reportSvc,
		Scheduler: sched,
		Vocab:     vocabSvc,
		Releases:  releaseSvc,
		MCP:       mcpSrv,
		Router:    r,
	}
}

// Close gracefully stops background workers.
func (a *App) Close() {
	if a.Scheduler != nil {
		a.Scheduler.Stop()
	}
	if a.Vocab != nil {
		a.Vocab.Stop()
	}
	if a.Memory != nil {
		a.Memory.Stop()
	}
	if a.Organize != nil {
		a.Organize.Stop()
	}
	if a.Assets != nil {
		a.Assets.Stop()
	}
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, X-Blurt-Take-Id, X-Blurt-Source-Type, X-Blurt-Stage, X-Blurt-Job, X-Blurt-App-Name, X-Blurt-App-Bundle, X-Blurt-Project-Id, X-Yapper-Take-Id, X-Yapper-Source-Type, X-Yapper-Stage, X-Yapper-Job, X-Yapper-App-Name, X-Yapper-App-Bundle, X-Yapper-Project-Id")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

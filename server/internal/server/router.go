package server

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/assets"
	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/mcp"
	"github.com/blurt/team-server/internal/organize"
	"github.com/blurt/team-server/internal/proxy"
	"github.com/blurt/team-server/internal/storage"
	"github.com/blurt/team-server/internal/users"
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
	MCP      *mcp.Server
	Router   chi.Router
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
	storeSvc.SetSharedFileChecker(collabSvc.CanUserAccessSharedFile)
	orgSvc := organize.NewService(pool, proxySvc, collabSvc, storeSvc, cfg.OrganizeWorkers, logger)
	mcpSrv := mcp.NewServer(collabSvc, storeSvc)

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(corsMiddleware)

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"time": time.Now().UTC().Format(time.RFC3339),
		})
	})

	// Public OIDC & auth endpoints
	authSvc.RegisterPublicRoutes(r)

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

		// Admin-only routes
		pr.Group(func(ar chi.Router) {
			ar.Use(auth.RequireAdmin)
			userSvc.RegisterAdminRoutes(ar)
			assetPipe.RegisterAdminRoutes(ar)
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

	// Embedded Admin & Member Web Portal (SPA)
	r.Handle("/*", webui.SPAHandler())

	return &App{
		Config:   cfg,
		Pool:     pool,
		Auth:     authSvc,
		Users:    userSvc,
		Storage:  storeSvc,
		Assets:   assetPipe,
		Proxy:    proxySvc,
		Collab:   collabSvc,
		Organize: orgSvc,
		MCP:      mcpSrv,
		Router:   r,
	}
}

// Close gracefully stops background workers.
func (a *App) Close() {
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
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, X-Blurt-Take-Id, X-Blurt-Source-Type, X-Blurt-Stage, X-Blurt-Job, X-Yapper-Take-Id, X-Yapper-Source-Type, X-Yapper-Stage, X-Yapper-Job")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

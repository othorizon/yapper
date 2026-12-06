package releases

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

// Store is the part of storage.ObjectStore the release endpoints need.
type Store interface {
	ObjectGetter
	Configured() bool
	PresignGetWithParams(key string, ttl time.Duration, params map[string]string) (string, error)
}

// Authenticator is the part of auth.Service the download endpoint needs.
type Authenticator interface {
	AuthenticateUser(r *http.Request) (*auth.Principal, *auth.AuthError)
	ActiveUser(ctx context.Context, uid uuid.UUID) (*auth.Principal, *auth.AuthError)
}

// Options configures the release endpoints.
type Options struct {
	Prefix        string        // R, e.g. "prod/releases"
	PublicBaseURL string        // absolute URLs in the appcast and tauri answers
	PresignTTL    time.Duration // lifetime of the OSS URL a download redirects to
	JWTSigningKey string        // ticket key is derived from it
}

// Service answers update checks and download requests from OSS manifests.
type Service struct {
	store     Store
	authn     Authenticator
	reader    *Reader
	ticketKey []byte
	baseURL   string
	ttl       time.Duration
	now       func() time.Time
	log       *slog.Logger
}

// NewService builds the release endpoints.
func NewService(store Store, authn Authenticator, opts Options, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		store:     store,
		authn:     authn,
		reader:    NewReader(store, opts.Prefix),
		ticketKey: TicketKey(opts.JWTSigningKey),
		baseURL:   strings.TrimRight(opts.PublicBaseURL, "/"),
		ttl:       opts.PresignTTL,
		now:       time.Now,
		log:       logger,
	}
}

// RegisterRoutes mounts the update-check endpoints. Mount them behind auth.RequireUser.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Get("/api/v1/releases/latest", s.handleLatest)
	r.Get("/api/v1/releases/appcast.xml", s.handleAppcast)
	r.Get("/api/v1/releases/tauri", s.handleTauri)
}

// RegisterDownloadRoute mounts the download endpoint, which authenticates itself
// (ticket or user), so it must NOT be behind auth.RequireUser.
func (s *Service) RegisterDownloadRoute(r chi.Router) {
	r.Get("/api/v1/releases/download/{channel}/{build}/{file}", s.handleDownload)
}

// DownloadPath is the relative download URL of one file.
func DownloadPath(channel, build, file string) string {
	return "/api/v1/releases/download/" + channel + "/" + build + "/" + url.PathEscape(file)
}

// ticketURL is the absolute download URL carrying a fresh ticket for uid.
func (s *Service) ticketURL(uid uuid.UUID, channel, build, file string) string {
	t := MintTicket(s.ticketKey, uid, channel, build, file, s.now().Add(TicketTTL))
	return s.baseURL + DownloadPath(channel, build, file) + "?t=" + url.QueryEscape(t)
}

// latestRelease loads the build the channel's latest.json names for platform.
// It returns nil when OSS is not configured or nothing is published.
func (s *Service) latestRelease(ctx context.Context, channel, platform string) (*Release, error) {
	if !s.store.Configured() {
		return nil, nil
	}
	l, err := s.reader.Latest(ctx, channel)
	if err != nil || l == nil {
		return nil, err
	}
	build, ok := l.Platforms[platform]
	if !ok {
		return nil, nil
	}
	rel, err := s.reader.Release(ctx, channel, build)
	if err == nil && rel == nil {
		s.log.Warn("releases: latest.json names a build without release.json", "channel", channel, "platform", platform, "build", build)
	}
	return rel, err
}

// channelParam reads ?channel=, defaulting to stable. It writes 400 and returns false when invalid.
func channelParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	c := strings.TrimSpace(r.URL.Query().Get("channel"))
	if c == "" {
		return ChannelStable, true
	}
	if !ValidChannel(c) {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_channel", "channel must be stable or dev")
		return "", false
	}
	return c, true
}

// archParam reads ?arch=. It writes 400 and returns false when it is missing or unknown.
func archParam(w http.ResponseWriter, r *http.Request, def string) (string, bool) {
	a := strings.TrimSpace(r.URL.Query().Get("arch"))
	if a == "" {
		a = def
	}
	switch a {
	case ArchARM64, ArchX86_64, ArchUniversal:
		return a, true
	}
	httpx.WriteError(w, http.StatusBadRequest, "invalid_arch", "arch must be arm64, x86_64 or universal")
	return "", false
}

func requirePrincipal(w http.ResponseWriter, r *http.Request) (*auth.Principal, bool) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
	}
	return p, ok
}

func (s *Service) writeUnavailable(w http.ResponseWriter, err error) {
	s.log.Error("releases: manifest read failed", "error", err)
	httpx.WriteError(w, http.StatusInternalServerError, "releases_unavailable", "release information is unavailable")
}

package releases

import (
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/httpx"
)

// LatestResponse is the body of GET /api/v1/releases/latest.
type LatestResponse struct {
	Channel   string                    `json:"channel"`
	Platforms map[string]LatestPlatform `json:"platforms"`
}

// LatestPlatform is one platform's current build on the web download page.
type LatestPlatform struct {
	Version     string           `json:"version"`
	Build       string           `json:"build"`
	PublishedAt time.Time        `json:"published_at"`
	Notes       string           `json:"notes"`
	Artifacts   []LatestArtifact `json:"artifacts"`
}

// LatestArtifact is one downloadable file; DownloadURL is relative (the session cookie covers it).
type LatestArtifact struct {
	Arch        string `json:"arch"`
	Kind        string `json:"kind"`
	File        string `json:"file"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	DownloadURL string `json:"download_url"`
}

// TauriResponse is the 200 body of GET /api/v1/releases/tauri (Tauri updater dynamic server format).
type TauriResponse struct {
	Version   string `json:"version"`
	Notes     string `json:"notes"`
	PubDate   string `json:"pub_date"`
	URL       string `json:"url"`
	Signature string `json:"signature"`
}

func (s *Service) handleLatest(w http.ResponseWriter, r *http.Request) {
	if _, ok := requirePrincipal(w, r); !ok {
		return
	}
	channel, ok := channelParam(w, r)
	if !ok {
		return
	}
	out := LatestResponse{Channel: channel, Platforms: map[string]LatestPlatform{}}
	for _, platform := range []string{PlatformMacOS, PlatformWindows} {
		rel, err := s.latestRelease(r.Context(), channel, platform)
		if err != nil {
			s.writeUnavailable(w, err)
			return
		}
		if rel == nil {
			continue
		}
		lp := LatestPlatform{
			Version:     rel.Version,
			Build:       rel.Build,
			PublishedAt: rel.PublishedAt,
			Notes:       rel.Notes,
			Artifacts:   []LatestArtifact{},
		}
		for _, a := range rel.Artifacts {
			if a.Platform != platform {
				continue
			}
			lp.Artifacts = append(lp.Artifacts, LatestArtifact{
				Arch:        a.Arch,
				Kind:        a.Kind,
				File:        a.File,
				Size:        a.Size,
				SHA256:      a.SHA256,
				DownloadURL: DownloadPath(channel, rel.Build, a.File),
			})
		}
		if len(lp.Artifacts) > 0 {
			out.Platforms[platform] = lp
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) handleAppcast(w http.ResponseWriter, r *http.Request) {
	p, ok := requirePrincipal(w, r)
	if !ok {
		return
	}
	channel, ok := channelParam(w, r)
	if !ok {
		return
	}
	arch, ok := archParam(w, r, "")
	if !ok {
		return
	}
	rel, err := s.latestRelease(r.Context(), channel, PlatformMacOS)
	if err != nil {
		s.writeUnavailable(w, err)
		return
	}
	var item *appcastItem
	if rel != nil {
		if a, found := rel.Find(PlatformMacOS, KindDMG, arch); found {
			item = &appcastItem{rel: rel, art: a, url: s.ticketURL(p.UserID, channel, rel.Build, a.File)}
		}
	}
	body, err := renderAppcast(channel, item)
	if err != nil {
		s.writeUnavailable(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Service) handleTauri(w http.ResponseWriter, r *http.Request) {
	p, ok := requirePrincipal(w, r)
	if !ok {
		return
	}
	channel, ok := channelParam(w, r)
	if !ok {
		return
	}
	arch, ok := archParam(w, r, ArchX86_64)
	if !ok {
		return
	}
	clientBuild := r.URL.Query().Get("build")
	if !ValidBuild(clientBuild) {
		clientBuild = "000000000000"
	}
	rel, err := s.latestRelease(r.Context(), channel, PlatformWindows)
	if err != nil {
		s.writeUnavailable(w, err)
		return
	}
	// Builds are fixed-width digits, so string order is numeric order.
	if rel == nil || rel.Build <= clientBuild {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	a, found := rel.Find(PlatformWindows, KindNSIS, arch)
	if !found {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, TauriResponse{
		Version:   rel.Version,
		Notes:     rel.Notes,
		PubDate:   rel.PublishedAt.UTC().Format(time.RFC3339),
		URL:       s.ticketURL(p.UserID, channel, rel.Build, a.File),
		Signature: a.TauriSignature,
	})
}

func (s *Service) handleDownload(w http.ResponseWriter, r *http.Request) {
	channel := chi.URLParam(r, "channel")
	build := chi.URLParam(r, "build")
	file := chi.URLParam(r, "file")
	if r.URL.RawPath != "" { // chi matched on the escaped path
		if f, err := url.PathUnescape(file); err == nil {
			file = f
		}
	}

	// Authenticate first, so an unauthenticated caller learns nothing about what exists.
	// A valid ticket wins over a stale Authorization header.
	ticket := r.URL.Query().Get("t")
	authed := false
	if ticket != "" {
		if uid, err := VerifyTicket(s.ticketKey, ticket, channel, build, file, s.now()); err == nil {
			if _, aerr := s.authn.ActiveUser(r.Context(), uid); aerr != nil {
				aerr.Write(w)
				return
			}
			authed = true
		}
	}
	if !authed {
		if _, aerr := s.authn.AuthenticateUser(r); aerr != nil {
			if ticket != "" && aerr.Status == http.StatusUnauthorized {
				httpx.WriteError(w, http.StatusUnauthorized, "invalid_ticket", errBadTicket.Error())
				return
			}
			aerr.Write(w)
			return
		}
	}

	if !ValidChannel(channel) || !ValidBuild(build) || !ValidFileName(file) || !s.store.Configured() {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	rel, err := s.reader.Release(r.Context(), channel, build)
	if err != nil {
		s.writeUnavailable(w, err)
		return
	}
	if rel == nil {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	if _, listed := rel.File(file); !listed {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	signed, err := s.store.PresignGetWithParams(ArtifactKey(s.reader.prefix, channel, build, file), s.ttl, map[string]string{
		"response-content-disposition": `attachment; filename="` + file + `"`,
	})
	if err != nil {
		s.log.Error("releases: presign download failed", "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "presign_failed", "could not prepare the download")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, signed, http.StatusFound)
}

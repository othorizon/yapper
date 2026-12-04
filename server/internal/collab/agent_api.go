package collab

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterAgentRoutes mounts the scoped temporary-token Agent HTTP API (caller wraps with auth.RequireHandoffToken).
func (s *Service) RegisterAgentRoutes(r chi.Router) {
	r.Get("/api/v1/agent/handoff", s.handleAgentGetHandoff)
	r.Get("/api/v1/agent/items/{id}", s.handleAgentGetItem)
	r.Post("/api/v1/agent/items/{id}/report", s.handleAgentReportItem)
	r.Patch("/api/v1/agent/items/{id}", s.handleAgentUpdateItem)
}

type agentAttachmentLink struct {
	FileID      string `json:"file_id"`
	Kind        string `json:"kind,omitempty"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	DownloadURL string `json:"download_url"`
	ExpiresAt   string `json:"expires_at"`
}

type agentItemEnvelope struct {
	Item            *Item                 `json:"item"`
	CanWrite        bool                  `json:"can_write"`
	AttachmentLinks []agentAttachmentLink `json:"attachment_links"`
}

func isHumanTerminalState(state string) bool {
	return state == "done" || state == "discarded"
}

func isAgentAllowedPatchState(state string) bool {
	switch state {
	case "in_progress", "to_verify", "todo":
		return true
	default:
		return false
	}
}

func (s *Service) presignItemAttachments(ctx context.Context, userID uuid.UUID, it *Item) ([]agentAttachmentLink, []resolvedAttachment, string) {
	links := make([]agentAttachmentLink, 0, len(it.Attachments))
	resolved := make([]resolvedAttachment, 0, len(it.Attachments))
	var expStr string
	if s.storage == nil {
		return links, resolved, expStr
	}
	ttl := s.storage.DefaultPresignTTL()
	expStr = time.Now().UTC().Truncate(time.Second).Add(ttl).Format(time.RFC3339)
	for _, att := range it.Attachments {
		if strings.TrimSpace(att.FileID) == "" {
			continue
		}
		dlURL, rec, err := s.storage.PresignDownloadWithTTL(ctx, userID, att.FileID, ttl)
		if err != nil {
			continue
		}
		fname := strings.TrimSpace(att.Filename)
		if fname == "" {
			fname = rec.Filename
		}
		links = append(links, agentAttachmentLink{
			FileID:      att.FileID,
			Kind:        att.Kind,
			Filename:    fname,
			ContentType: rec.ContentType,
			DownloadURL: dlURL,
			ExpiresAt:   expStr,
		})
		var voiceURL, voiceFilename string
		if vfid := strings.TrimSpace(att.VoiceFileID); vfid != "" {
			if vURL, vRec, vErr := s.storage.PresignDownloadWithTTL(ctx, userID, vfid, ttl); vErr == nil {
				voiceURL = vURL
				voiceFilename = vRec.Filename
				links = append(links, agentAttachmentLink{
					FileID:      vfid,
					Kind:        "voice",
					Filename:    voiceFilename,
					ContentType: vRec.ContentType,
					DownloadURL: vURL,
					ExpiresAt:   expStr,
				})
			}
		}
		resolved = append(resolved, resolvedAttachment{
			Ref:           att,
			Filename:      fname,
			ContentType:   rec.ContentType,
			URL:           dlURL,
			VoiceURL:      voiceURL,
			VoiceFilename: voiceFilename,
		})
	}
	return links, resolved, expStr
}

func (s *Service) handleAgentGetHandoff(w http.ResponseWriter, r *http.Request) {
	hp, ok := auth.HandoffFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing handoff token authentication")
		return
	}

	entries := make([]agentItemEnvelope, 0, len(hp.ItemIDs))
	items := make([]*Item, 0, len(hp.ItemIDs))
	attMap := make(map[string][]resolvedAttachment, len(hp.ItemIDs))
	anyWritable := false
	var linkExpiresAt string

	for _, itemID := range hp.ItemIDs {
		acc, err := s.ResolveItemAccess(r.Context(), hp.User.UserID, itemID)
		if err != nil || !acc.CanRead() {
			continue
		}
		it, err := s.GetItem(r.Context(), hp.User.UserID, itemID)
		if err != nil {
			continue
		}
		canWrite := hp.AllowWrite && acc.CanWrite() && !isHumanTerminalState(it.State)
		if canWrite {
			anyWritable = true
		}
		links, resolved, exp := s.presignItemAttachments(r.Context(), hp.User.UserID, it)
		if linkExpiresAt == "" && exp != "" {
			linkExpiresAt = exp
		}
		entries = append(entries, agentItemEnvelope{
			Item:            it,
			CanWrite:        canWrite,
			AttachmentLinks: links,
		})
		items = append(items, it)
		attMap[it.ID] = resolved
	}

	if len(entries) == 0 {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "no accessible items remain in this handoff scope")
		return
	}

	wantMarkdown := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "markdown") ||
		(strings.Contains(r.Header.Get("Accept"), "text/markdown") && !strings.Contains(r.Header.Get("Accept"), "application/json"))
	if wantMarkdown {
		lang := "en"
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.URL.Query().Get("lang"))), "zh") {
			lang = "zh"
		}
		if linkExpiresAt == "" {
			linkExpiresAt = hp.ExpiresAt.UTC().Format(time.RFC3339)
		}
		md := renderCloudHandoff(items, attMap, lang, linkExpiresAt, hp.User.UserID, handoffAPIInfo{
			BaseURL:        s.publicBaseURL,
			Token:          "<HANDOFF_TOKEN>",
			TokenExpiresAt: hp.ExpiresAt.UTC().Format(time.RFC3339),
			AllowWrite:     anyWritable,
		})
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(md))
		return
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"handoff_id":  hp.HandoffID,
		"expires_at":  hp.ExpiresAt.UTC().Format(time.RFC3339),
		"allow_write": anyWritable,
		"items":       entries,
	})
}

func (s *Service) handleAgentGetItem(w http.ResponseWriter, r *http.Request) {
	hp, ok := auth.HandoffFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing handoff token authentication")
		return
	}
	itemID := chi.URLParam(r, "id")
	if !hp.HasItem(itemID) {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "item is outside this handoff token scope")
		return
	}
	acc, err := s.ResolveItemAccess(r.Context(), hp.User.UserID, itemID)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	if !acc.CanRead() {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "permission denied")
		return
	}
	it, err := s.GetItem(r.Context(), hp.User.UserID, itemID)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	links, _, _ := s.presignItemAttachments(r.Context(), hp.User.UserID, it)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"item":             it,
		"can_write":        hp.AllowWrite && acc.CanWrite() && !isHumanTerminalState(it.State),
		"attachment_links": links,
	})
}

func (s *Service) handleAgentReportItem(w http.ResponseWriter, r *http.Request) {
	hp, ok := auth.HandoffFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing handoff token authentication")
		return
	}
	itemID := chi.URLParam(r, "id")
	if !hp.HasItem(itemID) {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "item is outside this handoff token scope")
		return
	}
	if !hp.AllowWrite {
		httpx.WriteError(w, http.StatusForbidden, "read_only_token", "this handoff token is read-only")
		return
	}
	acc, err := s.ResolveItemAccess(r.Context(), hp.User.UserID, itemID)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	if !acc.CanWrite() {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "no write permission on this item")
		return
	}
	cur, err := s.GetItem(r.Context(), hp.User.UserID, itemID)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	if isHumanTerminalState(cur.State) {
		httpx.WriteError(w, http.StatusConflict, "item_closed", "item is already closed (done or discarded) and cannot be modified via handoff token")
		return
	}

	var req struct {
		Status          string `json:"status"`
		Action          string `json:"action"`
		Claim           string `json:"claim"`
		Note            string `json:"note"`
		Commit          string `json:"commit"`
		PR              string `json:"pr"`
		Agent           string `json:"agent"`
		ExpectedVersion *int   `json:"expected_version,omitempty"`
	}
	if err := httpx.DecodeJSON(r, &req, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	rawStatus := strings.ToLower(strings.TrimSpace(req.Status))
	if rawStatus == "" {
		rawStatus = strings.ToLower(strings.TrimSpace(req.Action))
	}
	if rawStatus == "" {
		rawStatus = strings.ToLower(strings.TrimSpace(req.Claim))
	}
	if rawStatus == "" {
		rawStatus = "fixed"
	}

	var targetState string
	var claim string
	switch rawStatus {
	case "fixing", "in_progress":
		targetState = "in_progress"
		claim = ""
	case "fixed":
		targetState = "to_verify"
		claim = "fixed"
	case "wontfix":
		targetState = "to_verify"
		claim = "wontfix"
	case "reopened":
		targetState = "todo"
		claim = ""
	default:
		httpx.WriteError(
			w,
			http.StatusBadRequest,
			"invalid_status",
			fmt.Sprintf("unsupported status %q: must be fixing, fixed, wontfix, or reopened; only humans can mark done or discarded", rawStatus),
		)
		return
	}

	wm := map[string]any{
		"claim":       claim,
		"via":         "handoff_api",
		"handoff":     hp.HandoffID,
		"reported_at": time.Now().UTC().Format(time.RFC3339),
	}
	if v := strings.TrimSpace(req.Note); v != "" {
		wm["note"] = v
	}
	if v := strings.TrimSpace(req.Commit); v != "" {
		wm["commit"] = v
	}
	if v := strings.TrimSpace(req.PR); v != "" {
		wm["pr"] = v
	}
	if v := strings.TrimSpace(req.Agent); v != "" {
		wm["agent"] = v
	}

	it, err := s.UpdateItem(r.Context(), hp.User.UserID, itemID, UpdateItemInput{
		ExpectedVersion: req.ExpectedVersion,
		State:           &targetState,
		WorkMeta:        wm,
	})
	if err != nil {
		writeCollabErr(w, err)
		return
	}

	resp := map[string]any{
		"ok":   true,
		"item": it,
	}
	if targetState == "to_verify" {
		resp["next"] = "waiting for human verification"
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (s *Service) handleAgentUpdateItem(w http.ResponseWriter, r *http.Request) {
	hp, ok := auth.HandoffFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing handoff token authentication")
		return
	}
	itemID := chi.URLParam(r, "id")
	if !hp.HasItem(itemID) {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "item is outside this handoff token scope")
		return
	}
	if !hp.AllowWrite {
		httpx.WriteError(w, http.StatusForbidden, "read_only_token", "this handoff token is read-only")
		return
	}
	acc, err := s.ResolveItemAccess(r.Context(), hp.User.UserID, itemID)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	if !acc.CanWrite() {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "no write permission on this item")
		return
	}
	cur, err := s.GetItem(r.Context(), hp.User.UserID, itemID)
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	if isHumanTerminalState(cur.State) {
		httpx.WriteError(w, http.StatusConflict, "item_closed", "item is already closed (done or discarded) and cannot be modified via handoff token")
		return
	}

	var req struct {
		ExpectedVersion *int           `json:"expected_version,omitempty"`
		Title           *string        `json:"title,omitempty"`
		Kind            *string        `json:"kind,omitempty"`
		State           *string        `json:"state,omitempty"`
		BodyMD          *string        `json:"body_md,omitempty"`
		Severity        *string        `json:"severity,omitempty"`
		WorkMeta        map[string]any `json:"work_meta,omitempty"`
	}
	if err := httpx.DecodeJSON(r, &req, 512<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	if req.State != nil {
		st := strings.TrimSpace(*req.State)
		if st != "" && !isAgentAllowedPatchState(st) {
			httpx.WriteError(
				w,
				http.StatusForbidden,
				"forbidden_state",
				fmt.Sprintf("agents may only set state to in_progress, to_verify, or todo (got %q); only humans can finalize items", st),
			)
			return
		}
	}

	wm := map[string]any{
		"via":     "handoff_api",
		"handoff": hp.HandoffID,
	}
	for k, v := range req.WorkMeta {
		wm[k] = v
	}

	it, err := s.UpdateItem(r.Context(), hp.User.UserID, itemID, UpdateItemInput{
		ExpectedVersion: req.ExpectedVersion,
		Title:           req.Title,
		Kind:            req.Kind,
		State:           req.State,
		BodyMD:          req.BodyMD,
		Severity:        req.Severity,
		WorkMeta:        wm,
	})
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
}

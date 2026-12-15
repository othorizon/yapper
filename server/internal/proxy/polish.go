package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/assets"
	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/proxy/prompts"
	"github.com/blurt/team-server/internal/users"
)

const (
	maxPolishBodyBytes  = 4 << 20
	polishVocabMaxTerms = 40
)

type dictationPolishRequest struct {
	Mode           string                 `json:"mode"` // light | structure | structure_light | translate
	Text           string                 `json:"text"`
	Model          string                 `json:"model,omitempty"`
	StructureLevel string                 `json:"structure_level,omitempty"` // standard | high (overrides user preference)
	Variant        string                 `json:"variant,omitempty"`         // chat | terminal | code | prose
	Context        *prompts.PolishContext `json:"context,omitempty"`
	Target         string                 `json:"target,omitempty"`          // translate only
	Spoken         bool                   `json:"spoken,omitempty"`          // translate only
	Check          bool                   `json:"check,omitempty"`           // translate only
	UseCloudVocab  *bool                  `json:"use_cloud_vocab,omitempty"` // default true
	Vocabulary     []string               `json:"vocabulary,omitempty"`
	TakeID         string                 `json:"take_id,omitempty"`
	SourceType     string                 `json:"source_type,omitempty"`
	Stage          string                 `json:"stage,omitempty"`
	AppName        string                 `json:"app_name,omitempty"`
	AppBundle      string                 `json:"app_bundle,omitempty"`
	ProjectID      string                 `json:"project_id,omitempty"`
}

func (s *Service) handleDictationPolish(w http.ResponseWriter, r *http.Request) {
	t0 := time.Now()
	u, _ := auth.FromContext(r.Context())

	userRow, err := s.CheckQuotaWithUser(r.Context(), u.UserID, false)
	if err != nil {
		writeQuotaErr(w, err)
		return
	}

	var req dictationPolishRequest
	if err := httpx.DecodeJSON(r, &req, maxPolishBodyBytes); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "light"
	}
	switch mode {
	case "light", "structure", "structure_light", "translate":
	default:
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "mode must be light, structure, structure_light, or translate")
		return
	}

	structureLevel := users.NormalizeStructureLevel(userRow.StructureLevel)
	if strings.TrimSpace(req.StructureLevel) != "" {
		parsed, ok := users.ParseStructureLevel(req.StructureLevel)
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "structure_level must be standard or high")
			return
		}
		structureLevel = parsed
	}

	prov, err := s.users.GetProviderSettings(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "provider_error", err.Error())
		return
	}
	if prov.APIKey == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, "provider_not_configured", ErrProviderNotConfigured.Error())
		return
	}

	structured := mode == "structure" || mode == "structure_light"
	model := resolvePolishModel(req.Model, prov, structured, structureLevel)
	if !prov.IsModelAllowed(model) {
		httpx.WriteError(w, http.StatusForbidden, "model_not_allowed", "requested polish model is not enabled by team admin")
		return
	}

	promptVersion := prompts.PromptVersionFor(mode, structureLevel)
	raw := strings.TrimSpace(req.Text)
	if mode == "translate" {
		if raw == "" {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"ok":             true,
				"text":           "",
				"raw":            "",
				"fell_back":      false,
				"model":          model,
				"prompt_version": promptVersion,
				"ms":             0,
			})
			return
		}
	} else if len(polishUnits(raw)) <= 2 {
		resp := map[string]any{
			"ok":             true,
			"text":           raw,
			"raw":            raw,
			"polished":       nil,
			"fell_back":      false,
			"reason":         "short",
			"model":          model,
			"prompt_version": promptVersion,
			"terms":          []string{},
			"vocabulary":     []string{},
			"ms":             0,
		}
		if structured {
			resp["structured"] = nil
			resp["list"] = false
			resp["structure_level"] = structureLevel
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
		return
	}

	useCloudVocab := req.UseCloudVocab == nil || *req.UseCloudVocab
	hint := buildPolishVocabHint(raw, req.Context)
	terms, err := s.lookupPolishVocabulary(r.Context(), u.UserID, hint, req.Vocabulary, useCloudVocab)
	if err != nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "vocab_unavailable", "vocabulary unavailable")
		return
	}

	var msgs []prompts.ChatMessage
	target := strings.TrimSpace(req.Target)
	if target == "" {
		target = "auto"
	}
	// Keep raw for the response and for fallback if the model output is rejected.
	input := raw
	if mode != "translate" {
		input = sanitizeExtremeASR(raw)
	}
	maxTokens := utf8.RuneCountInString(input)*2 + 200
	switch mode {
	case "light":
		msgs = prompts.LightMessages(input, terms, req.Context, req.Variant)
	case "structure_light":
		msgs = prompts.StructureLightMessagesWithLevel(input, terms, req.Context, req.Variant, structureLevel)
	case "structure":
		msgs = prompts.StructureMessagesWithLevel(input, structureLevel)
	case "translate":
		msgs = prompts.TranslateMessages(raw, target, terms, req.Spoken)
		maxTokens = utf8.RuneCountInString(raw)*3 + 200
	}

	reply, usage, status, callErr := s.invokePolishUpstream(r.Context(), prov.BaseURL, prov.APIKey, model, msgs, maxTokens)
	if callErr != nil {
		writePolishUpstreamError(w, callErr)
		return
	}
	if status < 200 || status >= 300 {
		writePolishUpstreamStatus(w, status, reply)
		return
	}

	takeID := strings.TrimSpace(req.TakeID)
	if takeID == "" {
		takeID = headerAny(r, "X-Blurt-Take-Id", "X-Yapper-Take-Id")
	}
	sourceType := strings.TrimSpace(req.SourceType)
	if sourceType == "" {
		sourceType = headerAny(r, "X-Blurt-Source-Type", "X-Yapper-Source-Type")
	}
	stage := strings.ToLower(strings.TrimSpace(req.Stage))
	if stage == "" {
		stage = strings.ToLower(headerAny(r, "X-Blurt-Stage", "X-Yapper-Stage"))
	}
	appName, appBundle := strings.TrimSpace(req.AppName), strings.TrimSpace(req.AppBundle)
	if appName == "" || appBundle == "" {
		hApp, hBundle := extractAppHeaders(r)
		if appName == "" {
			appName = hApp
		}
		if appBundle == "" {
			appBundle = hBundle
		}
	}
	projectID := strings.TrimSpace(req.ProjectID)
	if projectID == "" {
		projectID = projectHeader(r)
	}

	jobType := "polish"
	if mode == "translate" {
		jobType = "translate"
	}
	_ = s.RecordUsage(r.Context(), u.UserID, model, jobType, takeID, usage)

	usageMap := map[string]int64{
		"prompt_tokens":     usage.PromptTokens,
		"completion_tokens": usage.CompletionTokens,
		"total_tokens":      usage.TotalTokens,
	}
	ms := int(time.Since(t0).Milliseconds())

	if mode == "translate" {
		cleaned := cleanOutput(reply, raw)
		if strings.TrimSpace(cleaned) == "" {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"ok":             true,
				"text":           raw,
				"raw":            raw,
				"translated":     "",
				"fell_back":      true,
				"reason":         "empty",
				"model":          model,
				"prompt_version": promptVersion,
				"usage":          usageMap,
				"ms":             ms,
			})
			return
		}
		fellBack := false
		reason := ""
		finalText := cleaned
		if req.Check {
			if why := translateGuard(raw, cleaned, target, terms); why != "" {
				fellBack = true
				reason = why
				finalText = raw
			}
		}
		resp := map[string]any{
			"ok":             true,
			"text":           finalText,
			"raw":            raw,
			"fell_back":      fellBack,
			"model":          model,
			"prompt_version": promptVersion,
			"usage":          usageMap,
			"ms":             ms,
		}
		if fellBack {
			resp["reason"] = reason
			resp["translated"] = cleaned
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
		return
	}

	var out string
	if structured {
		out = cleanStructured(reply, raw)
	} else {
		out = cleanOutput(reply, raw)
	}
	cleaned := out
	echoCount := 0
	if !structured && req.Context != nil {
		beforeText := strings.TrimSpace(strings.TrimSpace(req.Context.Before) + " " + strings.TrimSpace(req.Context.Dictated))
		if beforeText != "" {
			out, echoCount = stripEcho(out, beforeText, input)
		}
	}

	allowed := allowedUnits(terms, req.Context)
	g := cloudGuard(input, out, allowed, structured)

	finalText := raw
	fellBack := !g.Pass
	reason := ""
	isList := false
	matchedTerms := []string{}
	if g.Pass {
		finalText = out
		if structured {
			isList = countListLines(out) >= 2
		}
		matchedTerms = newlyMatchedTerms(terms, raw, out)
	} else {
		reason = g.Reason
	}

	if s.assets != nil && takeID != "" && stage != "window" && stage != "preview" && !fellBack && finalText != "" {
		ev := assets.PolishArchiveEvent{
			UserID:        u.UserID,
			TakeID:        takeID,
			SourceType:    sourceType,
			PolishedText:  finalText,
			PolishModel:   model,
			AppName:       appName,
			AppBundle:     appBundle,
			ProjectID:     projectID,
			PromptVersion: promptVersion,
			PolishMode:    mode,
			Timestamp:     time.Now().UTC(),
		}
		if structured {
			ev.StructureLevel = structureLevel
		}
		s.assets.EnqueuePolish(ev)
	}

	if terms == nil {
		terms = []string{}
	}
	resp := map[string]any{
		"ok":             true,
		"text":           finalText,
		"raw":            raw,
		"polished":       cleaned,
		"fell_back":      fellBack,
		"model":          model,
		"prompt_version": promptVersion,
		"terms":          matchedTerms,
		"vocabulary":     terms,
		"guard":          g.Stats,
		"usage":          usageMap,
		"ms":             ms,
	}
	if reason != "" {
		resp["reason"] = reason
	} else {
		resp["reason"] = nil
	}
	if echoCount > 0 {
		resp["echo"] = echoCount
	}
	if structured {
		resp["structured"] = cleaned
		resp["list"] = isList
		resp["structure_level"] = structureLevel
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// resolvePolishModel selects the upstream model for a dictation polish call.
// For structured modes at the "high" tier, both omitted model fields and legacy clients
// forwarding the team's default text model route to DefaultStructureHigh.
func resolvePolishModel(requested string, prov *users.ProviderSettings, structured bool, structureLevel string) string {
	defaultText := strings.TrimSpace(prov.DefaultText)
	if defaultText == "" {
		defaultText = "deepseek-v4.1-flash"
	}
	model := strings.TrimSpace(requested)
	if structured && structureLevel == users.StructureLevelHigh {
		if model == "" || model == defaultText {
			if high := strings.TrimSpace(prov.DefaultStructureHigh); high != "" {
				return high
			}
			return "qwen3.8-max"
		}
		return model
	}
	if model == "" {
		return defaultText
	}
	return model
}

func buildPolishVocabHint(raw string, ctx *prompts.PolishContext) string {
	var parts []string
	if raw != "" {
		parts = append(parts, raw)
	}
	if ctx != nil {
		for _, s := range []string{ctx.App, ctx.Title, ctx.Before, ctx.Dictated, ctx.After, ctx.Selection, ctx.Second} {
			if t := strings.TrimSpace(s); t != "" {
				parts = append(parts, t)
			}
		}
		for _, r := range ctx.Recent {
			if t := strings.TrimSpace(r); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func (s *Service) lookupPolishVocabulary(ctx context.Context, uid uuid.UUID, hint string, extra []string, useCloud bool) ([]string, error) {
	var cloudTerms []string
	if useCloud {
		if s.vocabulary == nil {
			return nil, errors.New("vocabulary unavailable")
		}
		var err error
		cloudTerms, err = s.vocabulary(ctx, uid, hint, polishVocabMaxTerms, true)
		if err != nil {
			return nil, err
		}
	}
	return mergeUniqueTerms(cloudTerms, extra), nil
}

func newlyMatchedTerms(terms []string, raw, out string) []string {
	lowOut := strings.ToLower(out)
	lowRaw := strings.ToLower(raw)
	seen := make(map[string]struct{}, len(terms))
	outTerms := make([]string, 0)
	for _, t := range terms {
		lt := strings.ToLower(t)
		if lt == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		if strings.Contains(lowOut, lt) && !strings.Contains(lowRaw, lt) {
			seen[t] = struct{}{}
			outTerms = append(outTerms, t)
		}
	}
	return outTerms
}

func (s *Service) invokePolishUpstream(ctx context.Context, baseURL, apiKey, model string, msgs []prompts.ChatMessage, maxTokens int) (string, UsageMetrics, int, error) {
	send := func(withOptional bool) (string, UsageMetrics, int, error) {
		payload := map[string]any{
			"model":      model,
			"messages":   msgs,
			"stream":     false,
			"max_tokens": maxTokens,
		}
		if withOptional {
			payload["temperature"] = 0.2
			payload["enable_thinking"] = false
		}
		outBody, err := json.Marshal(payload)
		if err != nil {
			return "", UsageMetrics{}, 0, fmt.Errorf("encode upstream payload: %w", err)
		}
		targetURL := strings.TrimRight(baseURL, "/") + "/chat/completions"
		upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(outBody))
		if err != nil {
			return "", UsageMetrics{}, 0, fmt.Errorf("build upstream request: %w", err)
		}
		upReq.Header.Set("Authorization", "Bearer "+apiKey)
		upReq.Header.Set("Content-Type", "application/json")

		upResp, err := s.httpClient.Do(upReq)
		if err != nil {
			return "", UsageMetrics{}, 0, err
		}
		defer upResp.Body.Close()

		respBytes, err := io.ReadAll(io.LimitReader(upResp.Body, 8<<20))
		if err != nil {
			return "", UsageMetrics{}, 0, err
		}
		if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
			return truncate(string(respBytes), 400), UsageMetrics{}, upResp.StatusCode, nil
		}
		text, usage := parseChatResponse(respBytes)
		return text, usage, upResp.StatusCode, nil
	}

	text, usage, status, err := send(true)
	if err == nil && status == http.StatusBadRequest {
		// Upstream model may reject optional fields (temperature / enable_thinking): retry once bare.
		return send(false)
	}
	return text, usage, status, err
}

func writePolishUpstreamError(w http.ResponseWriter, err error) {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		httpx.WriteError(w, http.StatusGatewayTimeout, "upstream_timeout", "polish upstream request timed out")
		return
	}
	httpx.WriteError(w, http.StatusBadGateway, "upstream_network_error", err.Error())
}

func writePolishUpstreamStatus(w http.ResponseWriter, status int, detail string) {
	if status == http.StatusTooManyRequests {
		httpx.WriteError(w, http.StatusTooManyRequests, "upstream_rate_limited", "polish upstream rate limited")
		return
	}
	if status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout {
		httpx.WriteError(w, http.StatusGatewayTimeout, "upstream_timeout", "polish upstream timed out")
		return
	}
	httpx.WriteError(w, http.StatusBadGateway, "upstream_error", fmt.Sprintf("polish upstream returned HTTP %d: %s", status, detail))
}

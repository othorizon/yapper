package proxy

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/assets"
	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/users"
)

// RegisterRoutes mounts Bailian model proxy, unified ASR, and server-managed dictation polish routes.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Post("/api/v1/proxy/chat/completions", s.handleChatCompletions)
	r.Post("/api/v1/asr/transcribe", s.handleASRTranscribe)
	r.Post("/api/v1/dictation/polish", s.handleDictationPolish)
}

// RegisterInternalRoutes mounts the internal metered OpenAI-compatible proxy for Hindsight Sidecar.
// Requests authenticate via Bearer internalToken, dynamically use admin-configured DashScope credentials,
// and log token usage as background system jobs without deducting member personal quota.
func (s *Service) RegisterInternalRoutes(r chi.Router, internalToken, defaultEmbeddingModel string) {
	authMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.TrimSpace(internalToken) == "" {
				httpx.WriteError(w, http.StatusServiceUnavailable, "internal_proxy_disabled", "internal proxy token is not configured")
				return
			}
			got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if len(got) == 0 || subtle.ConstantTimeCompare([]byte(got), []byte(internalToken)) != 1 {
				httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "invalid internal token")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	r.Group(func(ir chi.Router) {
		ir.Use(authMW)
		ir.Post("/internal/llm/v1/chat/completions", s.handleInternalChatCompletions)
		ir.Post("/internal/llm/v1/embeddings", s.handleInternalEmbeddings(defaultEmbeddingModel))
	})
}

func (s *Service) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read request body")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON payload")
		return
	}
	if payloadHasAudio(payload) {
		httpx.WriteError(w, http.StatusGone, "use_asr_transcribe", "audio must go to /api/v1/asr/transcribe")
		return
	}

	if err := s.CheckQuota(r.Context(), u.UserID, false); err != nil {
		writeQuotaErr(w, err)
		return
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

	// Always route client proxy calls to the server-configured vision or text model;
	// ignore any legacy client-supplied "model" field so admin switches take effect immediately.
	isVision := payloadHasImage(payload)
	model := resolveChatProxyModel(prov, isVision)
	payload["model"] = model
	if _, hasThink := payload["enable_thinking"]; !hasThink {
		payload["enable_thinking"] = false
	}

	stream, _ := payload["stream"].(bool)
	if stream {
		if _, ok := payload["stream_options"]; !ok {
			payload["stream_options"] = map[string]any{"include_usage": true}
		}
	}

	outBody, err := json.Marshal(payload)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "encode_error", err.Error())
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, prov.BaseURL+"/chat/completions", bytes.NewReader(outBody))
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "upstream_request_error", err.Error())
		return
	}
	upReq.Header.Set("Authorization", "Bearer "+prov.APIKey)
	upReq.Header.Set("Content-Type", "application/json")

	upResp, err := s.httpClient.Do(upReq)
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "upstream_network_error", err.Error())
		return
	}
	defer upResp.Body.Close()

	jobType := classifyJobType(headerAny(r, "X-Blurt-Job", "X-Yapper-Job"), isVision)
	takeID := headerAny(r, "X-Blurt-Take-Id", "X-Yapper-Take-Id")
	sourceType := headerAny(r, "X-Blurt-Source-Type", "X-Yapper-Source-Type")
	stage := strings.ToLower(headerAny(r, "X-Blurt-Stage", "X-Yapper-Stage"))
	appName, appBundle := extractAppHeaders(r)

	if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
		errBytes, _ := io.ReadAll(io.LimitReader(upResp.Body, 256<<10))
		w.Header().Set("Content-Type", upResp.Header.Get("Content-Type"))
		w.WriteHeader(upResp.StatusCode)
		_, _ = w.Write(errBytes)
		return
	}

	var responseText string
	var usage UsageMetrics

	if stream && strings.Contains(strings.ToLower(upResp.Header.Get("Content-Type")), "text/event-stream") {
		responseText, usage = streamSSEAndCapture(w, upResp.Body)
	} else {
		respBytes, err := io.ReadAll(io.LimitReader(upResp.Body, 16<<20))
		if err != nil {
			httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
			return
		}
		responseText, usage = parseChatResponse(respBytes)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(upResp.StatusCode)
		_, _ = w.Write(respBytes)
	}

	_ = s.RecordUsage(r.Context(), u.UserID, model, jobType, takeID, usage)

	if s.assets != nil && takeID != "" && stage != "window" && stage != "preview" && !isVision && responseText != "" {
		s.assets.EnqueuePolish(assets.PolishArchiveEvent{
			UserID:       u.UserID,
			TakeID:       takeID,
			SourceType:   sourceType,
			PolishedText: responseText,
			PolishModel:  model,
			AppName:      appName,
			AppBundle:    appBundle,
			ProjectID:    projectHeader(r),
			Timestamp:    time.Now().UTC(),
		})
	}
}

func resolveChatProxyModel(prov *users.ProviderSettings, isVision bool) string {
	if isVision {
		if m := strings.TrimSpace(prov.DefaultVision); m != "" {
			return m
		}
		return "qwen3.6-flash"
	}
	if m := strings.TrimSpace(prov.DefaultText); m != "" {
		return m
	}
	return "deepseek-v4.1-flash"
}

func classifyJobType(header string, isVision bool) string {
	switch strings.ToLower(strings.TrimSpace(header)) {
	case "translate":
		return "translate"
	case "vision":
		return "vision"
	case "organize":
		return "organize"
	case "polish":
		return "polish"
	default:
		if isVision {
			return "vision"
		}
		return "polish"
	}
}

func writeQuotaErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrQuotaExceeded) {
		httpx.WriteError(w, http.StatusPaymentRequired, "quota_exceeded", "user quota exceeded; contact team admin")
		return
	}
	if errors.Is(err, ErrAccountDisabled) {
		httpx.WriteError(w, http.StatusForbidden, "account_disabled", "user account is disabled")
		return
	}
	httpx.WriteError(w, http.StatusInternalServerError, "quota_check_failed", err.Error())
}

func (s *Service) handleInternalChatCompletions(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read request body")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON payload")
		return
	}
	if payloadHasAudio(payload) {
		httpx.WriteError(w, http.StatusGone, "use_asr_transcribe", "audio must go to /api/v1/asr/transcribe")
		return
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
	model, _ := payload["model"].(string)
	if strings.TrimSpace(model) == "" {
		model = prov.DefaultText
		payload["model"] = model
	}
	if _, hasThink := payload["enable_thinking"]; !hasThink {
		payload["enable_thinking"] = false
	}
	stream, _ := payload["stream"].(bool)
	if stream {
		if _, ok := payload["stream_options"]; !ok {
			payload["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	outBody, err := json.Marshal(payload)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "encode_error", err.Error())
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, prov.BaseURL+"/chat/completions", bytes.NewReader(outBody))
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "upstream_request_error", err.Error())
		return
	}
	upReq.Header.Set("Authorization", "Bearer "+prov.APIKey)
	upReq.Header.Set("Content-Type", "application/json")

	upResp, err := s.httpClient.Do(upReq)
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "upstream_network_error", err.Error())
		return
	}
	defer upResp.Body.Close()

	if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
		errBytes, _ := io.ReadAll(io.LimitReader(upResp.Body, 256<<10))
		w.Header().Set("Content-Type", upResp.Header.Get("Content-Type"))
		w.WriteHeader(upResp.StatusCode)
		_, _ = w.Write(errBytes)
		return
	}

	var usage UsageMetrics
	if stream && strings.Contains(strings.ToLower(upResp.Header.Get("Content-Type")), "text/event-stream") {
		_, usage = streamSSEAndCapture(w, upResp.Body)
	} else {
		respBytes, err := io.ReadAll(io.LimitReader(upResp.Body, 16<<20))
		if err != nil {
			httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
			return
		}
		_, usage = parseChatResponse(respBytes)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(upResp.StatusCode)
		_, _ = w.Write(respBytes)
	}

	jobType := classifyInternalJobType(headerAny(r, "X-Yapper-Job", "X-Blurt-Job"))
	_ = s.users.RecordSystemUsage(r.Context(), nil, model, jobType, "", usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens)
}

func (s *Service) handleInternalEmbeddings(defaultEmbeddingModel string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read request body")
			return
		}
		var payload map[string]any
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON payload")
			return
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
		model, _ := payload["model"].(string)
		if strings.TrimSpace(model) == "" {
			model = defaultEmbeddingModel
			if model == "" {
				model = "text-embedding-v3"
			}
			payload["model"] = model
		}
		outBody, err := json.Marshal(payload)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "encode_error", err.Error())
			return
		}

		upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, prov.BaseURL+"/embeddings", bytes.NewReader(outBody))
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "upstream_request_error", err.Error())
			return
		}
		upReq.Header.Set("Authorization", "Bearer "+prov.APIKey)
		upReq.Header.Set("Content-Type", "application/json")

		upResp, err := s.httpClient.Do(upReq)
		if err != nil {
			httpx.WriteError(w, http.StatusBadGateway, "upstream_network_error", err.Error())
			return
		}
		defer upResp.Body.Close()

		respBytes, err := io.ReadAll(io.LimitReader(upResp.Body, 16<<20))
		if err != nil {
			httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(upResp.StatusCode)
		_, _ = w.Write(respBytes)

		if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
			return
		}
		var embResp struct {
			Usage struct {
				PromptTokens int64 `json:"prompt_tokens"`
				TotalTokens  int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(respBytes, &embResp) == nil {
			total := embResp.Usage.TotalTokens
			if total == 0 {
				total = embResp.Usage.PromptTokens
			}
			jobType := classifyInternalJobType(headerAny(r, "X-Yapper-Job", "X-Blurt-Job"))
			_ = s.users.RecordSystemUsage(r.Context(), nil, model, jobType, "", embResp.Usage.PromptTokens, 0, total)
		}
	}
}

func classifyInternalJobType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "vocab":
		return "vocab"
	case "report":
		return "report"
	default:
		return "memory"
	}
}

func headerAny(r *http.Request, names ...string) string {
	for _, name := range names {
		if v := strings.TrimSpace(r.Header.Get(name)); v != "" {
			return v
		}
	}
	return ""
}

func decodeHeaderValue(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || !strings.Contains(v, "%") {
		return v
	}
	if decoded, err := url.PathUnescape(v); err == nil {
		return strings.TrimSpace(decoded)
	}
	return v
}

// extractAppHeaders reads the take's front app (name URL-decoded).
func extractAppHeaders(r *http.Request) (appName, appBundle string) {
	appName = decodeHeaderValue(headerAny(r, "X-Blurt-App-Name", "X-Yapper-App-Name"))
	appBundle = decodeHeaderValue(headerAny(r, "X-Blurt-App-Bundle", "X-Yapper-App-Bundle"))
	return appName, appBundle
}

// projectHeader reads the take's project: the client's current project when the
// take started ("" = Unassigned). The archive worker checks write access.
func projectHeader(r *http.Request) string {
	return headerAny(r, "X-Blurt-Project-Id", "X-Yapper-Project-Id")
}

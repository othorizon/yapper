package proxy

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/assets"
	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

// RegisterRoutes mounts Bailian model proxy routes (authenticated users only).
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Post("/api/v1/proxy/chat/completions", s.handleChatCompletions)
	r.Post("/api/v1/proxy/asr/chat/completions", s.handleASRCompatible)
	r.Post("/api/v1/proxy/asr/native", s.handleASRNative)
	// Also support DashScope native URL shape when transcribe.py derives native URL from server base
	r.Post("/api/v1/proxy/asr/api/v1/services/aigc/multimodal-generation/generation", s.handleASRNative)
	r.Post("/api/v1/services/aigc/multimodal-generation/generation", s.handleASRNative)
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
		s.proxyASRCompatible(w, r, u, rawBody, payload)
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

	isVision := payloadHasImage(payload)
	model, _ := payload["model"].(string)
	if strings.TrimSpace(model) == "" {
		if isVision {
			model = prov.DefaultVision
		} else {
			model = prov.DefaultText
		}
		payload["model"] = model
	}
	if !prov.IsModelAllowed(model) {
		httpx.WriteError(w, http.StatusForbidden, "model_not_allowed", "requested model is not enabled by team admin")
		return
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

	jobType := classifyJobType(headerAny(r, "X-Blurt-Job", "X-Yapper-Job"), isVision)
	takeID := headerAny(r, "X-Blurt-Take-Id", "X-Yapper-Take-Id")
	sourceType := headerAny(r, "X-Blurt-Source-Type", "X-Yapper-Source-Type")
	stage := strings.ToLower(headerAny(r, "X-Blurt-Stage", "X-Yapper-Stage"))
	appName, appBundle, teamEligible, excludeReason := extractPrivacyHeaders(r)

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

	if s.assets != nil && takeID != "" && stage != "window" && !isVision && responseText != "" {
		s.assets.EnqueuePolish(assets.PolishArchiveEvent{
			UserID:            u.UserID,
			TakeID:            takeID,
			SourceType:        sourceType,
			PolishedText:      responseText,
			PolishModel:       model,
			AppName:           appName,
			AppBundle:         appBundle,
			TeamEligible:      teamEligible,
			TeamExcludeReason: excludeReason,
			Timestamp:         time.Now().UTC(),
		})
	}
}

func (s *Service) handleASRCompatible(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 48<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read request body")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON payload")
		return
	}
	s.proxyASRCompatible(w, r, u, rawBody, payload)
}

func (s *Service) proxyASRCompatible(w http.ResponseWriter, r *http.Request, u *auth.Principal, rawBody []byte, payload map[string]any) {
	if err := s.CheckQuota(r.Context(), u.UserID, true); err != nil {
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

	model, _ := payload["model"].(string)
	if strings.TrimSpace(model) == "" {
		model = prov.DefaultASR
		payload["model"] = model
	}
	if !prov.IsModelAllowed(model) {
		httpx.WriteError(w, http.StatusForbidden, "model_not_allowed", "requested ASR model is not enabled by team admin")
		return
	}

	// The retry belongs to the same chunk. Only the accepted upstream response
	// reaches the client, usage ledger and archive, including an empty transcript.
	status, respBytes, ok := s.callASR(w, r.Context(), prov.BaseURL, prov.APIKey, payload)
	if !ok {
		return
	}
	if r.Header.Get("X-Blurt-ASR-Echo-Retry") == "server" && status >= 200 && status < 300 {
		text, _ := parseChatResponse(respBytes)
		if clearEchoedContext(payload, text) {
			status, respBytes, ok = s.callASR(w, r.Context(), prov.BaseURL, prov.APIKey, payload)
			if !ok {
				return
			}
			w.Header().Set("X-Blurt-ASR-Context-Retried", "1")
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(respBytes)

	if status < 200 || status >= 300 {
		return
	}

	rawText, usage := parseChatResponse(respBytes)
	audioBytes := ExtractAudioFromPayload(rawBody)
	durMS := ParseWAVDurationMS(audioBytes)
	if usage.ASRSeconds == 0 && durMS > 0 {
		usage.ASRSeconds = int64(math.Ceil(float64(durMS) / 1000.0))
	}
	if usage.ASRSeconds == 0 {
		usage.ASRSeconds = 1
	}

	takeID := headerAny(r, "X-Blurt-Take-Id", "X-Yapper-Take-Id")
	sourceType := headerAny(r, "X-Blurt-Source-Type", "X-Yapper-Source-Type")
	appName, appBundle, teamEligible, excludeReason := extractPrivacyHeaders(r)
	_ = s.RecordUsage(r.Context(), u.UserID, model, "asr", takeID, usage)

	if s.assets != nil {
		s.assets.EnqueueASR(assets.ASRArchiveEvent{
			UserID:            u.UserID,
			TakeID:            takeID,
			SourceType:        sourceType,
			AudioBytes:        audioBytes,
			RawText:           rawText,
			DurationMS:        durMS,
			ASRModel:          model,
			AppName:           appName,
			AppBundle:         appBundle,
			TeamEligible:      teamEligible,
			TeamExcludeReason: excludeReason,
			Timestamp:         time.Now().UTC(),
		})
	}
}

// The desktop sends one system context followed by one audio message.
func clearEchoedContext(payload map[string]any, transcript string) bool {
	if transcript == "" {
		return false
	}
	messages, _ := payload["messages"].([]any)
	if len(messages) != 2 {
		return false
	}
	system, _ := messages[0].(map[string]any)
	role, _ := system["role"].(string)
	if role != "system" || strings.TrimSpace(extractMessageContent(system["content"])) != transcript {
		return false
	}
	system["content"] = []map[string]string{{"type": "text", "text": ""}}
	return true
}

func (s *Service) callASR(w http.ResponseWriter, ctx context.Context, baseURL, apiKey string, payload map[string]any) (int, []byte, bool) {
	outBody, err := json.Marshal(payload)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "encode_error", err.Error())
		return 0, nil, false
	}

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(outBody))
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "upstream_request_error", err.Error())
		return 0, nil, false
	}
	upReq.Header.Set("Authorization", "Bearer "+apiKey)
	upReq.Header.Set("Content-Type", "application/json")

	upResp, err := s.httpClient.Do(upReq)
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "upstream_network_error", err.Error())
		return 0, nil, false
	}
	defer upResp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(upResp.Body, 16<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
		return 0, nil, false
	}

	return upResp.StatusCode, respBytes, true
}

func (s *Service) handleASRNative(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	if err := s.CheckQuota(r.Context(), u.UserID, true); err != nil {
		writeQuotaErr(w, err)
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 48<<20))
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
		model = prov.DefaultASR
		payload["model"] = model
	}
	if !prov.IsModelAllowed(model) {
		httpx.WriteError(w, http.StatusForbidden, "model_not_allowed", "requested ASR model is not enabled by team admin")
		return
	}
	outBody, err := json.Marshal(payload)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "encode_error", err.Error())
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, DashScopeNativeURL(prov.BaseURL), bytes.NewReader(outBody))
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

	rawText, usage := parseNativeASRResponse(respBytes)
	audioBytes := ExtractAudioFromPayload(rawBody)
	durMS := ParseWAVDurationMS(audioBytes)
	if usage.ASRSeconds == 0 && durMS > 0 {
		usage.ASRSeconds = int64(math.Ceil(float64(durMS) / 1000.0))
	}
	if usage.ASRSeconds == 0 {
		usage.ASRSeconds = 1
	}

	takeID := headerAny(r, "X-Blurt-Take-Id", "X-Yapper-Take-Id")
	sourceType := headerAny(r, "X-Blurt-Source-Type", "X-Yapper-Source-Type")
	appName, appBundle, teamEligible, excludeReason := extractPrivacyHeaders(r)
	_ = s.RecordUsage(r.Context(), u.UserID, model, "asr", takeID, usage)

	if s.assets != nil {
		s.assets.EnqueueASR(assets.ASRArchiveEvent{
			UserID:            u.UserID,
			TakeID:            takeID,
			SourceType:        sourceType,
			AudioBytes:        audioBytes,
			RawText:           rawText,
			DurationMS:        durMS,
			ASRModel:          model,
			AppName:           appName,
			AppBundle:         appBundle,
			TeamEligible:      teamEligible,
			TeamExcludeReason: excludeReason,
			Timestamp:         time.Now().UTC(),
		})
	}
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

func extractPrivacyHeaders(r *http.Request) (appName, appBundle string, teamEligible *bool, excludeReason string) {
	appName = decodeHeaderValue(headerAny(r, "X-Blurt-App-Name", "X-Yapper-App-Name"))
	appBundle = decodeHeaderValue(headerAny(r, "X-Blurt-App-Bundle", "X-Yapper-App-Bundle"))
	excludeReason = headerAny(r, "X-Blurt-Team-Exclude-Reason", "X-Yapper-Team-Exclude-Reason")
	raw := strings.ToLower(headerAny(r, "X-Blurt-Team-Eligible", "X-Yapper-Team-Eligible"))
	if raw == "false" || raw == "0" || raw == "no" {
		v := false
		teamEligible = &v
	} else if raw == "true" || raw == "1" || raw == "yes" {
		v := true
		teamEligible = &v
	}
	return appName, appBundle, teamEligible, excludeReason
}

package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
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

	jobType := classifyJobType(r.Header.Get("X-Blurt-Job"), isVision)
	takeID := strings.TrimSpace(r.Header.Get("X-Blurt-Take-Id"))
	sourceType := strings.TrimSpace(r.Header.Get("X-Blurt-Source-Type"))
	stage := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Blurt-Stage")))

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
			UserID:       u.UserID,
			TakeID:       takeID,
			SourceType:   sourceType,
			PolishedText: responseText,
			PolishModel:  model,
			Timestamp:    time.Now().UTC(),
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

	rawText, usage := parseChatResponse(respBytes)
	audioBytes := ExtractAudioFromPayload(rawBody)
	durMS := ParseWAVDurationMS(audioBytes)
	if usage.ASRSeconds == 0 && durMS > 0 {
		usage.ASRSeconds = int64(math.Ceil(float64(durMS) / 1000.0))
	}
	if usage.ASRSeconds == 0 {
		usage.ASRSeconds = 1
	}

	takeID := strings.TrimSpace(r.Header.Get("X-Blurt-Take-Id"))
	sourceType := strings.TrimSpace(r.Header.Get("X-Blurt-Source-Type"))
	_ = s.RecordUsage(r.Context(), u.UserID, model, "asr", takeID, usage)

	if s.assets != nil {
		s.assets.EnqueueASR(assets.ASRArchiveEvent{
			UserID:     u.UserID,
			TakeID:     takeID,
			SourceType: sourceType,
			AudioBytes: audioBytes,
			RawText:    rawText,
			DurationMS: durMS,
			ASRModel:   model,
			Timestamp:  time.Now().UTC(),
		})
	}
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

	takeID := strings.TrimSpace(r.Header.Get("X-Blurt-Take-Id"))
	sourceType := strings.TrimSpace(r.Header.Get("X-Blurt-Source-Type"))
	_ = s.RecordUsage(r.Context(), u.UserID, model, "asr", takeID, usage)

	if s.assets != nil {
		s.assets.EnqueueASR(assets.ASRArchiveEvent{
			UserID:     u.UserID,
			TakeID:     takeID,
			SourceType: sourceType,
			AudioBytes: audioBytes,
			RawText:    rawText,
			DurationMS: durMS,
			ASRModel:   model,
			Timestamp:  time.Now().UTC(),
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

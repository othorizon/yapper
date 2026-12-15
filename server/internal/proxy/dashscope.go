package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/assets"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/users"
)

// Service proxies Bailian (DashScope) model requests, enforces user quotas, records usage, and archives voice assets.
type Service struct {
	vocabulary   VocabularyLookup
	pool         *pgxpool.Pool
	users        *users.Service
	assets       *assets.Pipeline
	httpClient   *http.Client
	nativeModels sync.Map
}

// NewService constructs a model proxy service.
func NewService(pool *pgxpool.Pool, userSvc *users.Service, assetPipe *assets.Pipeline) *Service {
	return &Service{
		pool:   pool,
		users:  userSvc,
		assets: assetPipe,
		httpClient: &http.Client{
			Timeout: 180 * time.Second,
		},
	}
}

// UsageMetrics captures native DashScope usage counters.
type UsageMetrics struct {
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
	ASRSeconds       int64
}

// CheckQuotaWithUser verifies remaining quota for the requested job type and returns the loaded user row
// so callers can reuse user fields (such as structure_level) without a second database query.
func (s *Service) CheckQuotaWithUser(ctx context.Context, userID uuid.UUID, isASR bool) (*users.UserRow, error) {
	u, err := s.users.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u.Status != "active" {
		return nil, ErrAccountDisabled
	}
	if isASR {
		if u.ASRSecondsLimit > 0 && u.ASRSecondsUsed >= u.ASRSecondsLimit {
			return nil, ErrQuotaExceeded
		}
		return u, nil
	}
	if u.TokenLimit > 0 && u.TokenUsed >= u.TokenLimit {
		return nil, ErrQuotaExceeded
	}
	return u, nil
}

// CheckQuota verifies that the user has remaining balance for the requested job type.
func (s *Service) CheckQuota(ctx context.Context, userID uuid.UUID, isASR bool) error {
	_, err := s.CheckQuotaWithUser(ctx, userID, isASR)
	return err
}

// RecordUsage atomically appends a usage_ledger entry and increments user usage counters.
func (s *Service) RecordUsage(ctx context.Context, userID uuid.UUID, model, jobType, takeID string, m UsageMetrics) error {
	if m.TotalTokens == 0 && (m.PromptTokens > 0 || m.CompletionTokens > 0) {
		m.TotalTokens = m.PromptTokens + m.CompletionTokens
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO usage_ledger (id, user_id, model, job_type, prompt_tokens, completion_tokens, total_tokens, asr_seconds, take_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, httpx.NewULID(), userID, model, jobType, m.PromptTokens, m.CompletionTokens, m.TotalTokens, m.ASRSeconds, takeID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE users
		SET token_used = token_used + $2,
		    asr_seconds_used = asr_seconds_used + $3,
		    updated_at = now()
		WHERE id = $1
	`, userID, m.TotalTokens, m.ASRSeconds); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ChatCompletion invokes DashScope directly for internal server callers (e.g., Cloud Organize worker).
func (s *Service) ChatCompletion(ctx context.Context, userID uuid.UUID, model, jobType string, messages any, maxTokens int) (string, UsageMetrics, error) {
	if err := s.CheckQuota(ctx, userID, false); err != nil {
		return "", UsageMetrics{}, err
	}
	prov, err := s.users.GetProviderSettings(ctx)
	if err != nil {
		return "", UsageMetrics{}, err
	}
	if prov.APIKey == "" {
		return "", UsageMetrics{}, ErrProviderNotConfigured
	}
	if model == "" {
		if jobType == "vision" {
			model = prov.DefaultVision
		} else {
			model = prov.DefaultText
		}
	}
	if maxTokens <= 0 {
		maxTokens = 2048
	}
	payload := map[string]any{
		"model":           model,
		"messages":        messages,
		"stream":          false,
		"max_tokens":      maxTokens,
		"temperature":     0.2,
		"enable_thinking": false,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", UsageMetrics{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, prov.BaseURL+"/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", UsageMetrics{}, err
	}
	req.Header.Set("Authorization", "Bearer "+prov.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", UsageMetrics{}, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", UsageMetrics{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", UsageMetrics{}, fmt.Errorf("upstream dashscope HTTP %d: %s", resp.StatusCode, truncate(string(respBytes), 400))
	}
	text, usage := parseChatResponse(respBytes)
	_ = s.RecordUsage(ctx, userID, model, jobType, "", usage)
	return text, usage, nil
}

// SystemChatCompletion invokes DashScope for background system workers (memory/vocab/report).
// Consumption is recorded to usage_ledger with user_id=NULL and never deducts member personal quota.
func (s *Service) SystemChatCompletion(ctx context.Context, model, jobType string, messages any, maxTokens int, jsonMode bool) (string, UsageMetrics, error) {
	prov, err := s.users.GetProviderSettings(ctx)
	if err != nil {
		return "", UsageMetrics{}, err
	}
	if prov.APIKey == "" {
		return "", UsageMetrics{}, ErrProviderNotConfigured
	}
	if strings.TrimSpace(model) == "" {
		model = prov.DefaultText
	}
	if maxTokens <= 0 {
		maxTokens = 2048
	}
	if strings.TrimSpace(jobType) == "" {
		jobType = "memory"
	}
	payload := map[string]any{
		"model":           model,
		"messages":        messages,
		"stream":          false,
		"max_tokens":      maxTokens,
		"temperature":     0.1,
		"enable_thinking": false,
	}
	if jsonMode {
		payload["response_format"] = map[string]any{"type": "json_object"}
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", UsageMetrics{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, prov.BaseURL+"/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", UsageMetrics{}, err
	}
	req.Header.Set("Authorization", "Bearer "+prov.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", UsageMetrics{}, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", UsageMetrics{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", UsageMetrics{}, fmt.Errorf("upstream dashscope HTTP %d: %s", resp.StatusCode, truncate(string(respBytes), 400))
	}
	text, usage := parseChatResponse(respBytes)
	_ = s.users.RecordSystemUsage(ctx, nil, model, jobType, "", usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens)
	return text, usage, nil
}

// DashScopeNativeURL maps https://host/compatible-mode/v1 -> https://host/api/v1/services/aigc/multimodal-generation/generation.
func DashScopeNativeURL(baseURL string) string {
	b := strings.TrimRight(baseURL, "/")
	b = strings.TrimSuffix(b, "/compatible-mode/v1")
	return b + "/api/v1/services/aigc/multimodal-generation/generation"
}

// ParseWAVDurationMS parses a RIFF/WAVE header to compute audio duration in milliseconds.
func ParseWAVDurationMS(data []byte) int {
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 0
	}
	var byteRate uint32
	var dataSize uint32
	pos := 12
	for pos+8 <= len(data) {
		chunkID := string(data[pos : pos+4])
		chunkSize := binary.LittleEndian.Uint32(data[pos+4 : pos+8])
		pos += 8
		if chunkID == "fmt " && chunkSize >= 16 && pos+16 <= len(data) {
			byteRate = binary.LittleEndian.Uint32(data[pos+8 : pos+12])
		} else if chunkID == "data" {
			dataSize = chunkSize
			if dataSize == 0 || int(dataSize) > len(data)-pos {
				dataSize = uint32(len(data) - pos)
			}
			break
		}
		step := int(chunkSize)
		if step%2 == 1 {
			step++
		}
		if step < 0 || pos+step > len(data) {
			break
		}
		pos += step
	}
	if byteRate == 0 || dataSize == 0 {
		return 0
	}
	return int(math.Round(float64(dataSize) * 1000.0 / float64(byteRate)))
}

// ParseWAVSampleRate parses a RIFF/WAVE fmt chunk sample rate in Hz, defaulting to 16000.
func ParseWAVSampleRate(data []byte) int {
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 16000
	}
	pos := 12
	for pos+8 <= len(data) {
		chunkID := string(data[pos : pos+4])
		chunkSize := binary.LittleEndian.Uint32(data[pos+4 : pos+8])
		pos += 8
		if chunkID == "fmt " && chunkSize >= 16 && pos+16 <= len(data) {
			sr := binary.LittleEndian.Uint32(data[pos+4 : pos+8])
			if sr > 0 {
				return int(sr)
			}
			return 16000
		}
		step := int(chunkSize)
		if step%2 == 1 {
			step++
		}
		if step < 0 || pos+step > len(data) {
			break
		}
		pos += step
	}
	return 16000
}

func payloadHasImage(raw map[string]any) bool {
	b, _ := json.Marshal(raw["messages"])
	return bytes.Contains(b, []byte(`"image_url"`))
}

func payloadHasAudio(raw map[string]any) bool {
	b, _ := json.Marshal(raw["messages"])
	return bytes.Contains(b, []byte(`"input_audio"`)) || bytes.Contains(b, []byte(`"audio_url"`))
}

func parseChatResponse(body []byte) (string, UsageMetrics) {
	var resp struct {
		Choices []struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64   `json:"prompt_tokens"`
			CompletionTokens int64   `json:"completion_tokens"`
			TotalTokens      int64   `json:"total_tokens"`
			Seconds          float64 `json:"seconds"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", UsageMetrics{}
	}
	var text string
	if len(resp.Choices) > 0 {
		text = extractMessageContent(resp.Choices[0].Message.Content)
	}
	m := UsageMetrics{
		PromptTokens:     resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		TotalTokens:      resp.Usage.TotalTokens,
		ASRSeconds:       int64(math.Ceil(resp.Usage.Seconds)),
	}
	if m.TotalTokens == 0 {
		m.TotalTokens = m.PromptTokens + m.CompletionTokens
	}
	return strings.TrimSpace(text), m
}

func parseNativeASRResponse(body []byte) (string, UsageMetrics) {
	var resp struct {
		Output struct {
			Text    string `json:"text"`
			Choices []struct {
				Message struct {
					Content any `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		} `json:"output"`
		Usage struct {
			Seconds          float64 `json:"seconds"`
			InputTokens      int64   `json:"input_tokens"`
			OutputTokens     int64   `json:"output_tokens"`
			TotalTokens      int64   `json:"total_tokens"`
			PromptTokens     int64   `json:"prompt_tokens"`
			CompletionTokens int64   `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", UsageMetrics{}
	}
	text := strings.TrimSpace(resp.Output.Text)
	if text == "" && len(resp.Output.Choices) > 0 {
		text = extractMessageContent(resp.Output.Choices[0].Message.Content)
	}
	m := UsageMetrics{
		PromptTokens:     firstPositive(resp.Usage.PromptTokens, resp.Usage.InputTokens),
		CompletionTokens: firstPositive(resp.Usage.CompletionTokens, resp.Usage.OutputTokens),
		TotalTokens:      resp.Usage.TotalTokens,
		ASRSeconds:       int64(math.Ceil(resp.Usage.Seconds)),
	}
	return strings.TrimSpace(text), m
}

func extractMessageContent(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var parts []string
		for _, item := range t {
			if m, ok := item.(map[string]any); ok {
				if txt, ok := m["text"].(string); ok && txt != "" {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "")
	default:
		return ""
	}
}

func streamSSEAndCapture(w http.ResponseWriter, upstream io.Reader) (string, UsageMetrics) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	scanner := bufio.NewScanner(upstream)
	scanner.Buffer(make([]byte, 0, 64<<10), 2<<20)

	var textBuf strings.Builder
	var usage UsageMetrics

	for scanner.Scan() {
		line := scanner.Text()
		_, _ = io.WriteString(w, line+"\n")
		if flusher != nil {
			flusher.Flush()
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
				TotalTokens      int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err == nil {
			if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != "" {
				textBuf.WriteString(chunk.Choices[0].Delta.Content)
			}
			if chunk.Usage != nil {
				usage.PromptTokens = chunk.Usage.PromptTokens
				usage.CompletionTokens = chunk.Usage.CompletionTokens
				usage.TotalTokens = chunk.Usage.TotalTokens
			}
		}
	}
	return strings.TrimSpace(textBuf.String()), usage
}

func firstPositive(a, b int64) int64 {
	if a > 0 {
		return a
	}
	return b
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

var (
	ErrQuotaExceeded         = errors.New("quota exceeded")
	ErrAccountDisabled       = errors.New("account disabled")
	ErrProviderNotConfigured = errors.New("bailian provider API key is not configured on server")
)

package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/blurt/team-server/internal/assets"
	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
)

const (
	maxASRBodyBytes     = 48 << 20
	asrMultipartMemSize = 16 << 20
	nativeContextRunes  = 400
	nativeMaxVocabTerms = 2000
	nativeSuperVocabCnt = 50
	echoRunThreshold    = 12
	maxSyllablesPerSec  = 10.0
)

type asrRequestParams struct {
	model         string
	language      string
	stage         string
	takeID        string
	sourceType    string
	appName       string
	appBundle     string
	projectID     string
	contextBefore string
	contextPrior  string
	contextHint   string
	prompt        string
	words         []string
	audioDataURI  string
	sampleRate    int
}

func (s *Service) handleASRTranscribe(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())

	if err := s.CheckQuota(r.Context(), u.UserID, true); err != nil {
		writeQuotaErr(w, err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxASRBodyBytes)
	if err := r.ParseMultipartForm(asrMultipartMemSize); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 48 MiB limit")
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid multipart/form-data request")
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	audioFile, _, err := r.FormFile("audio")
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "missing audio file part")
		return
	}
	audioBytes, err := io.ReadAll(io.LimitReader(audioFile, maxASRBodyBytes))
	_ = audioFile.Close()
	if err != nil || len(audioBytes) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "audio file part must be non-empty")
		return
	}

	model := strings.TrimSpace(r.FormValue("model"))
	language := strings.TrimSpace(r.FormValue("language"))
	if strings.EqualFold(language, "auto") {
		language = ""
	}
	stage := strings.ToLower(strings.TrimSpace(r.FormValue("stage")))
	if stage == "" {
		stage = "final"
	}
	takeID := strings.TrimSpace(r.FormValue("take_id"))
	sourceType := strings.TrimSpace(r.FormValue("source_type"))
	appName := strings.TrimSpace(r.FormValue("app_name"))
	appBundle := strings.TrimSpace(r.FormValue("app_bundle"))
	projectID := strings.TrimSpace(r.FormValue("project_id"))
	contextBefore := strings.TrimSpace(r.FormValue("context_before"))
	contextPrior := strings.TrimSpace(r.FormValue("context_prior"))
	contextHint := strings.TrimSpace(r.FormValue("context_hint"))
	prompt := strings.TrimSpace(r.FormValue("prompt"))
	useCloudRaw := strings.ToLower(strings.TrimSpace(r.FormValue("use_cloud_vocab")))

	var extraVocab []string
	if rawVocab := strings.TrimSpace(r.FormValue("vocabulary")); rawVocab != "" {
		if err := json.Unmarshal([]byte(rawVocab), &extraVocab); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid vocabulary JSON array")
			return
		}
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

	if model == "" {
		model = strings.TrimSpace(prov.DefaultASR)
		if model == "" {
			model = "qwen3-asr-flash"
		}
	}
	if !prov.IsModelAllowed(model) {
		httpx.WriteError(w, http.StatusForbidden, "model_not_allowed", "requested ASR model is not enabled by team admin")
		return
	}

	fieldCtx := joinNonEmptyLines(appName, contextHint, contextPrior, contextBefore)
	var words []string
	if prompt == "" {
		useCloud := useCloudRaw != "false"
		words, err = s.lookupASRVocabulary(r.Context(), u.UserID, fieldCtx, extraVocab, useCloud)
		if err != nil {
			httpx.WriteError(w, http.StatusServiceUnavailable, "vocab_unavailable", "vocabulary unavailable")
			return
		}
	}

	durMS := ParseWAVDurationMS(audioBytes)
	sampleRate := ParseWAVSampleRate(audioBytes)
	audioSeconds := float64(durMS) / 1000.0
	params := asrRequestParams{
		model:         model,
		language:      language,
		stage:         stage,
		takeID:        takeID,
		sourceType:    sourceType,
		appName:       appName,
		appBundle:     appBundle,
		projectID:     projectID,
		contextBefore: contextBefore,
		contextPrior:  contextPrior,
		contextHint:   contextHint,
		prompt:        prompt,
		words:         words,
		audioDataURI:  "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(audioBytes),
		sampleRate:    sampleRate,
	}

	includeWords := true
	text, usage, fullPrompt, status, callErr := s.invokeASRUpstream(r.Context(), prov.BaseURL, prov.APIKey, params, includeWords, true)
	if callErr != nil {
		writeASRUpstreamError(w, status, callErr)
		return
	}
	if status < 200 || status >= 300 {
		writeASRUpstreamStatus(w, status, text)
		return
	}

	retried := false
	echo := false
	contextDump := false

	// 1. Vocab dump guard: recognizer repeated the word list instead of speech.
	if len(words) > 0 && prompt == "" && echoesVocabulary(text, words) {
		retryText, retryUsage, retryPrompt, retryStatus, retryErr := s.invokeASRUpstream(r.Context(), prov.BaseURL, prov.APIKey, params, false, true)
		if retryErr == nil && retryStatus >= 200 && retryStatus < 300 {
			text = retryText
			usage = retryUsage
			fullPrompt = retryPrompt
			includeWords = false
			contextDump = true
			retried = true
		}
	}

	// 2. Field/context echo guard: recognizer echoed field or context text.
	// Exclude contextPrior from the shared-run check so 0.8 s hard-cut overlaps don't cause false redos.
	echoTarget := joinNonEmptyLines(appName, contextHint, contextBefore)
	if fieldCtx != "" && text != "" {
		exactEcho := text == fullPrompt || text == fieldCtx
		if exactEcho || (contextBefore != "" && echoesPrior(text, contextBefore, audioSeconds)) || (echoTarget != "" && echoesPrior(text, echoTarget, audioSeconds)) {
			redo, redoUsage, _, redoStatus, redoErr := s.invokeASRUpstream(r.Context(), prov.BaseURL, prov.APIKey, params, includeWords, false)
			if redoErr == nil && redoStatus >= 200 && redoStatus < 300 {
				cmpCtx := echoTarget
				if cmpCtx == "" {
					cmpCtx = fieldCtx
				}
				accept := exactEcho ||
					((strings.TrimSpace(redo) != "" || isNothingEcho(text, cmpCtx, redo)) &&
						utf8.RuneCountInString(redo) < int(0.8*float64(utf8.RuneCountInString(text))))
				if accept {
					text = redo
					usage = redoUsage
					echo = true
					retried = true
				}
			}
		}
	}

	// 3. Empty-answer safety net: Qwen3-ASR occasionally returns blank for audible speech
	// following context (e.g. a short tail chunk with context_prior). Retry once without context.
	if strings.TrimSpace(text) == "" && fieldCtx != "" && audioSeconds >= 0.4 {
		redo, redoUsage, _, redoStatus, redoErr := s.invokeASRUpstream(r.Context(), prov.BaseURL, prov.APIKey, params, includeWords, false)
		if redoErr == nil && redoStatus >= 200 && redoStatus < 300 && strings.TrimSpace(redo) != "" {
			text = redo
			usage = redoUsage
			retried = true
		}
	}

	if usage.ASRSeconds == 0 && durMS > 0 {
		usage.ASRSeconds = int64(math.Ceil(float64(durMS) / 1000.0))
	}
	if usage.ASRSeconds == 0 {
		usage.ASRSeconds = 1
	}

	_ = s.RecordUsage(r.Context(), u.UserID, model, "asr", takeID, usage)

	if s.assets != nil && stage != "chunk" && stage != "window" && stage != "preview" {
		s.assets.EnqueueASR(assets.ASRArchiveEvent{
			UserID:     u.UserID,
			TakeID:     takeID,
			SourceType: sourceType,
			AudioBytes: audioBytes,
			RawText:    text,
			DurationMS: durMS,
			ASRModel:   model,
			AppName:    appName,
			AppBundle:  appBundle,
			ProjectID:  projectID,
			Timestamp:  time.Now().UTC(),
		})
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"text":         text,
		"model":        model,
		"duration_ms":  durMS,
		"asr_seconds":  usage.ASRSeconds,
		"retried":      retried,
		"echo":         echo,
		"context_dump": contextDump,
	})
}

func (s *Service) isNativeASRModel(model string) bool {
	if usesNativeDashScopeASR(model) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(model))
	if low == "" {
		return false
	}
	_, ok := s.nativeModels.Load(low)
	return ok
}

func (s *Service) invokeASRUpstream(ctx context.Context, baseURL, apiKey string, p asrRequestParams, includeWords, includeContext bool) (string, UsageMetrics, string, int, error) {
	native := s.isNativeASRModel(p.model)
	text, usage, sentPrompt, status, err := s.callASRProtocol(ctx, baseURL, apiKey, p, includeWords, includeContext, native)
	// Unknown Model Studio speech models may reject OpenAI-compatible chat/completions with 4xx
	// (e.g., 400/404 model_not_supported) and only work on DashScope's native API: probe once and cache.
	if err == nil && !native && status >= 400 && status < 500 && status != http.StatusTooManyRequests && status != http.StatusRequestTimeout && status != http.StatusUnauthorized && status != http.StatusPaymentRequired && status != http.StatusForbidden {
		nText, nUsage, nPrompt, nStatus, nErr := s.callASRProtocol(ctx, baseURL, apiKey, p, includeWords, includeContext, true)
		if nErr == nil && nStatus >= 200 && nStatus < 300 {
			s.nativeModels.Store(strings.ToLower(strings.TrimSpace(p.model)), true)
			return nText, nUsage, nPrompt, nStatus, nil
		}
	}
	return text, usage, sentPrompt, status, err
}

func (s *Service) callASRProtocol(ctx context.Context, baseURL, apiKey string, p asrRequestParams, includeWords, includeContext, native bool) (string, UsageMetrics, string, int, error) {
	var targetURL string
	var payload map[string]any
	var sentPrompt string

	if native {
		targetURL = DashScopeNativeURL(baseURL)
		payload, sentPrompt = buildNativeASRPayload(p, includeWords, includeContext)
	} else {
		targetURL = strings.TrimRight(baseURL, "/") + "/chat/completions"
		payload, sentPrompt = buildCompatibleASRPayload(p, includeWords, includeContext)
	}

	outBody, err := json.Marshal(payload)
	if err != nil {
		return "", UsageMetrics{}, sentPrompt, 0, fmt.Errorf("encode upstream payload: %w", err)
	}

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(outBody))
	if err != nil {
		return "", UsageMetrics{}, sentPrompt, 0, fmt.Errorf("build upstream request: %w", err)
	}
	upReq.Header.Set("Authorization", "Bearer "+apiKey)
	upReq.Header.Set("Content-Type", "application/json")

	upResp, err := s.httpClient.Do(upReq)
	if err != nil {
		return "", UsageMetrics{}, sentPrompt, 0, err
	}
	defer upResp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(upResp.Body, 16<<20))
	if err != nil {
		return "", UsageMetrics{}, sentPrompt, 0, err
	}

	if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
		return truncate(string(respBytes), 400), UsageMetrics{}, sentPrompt, upResp.StatusCode, nil
	}

	if native {
		text, usage := parseNativeASRResponse(respBytes)
		return text, usage, sentPrompt, upResp.StatusCode, nil
	}
	text, usage := parseChatResponse(respBytes)
	return text, usage, sentPrompt, upResp.StatusCode, nil
}

func buildCompatibleASRPayload(p asrRequestParams, includeWords, includeContext bool) (map[string]any, string) {
	var lines []string
	if includeWords {
		if p.prompt != "" {
			lines = append(lines, p.prompt)
		} else if len(p.words) > 0 {
			lines = append(lines, strings.Join(p.words, ", "))
		}
	}
	if includeContext {
		if ctxText := joinNonEmptyLines(p.appName, p.contextHint, p.contextPrior, p.contextBefore); ctxText != "" {
			lines = append(lines, ctxText)
		}
	}
	systemText := strings.Join(lines, "\n")

	asrOpts := map[string]any{
		"enable_itn": true,
	}
	if p.language != "" {
		asrOpts["language"] = p.language
	}

	payload := map[string]any{
		"model":  p.model,
		"stream": false,
		"messages": []map[string]any{
			{
				"role": "system",
				"content": []map[string]any{
					{"type": "text", "text": systemText},
				},
			},
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "input_audio", "input_audio": map[string]string{"data": p.audioDataURI}},
				},
			},
		},
		"asr_options": asrOpts,
	}
	return payload, systemText
}

func buildNativeASRPayload(p asrRequestParams, includeWords, includeContext bool) (map[string]any, string) {
	var lines []string
	if includeWords && p.prompt != "" {
		lines = append(lines, p.prompt)
	}
	if includeContext {
		if ctxText := joinNonEmptyLines(p.appName, p.contextHint, p.contextPrior, p.contextBefore); ctxText != "" {
			lines = append(lines, ctxText)
		}
	}
	contextTurn := tailRunes(strings.Join(lines, "\n"), nativeContextRunes)

	messages := make([]map[string]any, 0, 2)
	if contextTurn != "" {
		messages = append(messages, map[string]any{
			"role": "user",
			"content": []map[string]any{
				{"type": "input_text", "text": contextTurn},
			},
		})
	}
	messages = append(messages, map[string]any{
		"role": "user",
		"content": []map[string]any{
			{"type": "input_audio", "input_audio": map[string]string{"data": p.audioDataURI}},
		},
	})

	sr := p.sampleRate
	if sr <= 0 {
		sr = 16000
	}
	params := map[string]any{
		"format":      "wav",
		"sample_rate": strconv.Itoa(sr),
	}
	if p.language != "" {
		params["language_hints"] = []string{p.language}
	}
	if includeWords && p.prompt == "" && len(p.words) > 0 {
		limit := len(p.words)
		if limit > nativeMaxVocabTerms {
			limit = nativeMaxVocabTerms
		}
		vocabMap := make(map[string]int, limit)
		for i := 0; i < limit; i++ {
			weight := 5
			if i < nativeSuperVocabCnt {
				weight = 50
			}
			vocabMap[p.words[i]] = weight
		}
		params["vocabulary"] = vocabMap
	}

	payload := map[string]any{
		"model": p.model,
		"input": map[string]any{
			"messages": messages,
		},
		"parameters": params,
	}
	return payload, contextTurn
}

func writeASRUpstreamError(w http.ResponseWriter, _ int, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		httpx.WriteError(w, http.StatusGatewayTimeout, "timeout", "upstream ASR request timed out")
		return
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		httpx.WriteError(w, http.StatusGatewayTimeout, "timeout", "upstream ASR request timed out")
		return
	}
	httpx.WriteError(w, http.StatusBadGateway, "upstream_error", "upstream ASR request failed")
}

func writeASRUpstreamStatus(w http.ResponseWriter, status int, detail string) {
	msg := fmt.Sprintf("upstream ASR returned HTTP %d", status)
	if detail != "" {
		msg = msg + ": " + detail
	}
	switch status {
	case http.StatusTooManyRequests:
		httpx.WriteError(w, http.StatusTooManyRequests, "rate_limited", "upstream ASR rate limit exceeded")
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		httpx.WriteError(w, http.StatusGatewayTimeout, "timeout", "upstream ASR request timed out")
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		httpx.WriteError(w, http.StatusUnprocessableEntity, "upstream_rejected", msg)
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
		httpx.WriteError(w, http.StatusServiceUnavailable, "provider_error", msg)
	default:
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
	}
}

// usesNativeDashScopeASR reports whether model requires DashScope's native
// multimodal-generation API instead of the OpenAI-compatible chat endpoint.
func usesNativeDashScopeASR(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(low, "qwen-audio-") || strings.HasPrefix(low, "fun-asr-flash")
}

func joinNonEmptyLines(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n")
}

func tailRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[len(r)-maxRunes:])
}

func bareText(s string) []rune {
	if s == "" {
		return nil
	}
	normalized := strings.ToLower(norm.NFKC.String(s))
	out := make([]rune, 0, len(normalized))
	for _, r := range normalized {
		if unicode.In(r, unicode.P, unicode.Z, unicode.C, unicode.S) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func longestSharedRun(a, b string) int {
	ra := bareText(a)
	rb := bareText(b)
	if len(ra) == 0 || len(rb) == 0 {
		return 0
	}
	best := 0
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for _, ca := range ra {
		for j, cb := range rb {
			if ca == cb {
				v := prev[j] + 1
				cur[j+1] = v
				if v > best {
					best = v
				}
			} else {
				cur[j+1] = 0
			}
		}
		prev, cur = cur, prev
	}
	return best
}

func isCJK(r rune) bool {
	return (r >= 0x3040 && r <= 0x30FF) || (r >= 0x3400 && r <= 0x9FFF) || (r >= 0xAC00 && r <= 0xD7AF)
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsNumber(r) || r == '_'
}

func isVowel(r rune) bool {
	switch r {
	case 'a', 'e', 'i', 'o', 'u', 'y',
		'à', 'á', 'â', 'ã', 'ä', 'å', 'æ',
		'è', 'é', 'ê', 'ë',
		'ì', 'í', 'î', 'ï',
		'ò', 'ó', 'ô', 'õ', 'ö', 'ø', 'œ',
		'ù', 'ú', 'û', 'ü', 'ý', 'ÿ',
		'а', 'е', 'ё', 'и', 'о', 'у', 'ы', 'э', 'ю', 'я':
		return true
	default:
		return false
	}
}

func countSyllables(text string) int {
	if text == "" {
		return 0
	}
	normalized := norm.NFKC.String(text)
	total := 0
	inNonCJK := false
	inVowel := false
	vowelGroups := 0

	flushNonCJK := func() {
		if inNonCJK {
			if vowelGroups > 0 {
				total += vowelGroups
			} else {
				total++
			}
			inNonCJK = false
			inVowel = false
			vowelGroups = 0
		}
	}

	for _, r := range normalized {
		if !isWordRune(r) {
			flushNonCJK()
			continue
		}
		if isCJK(r) {
			flushNonCJK()
			total++
			continue
		}
		inNonCJK = true
		if isVowel(unicode.ToLower(r)) {
			if !inVowel {
				vowelGroups++
				inVowel = true
			}
		} else {
			inVowel = false
		}
	}
	flushNonCJK()
	return total
}

func echoesPrior(text, prior string, seconds float64) bool {
	if text == "" || prior == "" {
		return false
	}
	if seconds >= 1 && float64(countSyllables(text)) > maxSyllablesPerSec*seconds {
		return true
	}
	return longestSharedRun(text, prior) >= echoRunThreshold
}

func isNothingEcho(text, fieldCtx, redo string) bool {
	if strings.TrimSpace(redo) != "" {
		return false
	}
	bareLen := len(bareText(text))
	if bareLen == 0 {
		return false
	}
	return longestSharedRun(text, fieldCtx) >= int(0.8*float64(bareLen))
}

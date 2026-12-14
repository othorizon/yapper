package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/config"
	"github.com/blurt/team-server/internal/db"
	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/server"
)

type mockMentalModelCreate struct {
	Bank string
	Req  memory.CreateMentalModelRequest
}

type mockMentalModelUpdate struct {
	Bank    string
	ModelID string
	Req     memory.UpdateMentalModelRequest
}

type mockMentalModelRefresh struct {
	Bank    string
	ModelID string
	Mode    string
}

type mockMentalModelClear struct {
	Bank    string
	ModelID string
}

type mockHindsightServer struct {
	mu            sync.Mutex
	docs          map[string]map[string]memory.DocumentItem // bank -> docID -> doc
	mentalModels  map[string]map[string]memory.MentalModel  // bank -> modelID -> model
	mmTriggerMode map[string]map[string]string              // bank -> modelID -> trigger.mode
	mmCreates     []mockMentalModelCreate
	mmUpdates     []mockMentalModelUpdate
	mmRefreshes   []mockMentalModelRefresh
	mmClears      []mockMentalModelClear
	mmNextContent map[string]string // bank -> next refresh content override (optional)
	deletedCalls []string
	bankDeletes  []string
	// bankDeleteUnsupported answers DELETE /banks/{bank} with 405, like a
	// Hindsight without bank deletion.
	bankDeleteUnsupported bool
	lastTags              []string
	lastMatch             string
	// down makes every request fail with 503 (Hindsight unreachable).
	down bool
	// onMentalModelRefresh, when set, runs while a mental model refresh is in flight.
	onMentalModelRefresh func(bank, modelID, mode string)
	srv                  *httptest.Server
}

func newMockHindsightServer() *mockHindsightServer {
	m := &mockHindsightServer{
		docs:          map[string]map[string]memory.DocumentItem{},
		mentalModels:  map[string]map[string]memory.MentalModel{},
		mmTriggerMode: map[string]map[string]string{},
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/v1/default/banks/")
		parts := strings.Split(path, "/")
		if len(parts) == 1 && parts[0] != "" && r.Method == http.MethodDelete {
			if m.bankDeleteUnsupported {
				w.WriteHeader(http.StatusMethodNotAllowed)
				_, _ = w.Write([]byte(`{"detail":"Method Not Allowed"}`))
				return
			}
			bank := parts[0]
			m.bankDeletes = append(m.bankDeletes, bank)
			if _, ok := m.docs[bank]; !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = fmt.Fprintf(w, `{"detail":"Bank '%s' not found"}`, bank)
				return
			}
			delete(m.docs, bank)
			delete(m.mentalModels, bank)
			delete(m.mmTriggerMode, bank)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		if len(parts) < 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		bank := parts[0]
		if m.docs[bank] == nil {
			m.docs[bank] = map[string]memory.DocumentItem{}
		}
		switch {
		case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "memories":
			var body struct {
				Items []memory.DocumentItem `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, it := range body.Items {
				m.docs[bank][it.DocumentID] = it
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))

		case r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "documents":
			ids := make([]string, 0, len(m.docs[bank]))
			for id := range m.docs[bank] {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			limit, offset := 100, 0
			if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
				limit = v
			}
			if v, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && v > 0 {
				offset = v
			}
			items := []map[string]any{}
			for i := offset; i < len(ids) && i < offset+limit; i++ {
				items = append(items, map[string]any{"id": ids[i], "bank_id": bank})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(ids), "limit": limit, "offset": offset})

		case r.Method == http.MethodDelete && len(parts) == 3 && parts[1] == "documents":
			docID := parts[2]
			delete(m.docs[bank], docID)
			m.deletedCalls = append(m.deletedCalls, bank+"/"+docID)
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "memories" && parts[2] == "recall":
			var req struct {
				Query     string   `json:"query"`
				Tags      []string `json:"tags"`
				TagsMatch string   `json:"tags_match"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.lastTags = append([]string{}, req.Tags...)
			m.lastMatch = req.TagsMatch
			allowed := map[string]bool{}
			for _, tg := range req.Tags {
				allowed[tg] = true
			}
			results := make([]map[string]any, 0)
			for _, doc := range m.docs[bank] {
				if len(allowed) > 0 {
					hit := false
					for _, dt := range doc.Tags {
						if allowed[dt] {
							hit = true
							break
						}
					}
					if !hit {
						continue
					}
				}
				results = append(results, map[string]any{
					"id":             "fact_" + doc.DocumentID,
					"text":           doc.Content,
					"document_id":    doc.DocumentID,
					"occurred_start": doc.Timestamp,
					"tags":           doc.Tags,
					"score":          0.92,
					"metadata":       doc.Metadata,
				})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})

		case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "reflect":
			var req struct {
				Query     string   `json:"query"`
				Tags      []string `json:"tags"`
				TagsMatch string   `json:"tags_match"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.lastTags = append([]string{}, req.Tags...)
			m.lastMatch = req.TagsMatch
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     fmt.Sprintf("Reflect synthesis for %q across %d docs in %s", req.Query, len(m.docs[bank]), bank),
				"based_on": []any{},
			})

		case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "mental-models":
			var req memory.CreateMentalModelRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if m.mentalModels[bank] == nil {
				m.mentalModels[bank] = map[string]memory.MentalModel{}
			}
			if m.mmTriggerMode[bank] == nil {
				m.mmTriggerMode[bank] = map[string]string{}
			}
			if _, exists := m.mentalModels[bank][req.ID]; exists {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"detail":"mental model already exists"}`))
				return
			}
			m.mmCreates = append(m.mmCreates, mockMentalModelCreate{Bank: bank, Req: req})
			triggerMode := strings.TrimSpace(req.Trigger.Mode)
			if triggerMode == "" {
				triggerMode = "full"
			}
			m.mmTriggerMode[bank][req.ID] = triggerMode
			tr := req.Trigger
			m.mentalModels[bank][req.ID] = memory.MentalModel{
				ID:          req.ID,
				BankID:      bank,
				Name:        req.Name,
				SourceQuery: req.SourceQuery,
				Tags:        append([]string(nil), req.Tags...),
				MaxTokens:   req.MaxTokens,
				Trigger:     &tr,
				Content:     "",
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"operation_id":"op_create"}`))

		case r.Method == http.MethodPatch && len(parts) == 3 && parts[1] == "mental-models":
			modelID := parts[2]
			mm, ok := m.mentalModels[bank][modelID]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"detail":"mental model not found"}`))
				return
			}
			var req memory.UpdateMentalModelRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.mmUpdates = append(m.mmUpdates, mockMentalModelUpdate{Bank: bank, ModelID: modelID, Req: req})
			if req.Name != "" {
				mm.Name = req.Name
			}
			if req.SourceQuery != "" {
				mm.SourceQuery = req.SourceQuery
			}
			if len(req.Tags) > 0 {
				mm.Tags = append([]string(nil), req.Tags...)
			}
			if req.MaxTokens > 0 {
				mm.MaxTokens = req.MaxTokens
			}
			if req.Trigger != nil {
				tr := *req.Trigger
				mm.Trigger = &tr
				if strings.TrimSpace(tr.Mode) != "" {
					if m.mmTriggerMode[bank] == nil {
						m.mmTriggerMode[bank] = map[string]string{}
					}
					m.mmTriggerMode[bank][modelID] = strings.TrimSpace(tr.Mode)
				}
			}
			m.mentalModels[bank][modelID] = mm
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(mm)

		case r.Method == http.MethodGet && len(parts) == 3 && parts[1] == "mental-models":
			modelID := parts[2]
			mm, ok := m.mentalModels[bank][modelID]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"detail":"mental model not found"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(mm)

		case r.Method == http.MethodPost && len(parts) == 4 && parts[1] == "mental-models" && parts[3] == "refresh":
			modelID := parts[2]
			mm, ok := m.mentalModels[bank][modelID]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"detail":"mental model not found"}`))
				return
			}
			var raw map[string]any
			_ = json.NewDecoder(r.Body).Decode(&raw)
			wireMode, hasMode := raw["mode"].(string)
			if hasMode && wireMode != "full" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"detail":[{"type":"literal_error","loc":["body","mode"],"msg":"Input should be 'full'"}]}`))
				return
			}
			effectiveMode := wireMode
			if effectiveMode == "" {
				effectiveMode = m.mmTriggerMode[bank][modelID]
				if effectiveMode == "" {
					effectiveMode = "full"
				}
			}
			hook := m.onMentalModelRefresh
			if hook != nil {
				m.mu.Unlock()
				hook(bank, modelID, effectiveMode)
				m.mu.Lock()
			}
			m.mmRefreshes = append(m.mmRefreshes, mockMentalModelRefresh{Bank: bank, ModelID: modelID, Mode: effectiveMode})
			if next, ok := m.mmNextContent[bank]; ok {
				mm.Content = next
				delete(m.mmNextContent, bank)
			} else {
				mm.Content = fmt.Sprintf("Overview (%s) across %d docs in %s", effectiveMode, len(m.docs[bank]), bank)
			}
			mm.LastRefreshedAt = time.Now().UTC().Format(time.RFC3339)
			m.mentalModels[bank][modelID] = mm
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(mm)

		case r.Method == http.MethodPost && len(parts) == 4 && parts[1] == "mental-models" && parts[3] == "clear":
			modelID := parts[2]
			m.mmClears = append(m.mmClears, mockMentalModelClear{Bank: bank, ModelID: modelID})
			if m.mentalModels[bank] != nil {
				if mm, ok := m.mentalModels[bank][modelID]; ok {
					mm.Content = ""
					m.mentalModels[bank][modelID] = mm
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":""}`))

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return m
}

func (m *mockHindsightServer) Close() { m.srv.Close() }

// BanksOutside lists banks holding documents whose names start with none of prefixes.
func (m *mockHindsightServer) BanksOutside(prefixes ...string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for bank, docs := range m.docs {
		if len(docs) == 0 {
			continue
		}
		ok := false
		for _, p := range prefixes {
			if strings.HasPrefix(bank, p) {
				ok = true
				break
			}
		}
		if !ok {
			out = append(out, bank)
		}
	}
	return out
}

// DocCount returns how many documents bank holds.
func (m *mockHindsightServer) DocCount(bank string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.docs[bank])
}

// DocContent returns a document's content ("" when missing).
func (m *mockHindsightServer) DocContent(bank, docID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.docs[bank][docID].Content
}

// DocTags returns a document's tags (nil when missing).
func (m *mockHindsightServer) DocTags(bank, docID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.docs[bank][docID].Tags...)
}

func (m *mockHindsightServer) HasDoc(bank, docID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.docs[bank] == nil {
		return false
	}
	_, ok := m.docs[bank][docID]
	return ok
}

// BankDeletes lists the banks DELETE /banks/{bank} was called for, in order.
func (m *mockHindsightServer) BankDeletes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.bankDeletes...)
}

// DeletedDocs lists the "bank/doc" pairs deleted one by one, in order.
func (m *mockHindsightServer) DeletedDocs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.deletedCalls...)
}

// SetBankDeleteUnsupported makes DELETE /banks/{bank} answer 405.
func (m *mockHindsightServer) SetBankDeleteUnsupported(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bankDeleteUnsupported = v
}

func (m *mockHindsightServer) SetDown(down bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down = down
}

func (m *mockHindsightServer) MentalModelCreates(bank string) []mockMentalModelCreate {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []mockMentalModelCreate
	for _, c := range m.mmCreates {
		if bank == "" || c.Bank == bank {
			out = append(out, c)
		}
	}
	return out
}

func (m *mockHindsightServer) MentalModelUpdates(bank string) []mockMentalModelUpdate {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []mockMentalModelUpdate
	for _, u := range m.mmUpdates {
		if bank == "" || u.Bank == bank {
			out = append(out, u)
		}
	}
	return out
}

func (m *mockHindsightServer) SetMentalModelSourceQuery(bank, modelID, query string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mentalModels[bank] == nil {
		return
	}
	mm, ok := m.mentalModels[bank][modelID]
	if !ok {
		return
	}
	mm.SourceQuery = query
	m.mentalModels[bank][modelID] = mm
}

func (m *mockHindsightServer) SetNextMentalModelContent(bank, content string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mmNextContent == nil {
		m.mmNextContent = map[string]string{}
	}
	m.mmNextContent[bank] = content
}

func (m *mockHindsightServer) MentalModelRefreshes(bank string) []mockMentalModelRefresh {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []mockMentalModelRefresh
	for _, r := range m.mmRefreshes {
		if bank == "" || r.Bank == bank {
			out = append(out, r)
		}
	}
	return out
}

func (m *mockHindsightServer) MentalModelClears(bank string) []mockMentalModelClear {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []mockMentalModelClear
	for _, c := range m.mmClears {
		if bank == "" || c.Bank == bank {
			out = append(out, c)
		}
	}
	return out
}

func TestHindsightMemoryVocabReportsAndAdminPagination(t *testing.T) {
	dbURL := testDatabaseURL(t)
	ctx := context.Background()
	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL not reachable at %s (%v); start via `docker compose up -d postgres`", dbURL, err)
	}
	defer pool.Close()

	// Fresh schema + migration
	_, _ = pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	// Verify pre-feature isolation rule directly: insert an older row & simulate migration update logic
	mockHS := newMockHindsightServer()
	defer mockHS.Close()

	mockDashScope := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-hindsight-test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data":  []map[string]any{{"embedding": []float64{0.1, 0.2, 0.3}, "index": 0}},
				"usage": map[string]any{"prompt_tokens": 18, "total_tokens": 18},
			})
			return
		}
		// Work signal extraction prompt
		if strings.Contains(string(raw), "work_items") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{
						"content": `{"work_items":[{"take_id":"take-work-1","summary":"Alice 调整了 OSS 分片上传阈值为 16MB 并补充了超时重试"}],"vocab":[{"term":"Hindsight","sounds_like":["handinsight"]}]}`,
					}},
				},
				"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 45, "total_tokens": 165},
			})
			return
		}
		// Daily report polish or generic chat
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "## 2026-12-04 团队日报\n- Alice 调整了 OSS 分片上传阈值为 16MB"}},
			},
			"usage": map[string]any{"prompt_tokens": 90, "completion_tokens": 30, "total_tokens": 120},
		})
	}))
	defer mockDashScope.Close()

	cfg := &config.Config{
		Port:                    8080,
		PublicBaseURL:           "http://127.0.0.1:8080",
		JWTSigningKey:           "test-jwt-secret-hindsight",
		EncryptionKey:           "test-enc-secret-hindsight",
		InitialAdminEmails:      map[string]struct{}{"alice@company.com": {}},
		DevLocalAuth:            true,
		AccessTokenTTL:          15 * time.Minute,
		RefreshTokenTTL:         30 * 24 * time.Hour,
		DesktopCodeTTL:          60 * time.Second,
		HandoffTokenTTL:         24 * time.Hour,
		DefaultTokenLimit:       50_000_000,
		DefaultASRSecondsLimit:  360_000,
		DashScopeBaseURL:        mockDashScope.URL,
		DashScopeAPIKey:         "sk-hindsight-test",
		DefaultASRModel:         "qwen3-asr-flash",
		DefaultTextModel:        "deepseek-v4.1-flash",
		DefaultVisionModel:      "qwen3.6-flash",
		DefaultEmbeddingModel:   "text-embedding-v3",
		HindsightBaseURL:        mockHS.srv.URL,
		HindsightInternalToken:  "blt_int_test_token_123",
		TeamTimezone:            "Asia/Shanghai",
		DailyReportFinalizeHour: 2,
		MemoryWindowIdle:        10 * time.Minute,
		MemoryWindowMaxSpan:     15 * time.Minute,
		MemoryWorkerEnabled:     false, // deterministic manual triggers in tests
		OSSPresignTTL:           10 * time.Minute,
		AssetWorkers:            2,
		OrganizeWorkers:         1,
	}

	ossMock := newMemOSS()
	app := server.NewApp(cfg, pool, ossMock, nil)
	defer app.Close()

	ts := httptest.NewServer(app.Router)
	defer ts.Close()

	doJSON := func(method, path, token string, body any) (int, map[string]any) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// 1. Login Alice (admin) & Bob (member)
	aliceLogin := devLogin(t, ts.URL, "alice@company.com", "Alice")
	aliceToken := aliceLogin.Tokens.AccessToken
	aliceID := aliceLogin.User.UserID.String()

	bobLogin := devLogin(t, ts.URL, "bob@company.com", "Bob")
	bobToken := bobLogin.Tokens.AccessToken
	bobID := bobLogin.User.UserID.String()

	// 2. Test Internal Metered LLM & Embedding Proxy (rejects bad token, accepts valid token, logs user_id=NULL, zero user quota deduction)
	code, _ := doJSON("POST", "/internal/llm/v1/chat/completions", "wrong-token", map[string]any{
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if code != 401 {
		t.Fatalf("expected 401 for bad internal token, got %d", code)
	}
	code, _ = doJSON("POST", "/internal/llm/v1/chat/completions", cfg.HindsightInternalToken, map[string]any{
		"messages": []map[string]string{{"role": "user", "content": "extract entities"}},
	})
	if code != 200 {
		t.Fatalf("internal chat proxy failed: %d", code)
	}
	code, _ = doJSON("POST", "/internal/llm/v1/embeddings", cfg.HindsightInternalToken, map[string]any{
		"input": "OSS multipart threshold",
	})
	if code != 200 {
		t.Fatalf("internal embeddings proxy failed: %d", code)
	}
	// Verify Alice's personal token_used is still 0
	_, aliceBoot := doJSON("GET", "/api/v1/bootstrap", aliceToken, nil)
	if aliceBoot["quota"].(map[string]any)["token_used"].(float64) != 0 {
		t.Fatalf("expected system internal calls NOT to deduct Alice quota, got %v", aliceBoot["quota"])
	}
	// Verify admin usage ledger shows system entries with user_id=system & job_type=memory
	code, sysLedger := doJSON("GET", "/api/v1/admin/usage/ledger?user_id=system&job_type=memory&page=1&page_size=20", aliceToken, nil)
	if code != 200 || sysLedger["total"].(float64) < 2 {
		t.Fatalf("expected >=2 system memory ledger entries, got %d %v", code, sysLedger)
	}

	// 3. The member memory prefs (team-activity switch, app blacklist) are gone.
	_, prefsResp := doJSON("GET", "/api/v1/memory/prefs", aliceToken, nil)
	if _, ok := prefsResp["prefs"]; ok {
		t.Fatalf("GET /api/v1/memory/prefs must be gone, got %v", prefsResp)
	}

	// 4. Ingest 3 dictations for Alice. With no team pool they all land in
	//    Unassigned: personal memory only, never a shared bank, no work-signal
	//    filtering. Legacy team fields in the body are ignored.
	now := time.Now().UTC()
	_, _ = doJSON("POST", "/api/v1/assets/voice/finalize", aliceToken, map[string]any{
		"take_id":        "take-wechat-1",
		"source_type":    "dictation",
		"raw_text":       "周末去超市买菜",
		"polished_text":  "周末去超市买菜。",
		"app_name":       "微信",
		"app_bundle":     "com.tencent.xinWeChat",
		"team_eligible":  false,
		"exclude_reason": "app_excluded",
		"timestamp":      now.Format(time.RFC3339),
	})
	_, _ = doJSON("POST", "/api/v1/assets/voice/finalize", aliceToken, map[string]any{
		"take_id":       "take-personal-1",
		"source_type":   "dictation",
		"raw_text":      "今晚吃什么好呢",
		"polished_text": "今晚吃什么好呢？",
		"app_name":      "Notes",
		"app_bundle":    "com.apple.Notes",
		"team_eligible": true,
		"timestamp":     now.Add(10 * time.Second).Format(time.RFC3339),
	})
	// Archive WAV audio for take-work-1 so we can also test OSS deletion & presigned playback URL
	wavKey := fmt.Sprintf("users/%s/asr-audio/%s/take-work-1.wav", aliceID, now.Format("2006/01/02"))
	_, _ = ossMock.PutObject(ctx, wavKey, "audio/wav", testWAVBytes())
	_, _ = doJSON("POST", "/api/v1/assets/voice/finalize", aliceToken, map[string]any{
		"take_id":       "take-work-1",
		"source_type":   "dictation",
		"raw_text":      "把 OSS 分片上传阈值调成了 16MB 并集成了 handinsight",
		"polished_text": "把 OSS 分片上传阈值调成了 16MB 并集成了 handinsight。",
		"audio_path":    wavKey,
		"app_name":      "Cursor",
		"app_bundle":    "com.todesktop.cursor",
		"timestamp":     now.Add(20 * time.Second).Format(time.RFC3339),
	})

	// Run episode processing immediately (forceFlush=true)
	if err := app.Memory.ProcessPendingEpisodes(ctx, true); err != nil {
		t.Fatalf("ProcessPendingEpisodes failed: %v", err)
	}

	// Verify states via member sync API
	code, syncResp := doJSON("GET", "/api/v1/assets/voice?source_type=dictation", aliceToken, nil)
	if code != 200 || syncResp["total"].(float64) != 3 {
		t.Fatalf("expected 3 dictations in member sync, got %d %v", code, syncResp)
	}
	byTake := map[string]map[string]any{}
	for _, raw := range syncResp["assets"].([]any) {
		row := raw.(map[string]any)
		byTake[row["take_id"].(string)] = row
	}
	for take, row := range byTake {
		if row["project_memory_status"] != "unassigned" || row["project_id"] != nil {
			t.Fatalf("expected %s Unassigned (project_id null, project_memory_status unassigned), got %v", take, row)
		}
		for _, gone := range []string{"team_memory_status", "team_exclude_reason", "team_summary", "team_doc_id"} {
			if _, ok := row[gone]; ok {
				t.Fatalf("dictation %s still carries %s: %v", take, gone, row)
			}
		}
	}
	workPersonalDoc, _ := byTake["take-work-1"]["personal_doc_id"].(string)
	if workPersonalDoc == "" || !mockHS.HasDoc(memory.UserBankID(uuid.MustParse(aliceID)), workPersonalDoc) {
		t.Fatalf("expected take-work-1 in Alice's personal bank, got %v", byTake["take-work-1"])
	}
	if banks := mockHS.BanksOutside("user_"); len(banks) != 0 {
		t.Fatalf("Unassigned dictations must only reach personal banks, got writes to %v", banks)
	}

	// Test presigned audio playback URL (owner succeeds, Bob gets 404)
	code, audioResp := doJSON("GET", "/api/v1/assets/voice/take-work-1/audio-url", aliceToken, nil)
	if code != 200 || !strings.Contains(audioResp["download_url"].(string), "take-work-1.wav") {
		t.Fatalf("expected owner presigned audio url, got %d %v", code, audioResp)
	}
	code, _ = doJSON("GET", "/api/v1/assets/voice/take-work-1/audio-url", bobToken, nil)
	if code != 404 {
		t.Fatalf("expected Bob to be denied Alice's dictation audio (404), got %d", code)
	}

	// 5. Create Alice's private project + shared project with Bob, sync items & test MCP ACL!
	_, privProj := doJSON("POST", "/api/v1/projects", aliceToken, map[string]any{"name": "SecretRoadmap", "key": "SEC"})
	privProjID := privProj["project"].(map[string]any)["id"].(string)
	_, privItem := doJSON("POST", "/api/v1/items", aliceToken, map[string]any{
		"project_id": privProjID,
		"title":      "Private M&A negotiation notes",
		"kind":       "task",
		"body_md":    "Confidential details only for Alice",
	})
	privItemID := privItem["item"].(map[string]any)["id"].(string)
	_ = app.Memory.SyncItem(ctx, privItemID)

	_, sharedProj := doJSON("POST", "/api/v1/projects", aliceToken, map[string]any{"name": "YapperCore", "key": "CORE", "visibility": "invite_only"})
	sharedProjID := sharedProj["project"].(map[string]any)["id"].(string)
	if code, resp := doJSON("PATCH", "/api/v1/projects/"+sharedProjID, aliceToken, map[string]any{"daily_report_enabled": true}); code != 200 {
		t.Fatalf("turn on daily report: %d %v", code, resp)
	}
	_, _ = doJSON("PUT", "/api/v1/projects/"+sharedProjID+"/shares", aliceToken, map[string]any{
		"target_user_id": bobID,
		"permission":     "read",
	})
	_, sharedItem := doJSON("POST", "/api/v1/items", aliceToken, map[string]any{
		"project_id":     sharedProjID,
		"project_shared": true,
		"title":          "Upgrade pgvector index",
		"kind":           "feature",
		"state":          "done",
		"body_md":        "Switched docker-compose to pgvector:pg17",
	})
	sharedItemID := sharedItem["item"].(map[string]any)["id"].(string)
	_ = app.Memory.SyncItem(ctx, sharedItemID)

	// Mint MCP token for Bob
	_, bobMCPResp := doJSON("POST", "/api/v1/auth/mcp-tokens", bobToken, map[string]any{"name": "bob-cli"})
	bobMCPToken := bobMCPResp["token"].(string)

	callMCP := func(mcpTok, tool string, args map[string]any) (int, map[string]any) {
		code, resp := doJSON("POST", "/mcp", mcpTok, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": tool, "arguments": args},
		})
		return code, resp
	}

	// recall_memory no longer takes a team scope.
	_, teamRecall := callMCP(bobMCPToken, "recall_memory", map[string]any{"query": "OSS pgvector", "scope": "team"})
	if teamRecall["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected recall_memory scope=team to be rejected, got %v", teamRecall)
	}
	_, toolList := doJSON("POST", "/mcp", bobMCPToken, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	toolsJSON, _ := json.Marshal(toolList)
	if strings.Contains(string(toolsJSON), `"team"`) {
		t.Fatalf("MCP tool schemas must not offer a team scope: %s", toolsJSON)
	}

	// Bob recalls everything he can see -> never Alice's dictations or private project.
	code, mcpRecall := callMCP(bobMCPToken, "recall_memory", map[string]any{"query": "OSS pgvector", "scope": "all"})
	if code != 200 || mcpRecall["result"].(map[string]any)["isError"] != false {
		t.Fatalf("MCP recall_memory failed: %d %v", code, mcpRecall)
	}
	recallText := mcpRecall["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(recallText, "Private M&A") || strings.Contains(recallText, "16MB") {
		t.Fatalf("unexpected Bob recall_memory output (ACL check failed): %s", recallText)
	}

	// Bob explicitly requesting Alice's private project_id must fail (isError: true)
	_, privRecall := callMCP(bobMCPToken, "recall_memory", map[string]any{"query": "secret", "scope": "all", "project_id": privProjID})
	if privRecall["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected Bob accessing Alice private project via recall_memory to error, got %v", privRecall)
	}

	// A project note goes to that project's bank, never a team bank.
	_, aliceMCPResp := doJSON("POST", "/api/v1/auth/mcp-tokens", aliceToken, map[string]any{"name": "alice-cli"})
	aliceMCPToken := aliceMCPResp["token"].(string)
	_, saveProj := callMCP(aliceMCPToken, "save_memory_note", map[string]any{
		"title": "Index choice", "content": "We keep HNSW for pgvector", "scope": "project", "project_id": sharedProjID,
	})
	if saveProj["result"].(map[string]any)["isError"] != false {
		t.Fatalf("expected owner project save_memory_note to succeed, got %v", saveProj)
	}
	if banks := mockHS.BanksOutside("user_", "project_"); len(banks) != 0 {
		t.Fatalf("memory must only use personal and project banks, got writes to %v", banks)
	}
	// The project's bank holds its item and now the note.
	if n := mockHS.DocCount("project_" + sharedProjID); n != 2 || !mockHS.HasDoc("project_"+sharedProjID, "item_"+sharedItemID) {
		t.Fatalf("expected the item and the project note in project_%s, got %d docs", sharedProjID, n)
	}

	// Bob has only READ permission on sharedProj -> save_memory_note(scope=project) must fail; scope=mine succeeds
	_, saveDenied := callMCP(bobMCPToken, "save_memory_note", map[string]any{
		"content": "Attempted write to read-only project", "scope": "project", "project_id": sharedProjID,
	})
	if saveDenied["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected read-only member save_memory_note to fail, got %v", saveDenied)
	}
	_, saveMine := callMCP(bobMCPToken, "save_memory_note", map[string]any{
		"title": "Personal tip", "content": "Remember to test pgvector", "scope": "mine",
	})
	if saveMine["result"].(map[string]any)["isError"] != false {
		t.Fatalf("expected personal save_memory_note to succeed, got %v", saveMine)
	}

	// 6. Project daily report generation, finalization, HTTP query & MCP get_project_daily_report.
	// The items above landed today; run the scheduler round at 02:30 tomorrow
	// (team timezone) so it finalizes today's report, instead of waiting.
	// Dictations are Unassigned, so they never reach a report.
	today := app.Reports.TodayDate()
	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	todayStart, _ := time.ParseInLocation("2006-01-02", today, shanghai)
	if err := app.Scheduler.Tick(ctx, todayStart.AddDate(0, 0, 1).Add(150*time.Minute)); err != nil {
		t.Fatalf("scheduler Tick failed: %v", err)
	}
	if !mockHS.HasDoc("project_"+sharedProjID, "daily_report:"+today) {
		t.Fatalf("expected finalized project daily report doc in project_%s", sharedProjID)
	}
	if banks := mockHS.BanksOutside("user_", "project_"); len(banks) != 0 {
		t.Fatalf("reports must not write outside project banks, got %v", banks)
	}
	code, rptHTTP := doJSON("GET", "/api/v1/reports/daily?date="+today, bobToken, nil)
	if code != 200 {
		t.Fatalf("GET /api/v1/reports/daily failed: %d %v", code, rptHTTP)
	}
	rptProjects := rptHTTP["report"].(map[string]any)["projects"].([]any)
	if len(rptProjects) != 1 {
		t.Fatalf("Bob should see exactly the shared project's report, got %v", rptProjects)
	}
	rptMD := rptProjects[0].(map[string]any)["days"].([]any)[0].(map[string]any)["content_md"].(string)
	if !strings.Contains(rptMD, "Upgrade pgvector index") || strings.Contains(rptMD, "16MB") || strings.Contains(rptMD, "Private M&A") {
		t.Fatalf("unexpected Bob daily report content:\n%s", rptMD)
	}
	_, rptMCP := callMCP(bobMCPToken, "get_project_daily_report", map[string]any{"date": today})
	if rptMCP["result"].(map[string]any)["isError"] != false {
		t.Fatalf("MCP get_project_daily_report failed: %v", rptMCP)
	}

	// 7. The per-take team switch is gone; Delete is idempotent (OSS cleanup + tombstone).
	_, patchResp := doJSON("PATCH", "/api/v1/assets/voice/take-work-1", aliceToken, map[string]any{"team_eligible": false})
	if _, ok := patchResp["asset"]; ok {
		t.Fatalf("PATCH {team_eligible} must be gone, got %v", patchResp)
	}

	// Delete take-work-1 -> deletes OSS audio, writes tombstone, retracts the personal doc, idempotent on second call
	code, del1 := doJSON("DELETE", "/api/v1/assets/voice/take-work-1", aliceToken, nil)
	if code != 200 || del1["ok"] != true {
		t.Fatalf("first DELETE failed: %d %v", code, del1)
	}
	if ossMock.HasKey(wavKey) {
		t.Fatalf("expected OSS key %s to be deleted", wavKey)
	}
	time.Sleep(100 * time.Millisecond)
	if mockHS.HasDoc(memory.UserBankID(uuid.MustParse(aliceID)), workPersonalDoc) && strings.Contains(mockHS.DocContent(memory.UserBankID(uuid.MustParse(aliceID)), workPersonalDoc), "16MB") {
		t.Fatalf("expected deleted take-work-1 retracted from Alice's personal bank")
	}
	code, del2 := doJSON("DELETE", "/api/v1/assets/voice/take-work-1", aliceToken, nil)
	if code != 200 || del2["ok"] != true {
		t.Fatalf("duplicate DELETE must be idempotent 200, got %d %v", code, del2)
	}
	code, delMissing := doJSON("DELETE", "/api/v1/assets/voice/non-existent-take", aliceToken, nil)
	if code != 200 || delMissing["ok"] != true {
		t.Fatalf("missing take DELETE must be idempotent 200, got %d %v", code, delMissing)
	}
	// Multi-device tombstone check
	code, tombResp := doJSON("GET", "/api/v1/assets/voice?source_type=dictation&include_deleted=true", aliceToken, nil)
	if code != 200 {
		t.Fatalf("sync with include_deleted failed: %d", code)
	}
	foundTombstone := false
	for _, raw := range tombResp["assets"].([]any) {
		row := raw.(map[string]any)
		if row["take_id"] == "take-work-1" && row["deleted_at"] != nil && row["raw_text"] == "" {
			foundTombstone = true
		}
	}
	if !foundTombstone {
		t.Fatalf("expected tombstoned take-work-1 with wiped text in include_deleted sync")
	}

	// 8. Two-tier Auto-Vocabulary & Tombstone isolation (Admin CRUD + Sync)
	code, teamVocabCreated := doJSON("POST", "/api/v1/admin/vocab/team", aliceToken, map[string]any{
		"term":        "Hindsight",
		"sounds_like": []string{"handinsight", "handsight"},
	})
	if code != 201 {
		t.Fatalf("admin create team vocab failed: %d %v", code, teamVocabCreated)
	}
	// Alice deletes Hindsight (removed tombstone) and adds a manual term
	code, aliceSync := doJSON("POST", "/api/v1/vocab/sync", aliceToken, map[string]any{
		"terms": []map[string]any{
			{"term": "Hindsight", "source": "team", "state": "removed"},
			{"term": "BlurtCore", "source": "manual", "state": "active", "sounds_like": []string{"blurt core"}},
		},
	})
	if code != 200 {
		t.Fatalf("alice vocab sync failed: %d %v", code, aliceSync)
	}
	for _, raw := range aliceSync["terms"].([]any) {
		if raw.(map[string]any)["term"] == "Hindsight" {
			t.Fatalf("tombstoned team term Hindsight must NOT appear in Alice's merged vocab")
		}
	}
	// Run mining cycle -> Hindsight must still stay hidden for Alice, while Bob still gets it!
	_ = app.Vocab.RunMiningCycle(ctx)
	code, bobSync := doJSON("POST", "/api/v1/vocab/sync", bobToken, map[string]any{"terms": []any{}})
	if code != 200 {
		t.Fatalf("bob vocab sync failed: %d %v", code, bobSync)
	}
	bobSawHindsight := false
	for _, raw := range bobSync["terms"].([]any) {
		if raw.(map[string]any)["term"] == "Hindsight" {
			bobSawHindsight = true
		}
	}
	if !bobSawHindsight {
		t.Fatalf("Bob should still receive team vocab Hindsight after Alice muted it")
	}

	// 9. Admin voice assets independent pagination & filters
	code, adminAssets := doJSON("GET", "/api/v1/admin/assets/voice?page=1&page_size=1&project_memory_status=unassigned", aliceToken, nil)
	if code != 200 || adminAssets["total"].(float64) < 1 || len(adminAssets["assets"].([]any)) != 1 {
		t.Fatalf("expected paged admin voice assets, got %d %v", code, adminAssets)
	}
}

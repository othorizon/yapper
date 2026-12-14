package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRecallMemoryBeforeFirstPersonalMemory(t *testing.T) {
	userID := uuid.New()
	bankID := UserBankID(userID)
	for _, mode := range []string{"facts", "reflect"} {
		t.Run(mode, func(t *testing.T) {
			endpoint := "/memories/recall"
			if mode == "reflect" {
				endpoint = "/reflect"
			}
			for _, tc := range []struct {
				name    string
				scope   string
				status  int
				detail  string
				wantErr bool
			}{
				{name: "mine", scope: "mine", status: 404, detail: fmt.Sprintf("Bank '%s' not found", bankID)},
				{name: "default scope", status: 404, detail: fmt.Sprintf("Bank '%s' not found", bankID)},
				{name: "no team scope", scope: "team", wantErr: true},
				{name: "unknown endpoint", status: 404, detail: "Not Found", wantErr: true},
				{name: "wrong bank", status: 404, detail: "Bank 'other' not found", wantErr: true},
				{name: "server failure", status: 500, detail: fmt.Sprintf("Bank '%s' not found", bankID), wantErr: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch r.URL.Path {
						case "/v1/default/banks/" + bankID + endpoint:
							w.WriteHeader(tc.status)
							_ = json.NewEncoder(w).Encode(map[string]string{"detail": tc.detail})
						default:
							t.Errorf("unexpected request to %s", r.URL.Path)
							http.NotFound(w, r)
						}
					}))
					defer srv.Close()
					s := &Service{client: NewHTTPClient(srv.URL)}
					res, err := s.RecallMemory(context.Background(), userID, RecallParams{Query: "work", Scope: tc.scope, Mode: mode})
					if tc.wantErr {
						if err == nil {
							t.Fatal("expected recall to fail")
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if res.Facts == nil || len(res.Facts) != 0 || res.Answer != "" {
						t.Fatalf("expected empty personal recall: %+v", res)
					}
				})
			}
		})
	}
}

func TestHTTPClientContractAndStrictTags(t *testing.T) {
	var (
		mu          sync.Mutex
		upserted    = map[string]DocumentItem{}
		deletedDocs = []string{}
		lastMatch   string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/default/banks/project_p1/memories":
			var body struct {
				Items []DocumentItem `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, it := range body.Items {
				upserted[it.DocumentID] = it
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/default/banks/project_p1/memories/recall":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastMatch, _ = body["tags_match"].(string)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"id":"f1","text":"Adjusted OSS multipart threshold to 16MB","document_id":"ep_proj_1","tags":["project:p1","author:u1"],"score":0.95}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/default/banks/project_p1/documents/ep_proj_1":
			deletedDocs = append(deletedDocs, "ep_proj_1")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/default/banks/project_p1/documents/missing":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewHTTPClient(srv.URL)
	if !c.Enabled() {
		t.Fatal("expected client enabled")
	}
	if err := c.UpsertDocument(context.Background(), ProjectBankID("p1"), DocumentItem{
		DocumentID: "ep_proj_1",
		Content:    "Adjusted OSS multipart threshold to 16MB",
		Tags:       []string{"project:p1", "author:u1"},
	}); err != nil {
		t.Fatalf("UpsertDocument failed: %v", err)
	}
	res, err := c.Recall(context.Background(), ProjectBankID("p1"), RecallRequest{
		Query:     "OSS multipart",
		Tags:      []string{"project:p1"},
		TagsMatch: "any_strict",
	})
	if err != nil {
		t.Fatalf("Recall failed: %v", err)
	}
	if lastMatch != "any_strict" {
		t.Fatalf("expected tags_match=any_strict, got %q", lastMatch)
	}
	if len(res.Results) != 1 || res.Results[0].DocumentID != "ep_proj_1" {
		t.Fatalf("unexpected recall results: %+v", res.Results)
	}
	if err := c.DeleteDocument(context.Background(), ProjectBankID("p1"), "ep_proj_1"); err != nil {
		t.Fatalf("DeleteDocument failed: %v", err)
	}
	if err := c.DeleteDocument(context.Background(), ProjectBankID("p1"), "missing"); err != nil {
		t.Fatalf("expected 404 DeleteDocument to be idempotent, got %v", err)
	}
}

func TestDisabledClientDegradesCleanly(t *testing.T) {
	c := NewHTTPClient("")
	if c.Enabled() {
		t.Fatal("expected empty URL client to be disabled")
	}
	if err := c.UpsertDocument(context.Background(), ProjectBankID("p1"), DocumentItem{DocumentID: "d1", Content: "hi"}); err != nil {
		t.Fatalf("disabled UpsertDocument should be no-op: %v", err)
	}
	if err := c.DeleteDocument(context.Background(), ProjectBankID("p1"), "d1"); err != nil {
		t.Fatalf("disabled DeleteDocument should be no-op: %v", err)
	}
	if err := c.CreateMentalModel(context.Background(), ProjectBankID("p1"), CreateMentalModelRequest{ID: "overview"}); err != nil {
		t.Fatalf("disabled CreateMentalModel should be no-op: %v", err)
	}
	if err := c.UpdateMentalModel(context.Background(), ProjectBankID("p1"), "overview", UpdateMentalModelRequest{SourceQuery: "q"}); err != nil {
		t.Fatalf("disabled UpdateMentalModel should be no-op: %v", err)
	}
	if mm, err := c.GetMentalModel(context.Background(), ProjectBankID("p1"), "overview"); err != nil || mm != nil {
		t.Fatalf("disabled GetMentalModel should return nil, nil; got %+v, %v", mm, err)
	}
	if mm, err := c.RefreshMentalModel(context.Background(), ProjectBankID("p1"), "overview", "full"); err != nil || mm != nil {
		t.Fatalf("disabled RefreshMentalModel should return nil, nil; got %+v, %v", mm, err)
	}
	if err := c.ClearMentalModel(context.Background(), ProjectBankID("p1"), "overview"); err != nil {
		t.Fatalf("disabled ClearMentalModel should be no-op: %v", err)
	}
	if err := c.DeleteBank(context.Background(), ProjectBankID("p1")); err != nil {
		t.Fatalf("disabled DeleteBank should be no-op: %v", err)
	}
	if ids, total, err := c.ListDocumentIDs(context.Background(), ProjectBankID("p1"), 10, 0); err != nil || len(ids) != 0 || total != 0 {
		t.Fatalf("disabled ListDocumentIDs should be empty, got %v %d %v", ids, total, err)
	}
}

// TestHTTPClientBankDeletionContract: DELETE /banks/{bank} succeeds on 2xx and on
// a missing bank, reports ErrBankDeleteUnsupported for 405/501/route 404, and
// ErrUnavailable otherwise; GET /banks/{bank}/documents pages document ids.
func TestHTTPClientBankDeletionContract(t *testing.T) {
	status := map[string]int{"ok": 200, "gone": 404, "noroute": 404, "nomethod": 405, "down": 503}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1/default/banks/")
		parts := strings.Split(path, "/")
		bank := strings.TrimPrefix(parts[0], "project_")
		if r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "documents" {
			if bank == "gone" {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, `{"detail":"Bank '%s' not found"}`, parts[0])
				return
			}
			if r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("offset") != "1" {
				t.Errorf("unexpected paging %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"items":[{"id":"ep_proj_1"},{"id":"item_2"}],"total":3,"limit":2,"offset":1}`))
			return
		}
		if r.Method != http.MethodDelete || len(parts) != 1 {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			return
		}
		w.WriteHeader(status[bank])
		switch bank {
		case "gone":
			fmt.Fprintf(w, `{"detail":"Bank '%s' not found"}`, parts[0])
		case "noroute":
			_, _ = w.Write([]byte(`{"detail":"Not Found"}`))
		}
	}))
	defer srv.Close()
	c := NewHTTPClient(srv.URL)
	ctx := context.Background()

	for bank, want := range map[string]error{"ok": nil, "gone": nil, "noroute": ErrBankDeleteUnsupported, "nomethod": ErrBankDeleteUnsupported, "down": ErrUnavailable} {
		err := c.DeleteBank(ctx, ProjectBankID(bank))
		if (want == nil && err != nil) || (want != nil && !errors.Is(err, want)) {
			t.Fatalf("DeleteBank(%s): want %v, got %v", bank, want, err)
		}
	}
	ids, total, err := c.ListDocumentIDs(ctx, ProjectBankID("p1"), 2, 1)
	if err != nil || total != 3 || len(ids) != 2 || ids[0] != "ep_proj_1" || ids[1] != "item_2" {
		t.Fatalf("ListDocumentIDs: got %v %d %v", ids, total, err)
	}
	if ids, total, err := c.ListDocumentIDs(ctx, ProjectBankID("gone"), 2, 1); err != nil || len(ids) != 0 || total != 0 {
		t.Fatalf("ListDocumentIDs on a missing bank should be empty, got %v %d %v", ids, total, err)
	}
}

func TestHTTPClientMentalModelsContract(t *testing.T) {
	var (
		mu       sync.Mutex
		created  *CreateMentalModelRequest
		modes    []string
		cleared  int
		content  string
		conflict bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/default/banks/project_p1/mental-models":
			if conflict {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"detail":"already exists"}`))
				return
			}
			var req CreateMentalModelRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			created = &req
			conflict = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"operation_id":"op-1"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/default/banks/project_p1/mental-models/overview":
			if created == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var req UpdateMentalModelRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Name != "" {
				created.Name = req.Name
			}
			if req.SourceQuery != "" {
				created.SourceQuery = req.SourceQuery
			}
			if len(req.Tags) > 0 {
				created.Tags = req.Tags
			}
			if req.MaxTokens > 0 {
				created.MaxTokens = req.MaxTokens
			}
			if req.Trigger != nil {
				created.Trigger = *req.Trigger
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"overview"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/default/banks/project_p1/mental-models/overview":
			if created == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			tr := created.Trigger
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(MentalModel{
				ID:          "overview",
				BankID:      "project_p1",
				Name:        created.Name,
				SourceQuery: created.SourceQuery,
				Tags:        created.Tags,
				MaxTokens:   created.MaxTokens,
				Trigger:     &tr,
				Content:     content,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/default/banks/project_p1/mental-models/overview/refresh":
			if created == nil {
				w.WriteHeader(http.StatusNotFound)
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
			modes = append(modes, wireMode)
			effective := wireMode
			if effective == "" {
				effective = created.Trigger.Mode
			}
			content = "refreshed:" + effective
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(MentalModel{ID: "overview", Content: content})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/default/banks/project_p1/mental-models/overview/clear":
			cleared++
			content = ""
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":""}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewHTTPClient(srv.URL)
	ctx := context.Background()
	bank := ProjectBankID("p1")

	if _, err := c.GetMentalModel(ctx, bank, "overview"); !errors.Is(err, ErrMentalModelNotFound) {
		t.Fatalf("expected ErrMentalModelNotFound before create, got %v", err)
	}
	if _, err := c.RefreshMentalModel(ctx, bank, "overview", "full"); !errors.Is(err, ErrMentalModelNotFound) {
		t.Fatalf("expected ErrMentalModelNotFound on refresh before create, got %v", err)
	}
	if err := c.UpdateMentalModel(ctx, bank, "overview", UpdateMentalModelRequest{SourceQuery: "v2"}); !errors.Is(err, ErrMentalModelNotFound) {
		t.Fatalf("expected ErrMentalModelNotFound on update before create, got %v", err)
	}
	req := CreateMentalModelRequest{
		ID:          "overview",
		Name:        "项目全景",
		SourceQuery: "status?",
		Tags:        []string{"project:p1"},
		MaxTokens:   2048,
		Trigger:     MentalModelTrigger{Mode: "delta", RefreshAfterConsolidation: false, ExcludeMentalModels: true},
	}
	if err := c.CreateMentalModel(ctx, bank, req); err != nil {
		t.Fatalf("CreateMentalModel failed: %v", err)
	}
	if err := c.CreateMentalModel(ctx, bank, req); err != nil {
		t.Fatalf("second CreateMentalModel (409) should be idempotent, got %v", err)
	}
	if created == nil || created.Trigger.Mode != "delta" || created.Trigger.RefreshAfterConsolidation || !created.Trigger.ExcludeMentalModels {
		t.Fatalf("unexpected create payload: %+v", created)
	}
	if err := c.UpdateMentalModel(ctx, bank, "overview", UpdateMentalModelRequest{
		SourceQuery: "status v2?",
		MaxTokens:   2048,
		Trigger:     &MentalModelTrigger{Mode: "delta", RefreshAfterConsolidation: false, ExcludeMentalModels: true},
	}); err != nil {
		t.Fatalf("UpdateMentalModel failed: %v", err)
	}
	if created.SourceQuery != "status v2?" {
		t.Fatalf("expected updated source_query, got %q", created.SourceQuery)
	}
	if _, err := c.RefreshMentalModel(ctx, bank, "overview", "full"); err != nil {
		t.Fatalf("RefreshMentalModel(full) failed: %v", err)
	}
	if _, err := c.RefreshMentalModel(ctx, bank, "overview", "delta"); err != nil {
		t.Fatalf("RefreshMentalModel(delta) failed: %v", err)
	}
	mm, err := c.GetMentalModel(ctx, bank, "overview")
	if err != nil || mm == nil || mm.Content != "refreshed:delta" {
		t.Fatalf("unexpected GetMentalModel: %+v, %v", mm, err)
	}
	if err := c.ClearMentalModel(ctx, bank, "overview"); err != nil {
		t.Fatalf("ClearMentalModel failed: %v", err)
	}
	if err := c.ClearMentalModel(ctx, ProjectBankID("missing"), "overview"); err != nil {
		t.Fatalf("ClearMentalModel 404 should be idempotent, got %v", err)
	}
	if len(modes) != 2 || modes[0] != "full" || modes[1] != "" || cleared != 1 {
		t.Fatalf("unexpected wire modes=%v cleared=%d (delta must omit mode on wire)", modes, cleared)
	}
}

func TestEpisodeGroupingByIdleAndSpan(t *testing.T) {
	s := &Service{
		windowIdle:    10 * time.Minute,
		windowMaxSpan: 15 * time.Minute,
	}
	uid := uuid.New()
	now := time.Now().UTC()
	rows := []pendingAssetRow{
		{TakeID: "t1", UserID: uid, Timestamp: now.Add(-30 * time.Minute), PolishedText: "first thought"},
		{TakeID: "t2", UserID: uid, Timestamp: now.Add(-27 * time.Minute), PolishedText: "second thought"},
		{TakeID: "t3", UserID: uid, Timestamp: now.Add(-2 * time.Minute), PolishedText: "still active recent thought"},
	}
	eps := s.groupEpisodes(rows, now, false)
	if len(eps) != 1 || len(eps[0]) != 2 {
		t.Fatalf("expected 1 sealed episode of 2 items (recent item stays buffered), got %d episodes: %+v", len(eps), eps)
	}
	all := s.groupEpisodes(rows, now, true)
	if len(all) != 2 || len(all[1]) != 1 {
		t.Fatalf("expected 2 episodes on forceFlush, got %d", len(all))
	}
}

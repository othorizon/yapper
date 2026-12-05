package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

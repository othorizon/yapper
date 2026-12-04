package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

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
		case r.Method == http.MethodPost && r.URL.Path == "/v1/default/banks/team_workspace/memories":
			var body struct {
				Items []DocumentItem `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, it := range body.Items {
				upserted[it.DocumentID] = it
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/default/banks/team_workspace/memories/recall":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastMatch, _ = body["tags_match"].(string)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"id":"f1","text":"Adjusted OSS multipart threshold to 16MB","document_id":"ep_team_1","tags":["visibility:team","author:u1"],"score":0.95}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/default/banks/team_workspace/documents/ep_team_1":
			deletedDocs = append(deletedDocs, "ep_team_1")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/default/banks/team_workspace/documents/missing":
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
	if err := c.UpsertDocument(context.Background(), TeamBankID, DocumentItem{
		DocumentID: "ep_team_1",
		Content:    "Adjusted OSS multipart threshold to 16MB",
		Tags:       []string{"visibility:team", "author:u1"},
	}); err != nil {
		t.Fatalf("UpsertDocument failed: %v", err)
	}
	res, err := c.Recall(context.Background(), TeamBankID, RecallRequest{
		Query:     "OSS multipart",
		Tags:      []string{"visibility:team"},
		TagsMatch: "any_strict",
	})
	if err != nil {
		t.Fatalf("Recall failed: %v", err)
	}
	if lastMatch != "any_strict" {
		t.Fatalf("expected tags_match=any_strict, got %q", lastMatch)
	}
	if len(res.Results) != 1 || res.Results[0].DocumentID != "ep_team_1" {
		t.Fatalf("unexpected recall results: %+v", res.Results)
	}
	if err := c.DeleteDocument(context.Background(), TeamBankID, "ep_team_1"); err != nil {
		t.Fatalf("DeleteDocument failed: %v", err)
	}
	if err := c.DeleteDocument(context.Background(), TeamBankID, "missing"); err != nil {
		t.Fatalf("expected 404 DeleteDocument to be idempotent, got %v", err)
	}
}

func TestDisabledClientDegradesCleanly(t *testing.T) {
	c := NewHTTPClient("")
	if c.Enabled() {
		t.Fatal("expected empty URL client to be disabled")
	}
	if err := c.UpsertDocument(context.Background(), TeamBankID, DocumentItem{DocumentID: "d1", Content: "hi"}); err != nil {
		t.Fatalf("disabled UpsertDocument should be no-op: %v", err)
	}
	if err := c.DeleteDocument(context.Background(), TeamBankID, "d1"); err != nil {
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

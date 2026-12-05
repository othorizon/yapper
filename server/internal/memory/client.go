package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DocumentItem represents one document retained into a Hindsight memory bank.
type DocumentItem struct {
	DocumentID string         `json:"document_id"`
	Content    string         `json:"content"`
	Timestamp  string         `json:"timestamp,omitempty"`
	Tags       []string       `json:"tags,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

// RecallRequest queries a Hindsight bank with optional deterministic tag & temporal filters.
type RecallRequest struct {
	Query         string   `json:"query"`
	Tags          []string `json:"tags,omitempty"`
	TagsMatch     string   `json:"tags_match,omitempty"`
	OccurredStart string   `json:"occurred_start,omitempty"`
	OccurredEnd   string   `json:"occurred_end,omitempty"`
	MaxTokens     int      `json:"max_tokens,omitempty"`
	Limit         int      `json:"limit,omitempty"`
}

// RecallFact is one normalized fact returned by Hindsight recall.
type RecallFact struct {
	ID         string         `json:"id,omitempty"`
	Text       string         `json:"text"`
	Type       string         `json:"type,omitempty"`
	DocumentID string         `json:"document_id,omitempty"`
	OccurredAt string         `json:"occurred_at,omitempty"`
	Tags       []string       `json:"tags,omitempty"`
	Score      float64        `json:"score,omitempty"`
	Bank       string         `json:"bank,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

// RecallResponse holds recalled facts from Hindsight.
type RecallResponse struct {
	Results []RecallFact `json:"results"`
}

// ReflectRequest asks Hindsight to synthesize an evidence-backed answer across memories.
type ReflectRequest struct {
	Query         string   `json:"query"`
	Tags          []string `json:"tags,omitempty"`
	TagsMatch     string   `json:"tags_match,omitempty"`
	OccurredStart string   `json:"occurred_start,omitempty"`
	OccurredEnd   string   `json:"occurred_end,omitempty"`
}

// ReflectResponse holds the synthesized answer and cited facts.
type ReflectResponse struct {
	Answer  string       `json:"answer"`
	BasedOn []RecallFact `json:"based_on,omitempty"`
}

// Client abstracts the Hindsight Sidecar HTTP API so unit & integration tests can mock it deterministically.
type Client interface {
	Enabled() bool
	UpsertDocument(ctx context.Context, bankID string, doc DocumentItem) error
	DeleteDocument(ctx context.Context, bankID, documentID string) error
	Recall(ctx context.Context, bankID string, req RecallRequest) (*RecallResponse, error)
	Reflect(ctx context.Context, bankID string, req ReflectRequest) (*ReflectResponse, error)
}

// HTTPClient talks to a Hindsight Sidecar container over internal HTTP.
type HTTPClient struct {
	baseURL    string
	httpClient *http.Client
}

// NewHTTPClient creates a Hindsight HTTP client. An empty baseURL yields a disabled client.
func NewHTTPClient(baseURL string) *HTTPClient {
	return &HTTPClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

// Enabled reports whether a Hindsight Sidecar endpoint is configured.
func (c *HTTPClient) Enabled() bool {
	return c != nil && c.baseURL != ""
}

// UpsertDocument retains (or idempotently replaces by document_id) a document in bankID.
func (c *HTTPClient) UpsertDocument(ctx context.Context, bankID string, doc DocumentItem) error {
	if !c.Enabled() {
		return nil
	}
	wireItem := map[string]any{
		"document_id": doc.DocumentID,
		"content":     doc.Content,
	}
	if doc.Timestamp != "" {
		wireItem["timestamp"] = doc.Timestamp
	}
	if len(doc.Tags) > 0 {
		wireItem["tags"] = doc.Tags
	}
	if len(doc.Metadata) > 0 {
		strMeta := make(map[string]string, len(doc.Metadata))
		for k, v := range doc.Metadata {
			if v == nil {
				continue
			}
			strMeta[k] = fmt.Sprint(v)
		}
		if len(strMeta) > 0 {
			wireItem["metadata"] = strMeta
		}
	}
	payload := map[string]any{
		"items": []map[string]any{wireItem},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/memories", c.baseURL, url.PathEscape(bankID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		return fmt.Errorf("hindsight upsert HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// DeleteDocument removes a document and its derived facts from bankID (404 treated as success).
func (c *HTTPClient) DeleteDocument(ctx context.Context, bankID, documentID string) error {
	if !c.Enabled() || strings.TrimSpace(documentID) == "" {
		return nil
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/documents/%s", c.baseURL, url.PathEscape(bankID), url.PathEscape(documentID))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	return fmt.Errorf("hindsight delete HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
}

// A bank has no memories before its first write. Other 404s are still errors.
func isMissingBank(status int, body []byte, bankID string) bool {
	if status != http.StatusNotFound {
		return false
	}
	var response struct {
		Detail string `json:"detail"`
	}
	return json.Unmarshal(body, &response) == nil && response.Detail == fmt.Sprintf("Bank '%s' not found", bankID)
}

// Recall executes hybrid retrieval against bankID.
func (c *HTTPClient) Recall(ctx context.Context, bankID string, in RecallRequest) (*RecallResponse, error) {
	if !c.Enabled() {
		return &RecallResponse{Results: []RecallFact{}}, nil
	}
	body := map[string]any{
		"query": in.Query,
	}
	if len(in.Tags) > 0 {
		body["tags"] = in.Tags
		match := in.TagsMatch
		if match == "" {
			match = "any_strict"
		}
		body["tags_match"] = match
	}
	if in.OccurredStart != "" || in.OccurredEnd != "" {
		start := in.OccurredStart
		end := in.OccurredEnd
		if start == "" {
			start = "2000-01-01T00:00:00Z"
		}
		if end == "" {
			end = time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
		}
		body["temporal_window"] = map[string]string{
			"start": start,
			"end":   end,
		}
	}
	if in.MaxTokens > 0 {
		body["max_tokens"] = in.MaxTokens
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/memories/recall", c.baseURL, url.PathEscape(bankID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if isMissingBank(resp.StatusCode, raw, bankID) {
			return &RecallResponse{Results: []RecallFact{}}, nil
		}
		return nil, fmt.Errorf("hindsight recall HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Results []struct {
			ID         string         `json:"id"`
			Text       string         `json:"text"`
			Content    string         `json:"content"`
			Type       string         `json:"type"`
			DocumentID string         `json:"document_id"`
			OccurredAt string         `json:"occurred_start"`
			CreatedAt  string         `json:"created_at"`
			Tags       []string       `json:"tags"`
			Score      float64        `json:"score"`
			Metadata   map[string]any `json:"metadata"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	out := make([]RecallFact, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		txt := strings.TrimSpace(r.Text)
		if txt == "" {
			txt = strings.TrimSpace(r.Content)
		}
		if txt == "" {
			continue
		}
		occ := r.OccurredAt
		if occ == "" {
			occ = r.CreatedAt
		}
		out = append(out, RecallFact{
			ID:         r.ID,
			Text:       txt,
			Type:       r.Type,
			DocumentID: r.DocumentID,
			OccurredAt: occ,
			Tags:       r.Tags,
			Score:      r.Score,
			Bank:       bankID,
			Metadata:   r.Metadata,
		})
	}
	return &RecallResponse{Results: out}, nil
}

// Reflect runs multi-step synthesis against bankID.
func (c *HTTPClient) Reflect(ctx context.Context, bankID string, in ReflectRequest) (*ReflectResponse, error) {
	if !c.Enabled() {
		return &ReflectResponse{}, nil
	}
	body := map[string]any{
		"query": in.Query,
	}
	if len(in.Tags) > 0 {
		body["tags"] = in.Tags
		match := in.TagsMatch
		if match == "" {
			match = "any_strict"
		}
		body["tags_match"] = match
	}
	if in.OccurredStart != "" {
		body["occurred_start"] = in.OccurredStart
	}
	if in.OccurredEnd != "" {
		body["occurred_end"] = in.OccurredEnd
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/reflect", c.baseURL, url.PathEscape(bankID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if isMissingBank(resp.StatusCode, raw, bankID) {
			return &ReflectResponse{}, nil
		}
		return nil, fmt.Errorf("hindsight reflect HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Text    string          `json:"text"`
		Answer  string          `json:"answer"`
		BasedOn json.RawMessage `json:"based_on"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	var basedOn []RecallFact
	if len(parsed.BasedOn) > 0 && string(parsed.BasedOn) != "null" {
		if err := json.Unmarshal(parsed.BasedOn, &basedOn); err != nil {
			// Hindsight 1.3+ returns based_on as an object: {"memories": [...], ...}
			var obj struct {
				Memories []struct {
					ID         string         `json:"id"`
					Text       string         `json:"text"`
					Type       string         `json:"type"`
					DocumentID string         `json:"document_id"`
					OccurredAt string         `json:"occurred_start"`
					Tags       []string       `json:"tags"`
					Metadata   map[string]any `json:"metadata"`
				} `json:"memories"`
			}
			if err2 := json.Unmarshal(parsed.BasedOn, &obj); err2 == nil {
				for _, m := range obj.Memories {
					if strings.TrimSpace(m.Text) == "" {
						continue
					}
					basedOn = append(basedOn, RecallFact{
						ID:         m.ID,
						Text:       strings.TrimSpace(m.Text),
						Type:       m.Type,
						DocumentID: m.DocumentID,
						OccurredAt: m.OccurredAt,
						Tags:       m.Tags,
						Bank:       bankID,
						Metadata:   m.Metadata,
					})
				}
			}
		}
	}
	ans := strings.TrimSpace(parsed.Text)
	if ans == "" {
		ans = strings.TrimSpace(parsed.Answer)
	}
	return &ReflectResponse{
		Answer:  ans,
		BasedOn: basedOn,
	}, nil
}

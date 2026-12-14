package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrMentalModelNotFound is returned when a mental model (or its bank) does not exist in Hindsight.
var ErrMentalModelNotFound = errors.New("hindsight mental model not found")

// ErrUnavailable wraps transport and server errors talking to the Hindsight Sidecar.
var ErrUnavailable = errors.New("hindsight unavailable")

// ErrBankDeleteUnsupported means the Sidecar has no bank deletion endpoint; the
// caller deletes the bank's documents one by one instead.
var ErrBankDeleteUnsupported = errors.New("hindsight bank deletion unsupported")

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

// MentalModelTrigger configures how Hindsight refreshes a mental model.
type MentalModelTrigger struct {
	Mode                      string `json:"mode,omitempty"` // "delta" | "full"
	RefreshAfterConsolidation bool   `json:"refresh_after_consolidation"`
	ExcludeMentalModels       bool   `json:"exclude_mental_models,omitempty"`
}

// CreateMentalModelRequest creates a mental model in a Hindsight bank.
type CreateMentalModelRequest struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	SourceQuery string             `json:"source_query"`
	Tags        []string           `json:"tags,omitempty"`
	MaxTokens   int                `json:"max_tokens,omitempty"`
	Trigger     MentalModelTrigger `json:"trigger"`
}

// UpdateMentalModelRequest updates a mental model's definition in a Hindsight bank.
type UpdateMentalModelRequest struct {
	Name        string              `json:"name,omitempty"`
	SourceQuery string              `json:"source_query,omitempty"`
	Tags        []string            `json:"tags,omitempty"`
	MaxTokens   int                 `json:"max_tokens,omitempty"`
	Trigger     *MentalModelTrigger `json:"trigger,omitempty"`
}

// MentalModel is the state and synthesized content of a Hindsight mental model.
type MentalModel struct {
	ID              string              `json:"id"`
	BankID          string              `json:"bank_id,omitempty"`
	Name            string              `json:"name,omitempty"`
	SourceQuery     string              `json:"source_query,omitempty"`
	Tags            []string            `json:"tags,omitempty"`
	MaxTokens       int                 `json:"max_tokens,omitempty"`
	Trigger         *MentalModelTrigger `json:"trigger,omitempty"`
	Content         string              `json:"content"`
	LastRefreshedAt string              `json:"last_refreshed_at,omitempty"`
}

// Client abstracts the Hindsight Sidecar HTTP API so unit & integration tests can mock it deterministically.
type Client interface {
	Enabled() bool
	UpsertDocument(ctx context.Context, bankID string, doc DocumentItem) error
	DeleteDocument(ctx context.Context, bankID, documentID string) error
	Recall(ctx context.Context, bankID string, req RecallRequest) (*RecallResponse, error)
	Reflect(ctx context.Context, bankID string, req ReflectRequest) (*ReflectResponse, error)
	CreateMentalModel(ctx context.Context, bankID string, req CreateMentalModelRequest) error
	UpdateMentalModel(ctx context.Context, bankID, modelID string, req UpdateMentalModelRequest) error
	GetMentalModel(ctx context.Context, bankID, modelID string) (*MentalModel, error)
	RefreshMentalModel(ctx context.Context, bankID, modelID, mode string) (*MentalModel, error)
	ClearMentalModel(ctx context.Context, bankID, modelID string) error
	DeleteBank(ctx context.Context, bankID string) error
	ListDocumentIDs(ctx context.Context, bankID string, limit, offset int) (ids []string, total int, err error)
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
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		return fmt.Errorf("%w: hindsight upsert HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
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
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	return fmt.Errorf("%w: hindsight delete HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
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

// CreateMentalModel creates a mental model in bankID. 409 Conflict (already exists) is treated as success.
func (c *HTTPClient) CreateMentalModel(ctx context.Context, bankID string, in CreateMentalModelRequest) error {
	if !c.Enabled() {
		return nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/mental-models", c.baseURL, url.PathEscape(bankID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	return fmt.Errorf("%w: hindsight create mental model HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
}

// UpdateMentalModel patches a mental model's configuration in bankID. Returns ErrMentalModelNotFound on 404.
func (c *HTTPClient) UpdateMentalModel(ctx context.Context, bankID, modelID string, in UpdateMentalModelRequest) error {
	if !c.Enabled() {
		return nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/mental-models/%s", c.baseURL, url.PathEscape(bankID), url.PathEscape(modelID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrMentalModelNotFound
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	return fmt.Errorf("%w: hindsight update mental model HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
}

// GetMentalModel reads a mental model from bankID. Returns ErrMentalModelNotFound on 404.
func (c *HTTPClient) GetMentalModel(ctx context.Context, bankID, modelID string) (*MentalModel, error) {
	if !c.Enabled() {
		return nil, nil
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/mental-models/%s", c.baseURL, url.PathEscape(bankID), url.PathEscape(modelID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrMentalModelNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: hindsight get mental model HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out MentalModel
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	out.Content = strings.TrimSpace(out.Content)
	return &out, nil
}

// RefreshMentalModel refreshes modelID in bankID using mode ("delta" or "full").
// Hindsight 1.3.1's refresh endpoint only accepts {"mode":"full"} or an omitted
// mode (which runs the mental model's configured trigger.mode, e.g. "delta"),
// and rejects {"mode":"delta"} with HTTP 422. Returns ErrMentalModelNotFound on 404.
func (c *HTTPClient) RefreshMentalModel(ctx context.Context, bankID, modelID, mode string) (*MentalModel, error) {
	if !c.Enabled() {
		return nil, nil
	}
	payload := map[string]any{}
	if m := strings.TrimSpace(mode); m != "" && m != "delta" {
		payload["mode"] = m
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/mental-models/%s/refresh", c.baseURL, url.PathEscape(bankID), url.PathEscape(modelID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrMentalModelNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: hindsight refresh mental model HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out MentalModel
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &out)
		out.Content = strings.TrimSpace(out.Content)
	}
	return &out, nil
}

// ClearMentalModel clears modelID's content in bankID (404 treated as already cleared).
func (c *HTTPClient) ClearMentalModel(ctx context.Context, bankID, modelID string) error {
	if !c.Enabled() {
		return nil
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/mental-models/%s/clear", c.baseURL, url.PathEscape(bankID), url.PathEscape(modelID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	return fmt.Errorf("%w: hindsight clear mental model HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
}

// DeleteBank deletes bankID with its documents, facts and mental models. A bank
// that doesn't exist counts as deleted; a Sidecar without the endpoint (405, 501,
// or a 404 that isn't about the bank) gives ErrBankDeleteUnsupported.
func (c *HTTPClient) DeleteBank(ctx context.Context, bankID string) error {
	if !c.Enabled() || strings.TrimSpace(bankID) == "" {
		return nil
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s", c.baseURL, url.PathEscape(bankID))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case isMissingBank(resp.StatusCode, body, bankID):
		return nil
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusMethodNotAllowed, resp.StatusCode == http.StatusNotImplemented:
		return fmt.Errorf("%w: HTTP %d: %s", ErrBankDeleteUnsupported, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return fmt.Errorf("%w: hindsight delete bank HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
}

// ListDocumentIDs returns one page of bankID's document ids and the bank's total
// document count. A bank that doesn't exist has none.
func (c *HTTPClient) ListDocumentIDs(ctx context.Context, bankID string, limit, offset int) ([]string, int, error) {
	if !c.Enabled() {
		return nil, 0, nil
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", strconv.Itoa(offset))
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/documents?%s", c.baseURL, url.PathEscape(bankID), q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if isMissingBank(resp.StatusCode, body, bankID) {
		return nil, 0, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, fmt.Errorf("%w: hindsight list documents HTTP %d: %s", ErrUnavailable, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, 0, fmt.Errorf("%w: decode documents: %v", ErrUnavailable, err)
	}
	ids := make([]string, 0, len(out.Items))
	for _, it := range out.Items {
		if it.ID != "" {
			ids = append(ids, it.ID)
		}
	}
	return ids, out.Total, nil
}

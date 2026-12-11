package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/reports"
	"github.com/blurt/team-server/internal/storage"
)

const ProtocolVersion = "2025-03-26"

// Server implements Streamable HTTP MCP (/mcp) with personal Bearer token auth and 2-level ACL.
type Server struct {
	collab  *collab.Service
	storage *storage.Service
	memory  *memory.Service
	reports *reports.Service
}

// NewServer constructs the Streamable HTTP MCP handler.
func NewServer(collabSvc *collab.Service, storeSvc *storage.Service) *Server {
	return &Server{collab: collabSvc, storage: storeSvc}
}

// SetMemoryAndReports attaches the Hindsight memory and daily reports services for memory MCP tools.
func (s *Server) SetMemoryAndReports(memSvc *memory.Service, reportSvc *reports.Service) {
	s.memory = memSvc
	s.reports = reportSvc
}

// RegisterRoutes mounts the Streamable HTTP MCP endpoint (caller wraps with auth.RequireMCPToken).
func (s *Server) RegisterRoutes(r chi.Router) {
	r.Post("/mcp", s.handlePost)
	r.Get("/mcp", s.handleGet)
	r.Delete("/mcp", s.handleDelete)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	// Stateless Streamable HTTP server: GET SSE channel not required unless client upgrades.
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePost(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing MCP authentication")
		return
	}

	var req rpcRequest
	if err := httpx.DecodeJSON(r, &req, 2<<20); err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
		})
		return
	}

	// JSON-RPC notifications have no id and expect 202 Accepted.
	if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	res, rpcErr := s.dispatch(r.Context(), u, req)
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res, Error: rpcErr}

	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") && !strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		b, _ := json.Marshal(resp)
		_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (s *Server) dispatch(ctx context.Context, u *auth.Principal, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": ProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "yapper-team-cloud",
				"version": "1.0.0",
			},
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": toolDefinitions()}, nil

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid tools/call params"}
		}
		result, isErr := s.callTool(ctx, u, params.Name, params.Arguments)
		b, _ := json.MarshalIndent(result, "", "  ")
		return map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": string(b)},
			},
			"isError": isErr,
		}, nil

	default:
		return nil, &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}
}

func (s *Server) callTool(ctx context.Context, u *auth.Principal, name string, rawArgs json.RawMessage) (any, bool) {
	switch name {
	case "list_projects":
		list, err := s.collab.ListProjects(ctx, u.UserID)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return map[string]any{"projects": list}, false

	case "search_items":
		var args struct {
			Scope     string   `json:"scope"`
			ProjectID string   `json:"project_id"`
			Query     string   `json:"query"`
			States    []string `json:"state"`
			Kinds     []string `json:"kind"`
			Limit     int      `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		items, err := s.collab.ListItems(ctx, u.UserID, collab.ListItemsQuery{
			Scope:     args.Scope,
			ProjectID: args.ProjectID,
			Query:     args.Query,
			States:    args.States,
			Kinds:     args.Kinds,
			Limit:     args.Limit,
		})
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return map[string]any{"items": items}, false

	case "get_item":
		var args struct {
			UID          string `json:"uid"`
			ID           string `json:"id"`
			IncludeLinks bool   `json:"include_links"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		itemID := args.UID
		if itemID == "" {
			itemID = args.ID
		}
		it, err := s.collab.GetItem(ctx, u.UserID, itemID)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		links := make([]map[string]any, 0)
		if s.storage != nil {
			for _, att := range it.Attachments {
				if dlURL, rec, err := s.storage.PresignDownload(ctx, u.UserID, att.FileID); err == nil {
					entry := map[string]any{
						"file_id":      att.FileID,
						"kind":         att.Kind,
						"filename":     rec.Filename,
						"content_type": rec.ContentType,
						"download_url": dlURL,
					}
					if att.Caption != "" {
						entry["caption"] = att.Caption
					}
					if att.TimeSec > 0 {
						entry["t"] = att.TimeSec
					}
					links = append(links, entry)
				}
			}
		}
		return map[string]any{"item": it, "attachment_links": links}, false

	case "create_item":
		var args collab.CreateItemInput
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]any{"error": "invalid arguments: " + err.Error()}, true
		}
		it, err := s.collab.CreateItem(ctx, u.UserID, args)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return map[string]any{"item": it}, false

	case "update_item":
		var args struct {
			UID             string         `json:"uid"`
			ID              string         `json:"id"`
			ExpectedVersion *int           `json:"expected_version"`
			ProjectShared   *bool          `json:"project_shared"`
			Title           *string        `json:"title"`
			Kind            *string        `json:"kind"`
			State           *string        `json:"state"`
			BodyMD          *string        `json:"body_md"`
			Severity        *string        `json:"severity"`
			WorkMeta        map[string]any `json:"work_meta"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]any{"error": "invalid arguments: " + err.Error()}, true
		}
		itemID := args.UID
		if itemID == "" {
			itemID = args.ID
		}
		it, err := s.collab.UpdateItem(ctx, u.UserID, itemID, collab.UpdateItemInput{
			ExpectedVersion: args.ExpectedVersion,
			ProjectShared:   args.ProjectShared,
			Title:           args.Title,
			Kind:            args.Kind,
			State:           args.State,
			BodyMD:          args.BodyMD,
			Severity:        args.Severity,
			WorkMeta:        args.WorkMeta,
		})
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return map[string]any{"item": it}, false

	case "mark_fixed":
		var args struct {
			UID    string `json:"uid"`
			ID     string `json:"id"`
			Claim  string `json:"claim"`
			Commit string `json:"commit"`
			PR     string `json:"pr"`
			Note   string `json:"note"`
			Agent  string `json:"agent"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]any{"error": "invalid arguments: " + err.Error()}, true
		}
		itemID := args.UID
		if itemID == "" {
			itemID = args.ID
		}
		claim := args.Claim
		if claim == "" {
			claim = "fixed"
		}
		// Per Blurt contract, agents report completion as `to_verify`; only humans mark `done`.
		state := "to_verify"
		wm := map[string]any{
			"claim":  claim,
			"commit": args.Commit,
			"pr":     args.PR,
			"note":   args.Note,
			"agent":  args.Agent,
		}
		it, err := s.collab.UpdateItem(ctx, u.UserID, itemID, collab.UpdateItemInput{
			State:    &state,
			WorkMeta: wm,
		})
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return map[string]any{"item": it}, false

	case "bundle_items":
		var args struct {
			UIDs      []string `json:"uids"`
			ProjectID string   `json:"project_id"`
			States    []string `json:"state"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		var items []collab.Item
		if len(args.UIDs) > 0 {
			for _, id := range args.UIDs {
				if it, err := s.collab.GetItem(ctx, u.UserID, id); err == nil {
					items = append(items, *it)
				}
			}
		} else {
			list, err := s.collab.ListItems(ctx, u.UserID, collab.ListItemsQuery{
				ProjectID: args.ProjectID,
				States:    args.States,
				Limit:     50,
			})
			if err != nil {
				return map[string]any{"error": err.Error()}, true
			}
			items = list
		}
		var md strings.Builder
		for _, it := range items {
			fmt.Fprintf(&md, "## [%s] %s (%s / %s)\n\n", it.ItemCode, it.Title, it.Kind, it.State)
			if it.Quote != "" {
				fmt.Fprintf(&md, "> %s\n\n", it.Quote)
			}
			if it.BodyMD != "" {
				fmt.Fprintf(&md, "%s\n\n", it.BodyMD)
			}
			if s.storage != nil {
				for _, att := range it.Attachments {
					if dlURL, rec, err := s.storage.PresignDownload(ctx, u.UserID, att.FileID); err == nil {
						label := "Attachment"
						if att.Kind == "clip" {
							label = "Video clip"
						} else if att.Kind == "frame" {
							label = "Frame"
						}
						fmt.Fprintf(&md, "- %s (%s): %s\n", label, rec.Filename, dlURL)
					}
				}
			}
			md.WriteString("---\n\n")
		}
		return map[string]any{"count": len(items), "markdown": md.String()}, false

	case "recall_memory":
		if s.memory == nil {
			return map[string]any{"error": "memory service is not configured"}, true
		}
		var args memory.RecallParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]any{"error": "invalid arguments: " + err.Error()}, true
		}
		res, err := s.memory.RecallMemory(ctx, u.UserID, args)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return res, false

	case "get_project_daily_report":
		if s.reports == nil {
			return map[string]any{"error": "daily report service is not configured"}, true
		}
		var args reports.QueryParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]any{"error": "invalid arguments: " + err.Error()}, true
		}
		res, err := s.reports.QueryReport(ctx, u.UserID, args)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return res, false

	case "get_project_overview":
		if s.reports == nil {
			return map[string]any{"error": "project overview service is not configured"}, true
		}
		var args struct {
			ProjectID string `json:"project_id"`
		}
		if len(rawArgs) > 0 {
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return map[string]any{"error": "invalid arguments: " + err.Error()}, true
			}
		}
		res, err := s.reports.QueryOverview(ctx, u.UserID, args.ProjectID)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return res, false

	case "save_memory_note":
		if s.memory == nil {
			return map[string]any{"error": "memory service is not configured"}, true
		}
		var args memory.SaveNoteParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return map[string]any{"error": "invalid arguments: " + err.Error()}, true
		}
		res, err := s.memory.SaveMemoryNote(ctx, u.UserID, args)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		return res, false

	default:
		return map[string]any{"error": errors.New("unknown tool: " + name).Error()}, true
	}
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "list_projects",
			"description": "List the cloud projects the authenticated user can read, each with its visibility (public | invite_only | private), daily_report_enabled, overview_enabled, and the caller's permission (owner | write | read).",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "search_items",
			"description": "Search personal and shared items with optional scope (mine|shared|all), project_id, query, state, and kind filters.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope":      map[string]any{"type": "string", "enum": []string{"mine", "shared", "all"}},
					"project_id": map[string]any{"type": "string"},
					"query":      map[string]any{"type": "string"},
					"state":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"kind":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"limit":      map[string]any{"type": "integer"},
				},
			},
		},
		{
			"name":        "get_item",
			"description": "Fetch full details and short-lived presigned attachment download URLs for an item.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"uid"},
				"properties": map[string]any{
					"uid": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "create_item",
			"description": "Create a new cloud item in the user's inbox or a writable project.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"title"},
				"properties": map[string]any{
					"project_id":     map[string]any{"type": "string"},
					"project_shared": map[string]any{"type": "boolean", "description": "Optional; share with project members (defaults to false, owner-only)."},
					"title":          map[string]any{"type": "string"},
					"kind":       map[string]any{"type": "string"},
					"body_md":    map[string]any{"type": "string"},
					"quote":      map[string]any{"type": "string"},
					"severity":   map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "update_item",
			"description": "Update an item's title, body, kind, severity, or state (requires owner or write permission).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"uid"},
				"properties": map[string]any{
					"uid":              map[string]any{"type": "string"},
					"expected_version": map[string]any{"type": "integer"},
					"project_shared":   map[string]any{"type": "boolean", "description": "Optional (owner only); share or unshare this item with project members."},
					"title":            map[string]any{"type": "string"},
					"kind":             map[string]any{"type": "string"},
					"state":            map[string]any{"type": "string"},
					"body_md":          map[string]any{"type": "string"},
					"severity":         map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "mark_fixed",
			"description": "Report an item as ready for human verification (transitions state to to_verify with commit/PR/note).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"uid"},
				"properties": map[string]any{
					"uid":    map[string]any{"type": "string"},
					"claim":  map[string]any{"type": "string", "enum": []string{"fixed", "wontfix"}},
					"commit": map[string]any{"type": "string"},
					"pr":     map[string]any{"type": "string"},
					"note":   map[string]any{"type": "string"},
					"agent":  map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "bundle_items",
			"description": "Bundle items into a single Markdown handoff with fresh presigned attachment URLs.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"uids":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"project_id": map[string]any{"type": "string"},
					"state":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
		{
			"name":        "recall_memory",
			"description": "Recall memories (facts or multi-hop reflect synthesis) from dictations, voice notes, items and project notes you can access. scope=mine searches only your personal memory; scope=project searches the project given by project_id (you need read access), or without project_id every project you can read plus items shared directly with you; scope=all (default) both.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query":      map[string]any{"type": "string"},
					"scope":      map[string]any{"type": "string", "enum": []string{"mine", "project", "all"}},
					"project_id": map[string]any{"type": "string"},
					"member":     map[string]any{"type": "string"},
					"start_date": map[string]any{"type": "string"},
					"end_date":   map[string]any{"type": "string"},
					"mode":       map[string]any{"type": "string", "enum": []string{"facts", "reflect"}},
					"limit":      map[string]any{"type": "integer"},
				},
			},
		},
		{
			"name":        "get_project_daily_report",
			"description": "Read project daily reports you can access, for one day or a range of up to 31 days. Without project_id, returns every project you can read whose daily report is on, grouped by project. Optional member filter (me, email, name or user id). Reading never generates a report.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string", "description": "Optional; omit for every project whose daily report is on."},
					"date":       map[string]any{"type": "string", "description": "YYYY-MM-DD in the team timezone; default today."},
					"start_date": map[string]any{"type": "string", "description": "YYYY-MM-DD; with end_date, at most 31 days."},
					"end_date":   map[string]any{"type": "string", "description": "YYYY-MM-DD."},
					"member":     map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "get_project_overview",
			"description": "Read the standing project overview (ongoing work, confirmed decisions, open risks) for a project you can access. Without project_id, returns every project you can read whose overview is on. Reading never triggers a refresh.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string", "description": "Optional; omit for every project whose overview is on."},
				},
			},
		},
		{
			"name":        "save_memory_note",
			"description": "Save a curated finding or decision into personal memory (scope=mine) or the memory of a project you can write to (scope=project).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"content"},
				"properties": map[string]any{
					"content":    map[string]any{"type": "string"},
					"scope":      map[string]any{"type": "string", "enum": []string{"mine", "project"}},
					"project_id": map[string]any{"type": "string"},
					"title":      map[string]any{"type": "string"},
				},
			},
		},
	}
}

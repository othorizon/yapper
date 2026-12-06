package assets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// MaxFilteredBatch bounds a batch move or delete that names its takes by filter
// ("everything matching") rather than by id, so one request stays short and the
// project events it records stay within a few scheduler rounds.
const MaxFilteredBatch = 500

// batchDeleteWorkers bounds the OSS deletes one batch delete runs at a time.
const batchDeleteWorkers = 4

// ErrTooManyTakes is returned when a filter matches more than MaxFilteredBatch takes.
var ErrTooManyTakes = errors.New("too many dictations match")

// ErrBadFilter is returned for a batch filter the server cannot read exactly.
var ErrBadFilter = errors.New("bad filter")

// HistoryFilter narrows a member's own dictation history. The zero value matches
// every live take of the member.
type HistoryFilter struct {
	SourceType string     // "" = every type
	ProjectID  string     // "" = every project, "unassigned" = no project
	Query      string     // substring of the text or the app name
	From       *time.Time // take time, inclusive
	To         *time.Time // take time, inclusive
	// ListedAt bounds a batch to the takes the server had stored when the member
	// loaded the list (created_at, the server's clock), so a take that arrives
	// later, whatever time it was spoken, is never swept in.
	ListedAt *time.Time
}

// HistoryFilterFrom reads a HistoryFilter from query parameters (or JSON fields)
// named source_type, project_id, q, from and to. Dates are RFC 3339 or YYYY-MM-DD
// (a bare `to` date covers that whole day, UTC).
func HistoryFilterFrom(get func(string) string) HistoryFilter {
	f := HistoryFilter{
		SourceType: strings.TrimSpace(get("source_type")),
		ProjectID:  strings.TrimSpace(get("project_id")),
		Query:      strings.TrimSpace(get("q")),
	}
	if t, ok := parseFilterTime(get("from"), false); ok {
		f.From = &t
	}
	if t, ok := parseFilterTime(get("to"), true); ok {
		f.To = &t
	}
	return f
}

// conds appends f's SQL conditions on voice_assets alias v to conds/args.
func (f HistoryFilter) conds(conds []string, args []any) ([]string, []any) {
	if st := strings.TrimSpace(f.SourceType); st != "" {
		args = append(args, normalizeSourceType(st))
		conds = append(conds, fmt.Sprintf("v.source_type = $%d", len(args)))
	}
	if pid := strings.TrimSpace(f.ProjectID); pid != "" {
		if strings.EqualFold(pid, "unassigned") {
			conds = append(conds, "v.project_id IS NULL")
		} else {
			args = append(args, pid)
			conds = append(conds, fmt.Sprintf("v.project_id = $%d", len(args)))
		}
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		args = append(args, "%"+escapeLike(q)+"%")
		n := len(args)
		conds = append(conds, fmt.Sprintf(
			"(v.raw_text ILIKE $%d OR v.polished_text ILIKE $%d OR COALESCE(v.corrected_text, '') ILIKE $%d OR v.app_name ILIKE $%d)",
			n, n, n, n))
	}
	if f.From != nil {
		args = append(args, *f.From)
		conds = append(conds, fmt.Sprintf("v.timestamp >= $%d", len(args)))
	}
	if f.To != nil {
		args = append(args, *f.To)
		conds = append(conds, fmt.Sprintf("v.timestamp <= $%d", len(args)))
	}
	if f.ListedAt != nil {
		args = append(args, *f.ListedAt)
		conds = append(conds, fmt.Sprintf("v.created_at <= $%d", len(args)))
	}
	return conds, args
}

// batchFilterKeys are the fields a batch filter may carry.
var batchFilterKeys = map[string]bool{"source_type": true, "project_id": true, "q": true, "from": true, "to": true, "listed_at": true}

// ParseBatchFilter reads the filter of a batch move or delete strictly: every
// field must be known and a string, dates must parse, and listed_at (the list's
// server_time) is required. A filter that cannot be read exactly is refused
// rather than read more widely than the member meant.
func ParseBatchFilter(raw map[string]json.RawMessage) (HistoryFilter, error) {
	vals := map[string]string{}
	for k, v := range raw {
		if !batchFilterKeys[k] {
			return HistoryFilter{}, fmt.Errorf("%w: unknown field %q", ErrBadFilter, k)
		}
		var s string
		// null decodes into a string without an error; it must not read as "no condition".
		if strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &s) != nil {
			return HistoryFilter{}, fmt.Errorf("%w: %s must be a string", ErrBadFilter, k)
		}
		vals[k] = strings.TrimSpace(s)
	}
	f := HistoryFilterFrom(func(k string) string { return vals[k] })
	for _, k := range []string{"from", "to"} {
		if vals[k] != "" && ((k == "from" && f.From == nil) || (k == "to" && f.To == nil)) {
			return HistoryFilter{}, fmt.Errorf("%w: %s is not a date", ErrBadFilter, k)
		}
	}
	t, err := time.Parse(time.RFC3339Nano, vals["listed_at"])
	if err != nil {
		return HistoryFilter{}, fmt.Errorf("%w: listed_at (the list's server_time) is required", ErrBadFilter)
	}
	f.ListedAt = &t
	return f, nil
}

// escapeLike makes s match literally inside an ILIKE pattern.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// TakeSelection names the takes a batch action applies to: explicit ids, or
// every live take matching Filter (at most MaxFilteredBatch).
type TakeSelection struct {
	TakeIDs []string
	Filter  *HistoryFilter
}

// resolve returns the selected take ids, trimmed and de-duplicated. Explicit ids
// are returned as given (whether or not they exist); a filter is resolved to the
// member's live takes and fails with ErrTooManyTakes past MaxFilteredBatch.
func (p *Pipeline) resolve(ctx context.Context, userID uuid.UUID, sel TakeSelection) ([]string, error) {
	if sel.Filter == nil {
		seen := make(map[string]struct{}, len(sel.TakeIDs))
		out := make([]string, 0, len(sel.TakeIDs))
		for _, id := range sel.TakeIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
		return out, nil
	}
	conds, args := sel.Filter.conds([]string{"v.user_id = $1", "v.deleted_at IS NULL"}, []any{userID})
	args = append(args, MaxFilteredBatch+1)
	rows, err := p.pool.Query(ctx, fmt.Sprintf(`
		SELECT v.take_id FROM voice_assets v
		WHERE %s
		ORDER BY v.timestamp DESC, v.take_id DESC
		LIMIT $%d
	`, strings.Join(conds, " AND "), len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > MaxFilteredBatch {
		return nil, ErrTooManyTakes
	}
	return out, nil
}

// BatchResult reports a batch action: how many takes it applied to and which
// ones failed (to retry).
type BatchResult struct {
	Count  int      `json:"count"`
	Failed []string `json:"failed_take_ids"`
}

// BatchMove moves the selected takes of userID into projectID, or to Unassigned
// when projectID is nil or empty, one take at a time through MoveToProject, so
// each move records its own project events exactly like a single move. Takes that
// do not exist (or belong to someone else) are skipped, and Count leaves out takes
// that were already there. ErrProjectNotWritable fails the whole batch before
// anything moves.
func (p *Pipeline) BatchMove(ctx context.Context, userID uuid.UUID, sel TakeSelection, projectID *string) (BatchResult, error) {
	res := BatchResult{Failed: []string{}}
	if projectID != nil && strings.TrimSpace(*projectID) != "" && p.writableProject(ctx, userID, *projectID) == nil {
		return res, ErrProjectNotWritable
	}
	ids, err := p.resolve(ctx, userID, sel)
	if err != nil {
		return res, err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		_, moved, err := p.moveToProject(ctx, userID, id, projectID)
		switch {
		case errors.Is(err, ErrTakeNotFound):
		case errors.Is(err, ErrProjectNotWritable):
			// The project went away or access was lost mid-batch.
			return res, err
		case err != nil:
			p.logger.Warn("batch move: take failed", "take_id", id, "err", err)
			res.Failed = append(res.Failed, id)
		case moved:
			res.Count++
		}
	}
	return res, nil
}

// BatchDelete idempotently deletes the selected takes of userID, a few at a
// time. It keeps going past a take that fails and reports it in Failed.
func (p *Pipeline) BatchDelete(ctx context.Context, userID uuid.UUID, sel TakeSelection) (BatchResult, error) {
	res := BatchResult{Failed: []string{}}
	ids, err := p.resolve(ctx, userID, sel)
	if err != nil {
		return res, err
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan string)
	for range min(batchDeleteWorkers, len(ids)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range next {
				ok, err := p.deleteOne(ctx, userID, id)
				mu.Lock()
				switch {
				case err != nil:
					p.logger.Warn("batch delete: take failed", "take_id", id, "err", err)
					res.Failed = append(res.Failed, id)
				case ok:
					res.Count++
				}
				mu.Unlock()
			}
		}()
	}
	for _, id := range ids {
		next <- id
	}
	close(next)
	wg.Wait()
	return res, nil
}

// deleteOne runs DeleteByTakeID in a batch worker, turning a panic into an error:
// the worker is not the request goroutine, so the router's recoverer would not
// catch it and the whole server would stop.
func (p *Pipeline) deleteOne(ctx context.Context, userID uuid.UUID, takeID string) (ok bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			p.logger.Error("batch delete: panic", "take_id", takeID, "panic", r)
			ok, err = false, fmt.Errorf("panic: %v", r)
		}
	}()
	return p.DeleteByTakeID(ctx, userID, takeID)
}

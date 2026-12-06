// The member's word list and inference requests use the same precedence rules.
package vocab

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var builtInWords = []string{"Claude Code", "Claude", "Codex", "Cursor", "Typeless", "MCP", "GitHub", "worktree", "tmux", "OpenAI", "Anthropic", "ChatGPT", "DeepSeek", "Qwen", "Gemini", "Kimi", "Ollama", "blurt", "口喷鸡"}

// A zero limit includes hidden words for editing/undo. Model requests only see active words.
func (s *Service) cloudWords(ctx context.Context, uid uuid.UUID, hint string, limit int, relevantOnly bool) ([]ClientTermPayload, error) {
	rows, err := s.pool.Query(ctx, `
        WITH seeds AS (
            SELECT unnest($2::text[]) AS term, 'default' AS source
            UNION ALL
            SELECT name.term,'project' FROM projects p CROSS JOIN LATERAL (VALUES (p.name),(p.key)) name(term)
            WHERE p.deleted_at IS NULL AND length(name.term) BETWEEN 2 AND 40
              AND cardinality(regexp_split_to_array(trim(both ' -_' from name.term),'[[:space:]_-]+')) <= 3
              AND length(regexp_replace(name.term,'[^㐀-鿿豈-﫿]','','g')) <= 12
              AND (p.owner_id=$1 OR p.visibility='public' OR (p.visibility='invite_only' AND EXISTS (
                  SELECT FROM project_shares ps WHERE ps.project_id=p.id AND ps.target_user_id=$1)))
        ), candidates AS (
            SELECT term_key,term,CASE WHEN scope='team' THEN 'team' ELSE source END AS source,
                   state,sounds_like,hits,seen FROM vocab_terms
            WHERE scope='team' OR (scope='user' AND owner_id=$1)
            UNION ALL
            SELECT regexp_replace(lower(term),'[[:space:]_-]','','g'),term,source,'active','[]'::jsonb,0,0 FROM seeds
        ), chosen AS (
            SELECT DISTINCT ON (term_key) * FROM candidates WHERE term_key <> ''
            ORDER BY term_key,(state='active') DESC,CASE source WHEN 'manual' THEN 0 WHEN 'learned' THEN 1
                WHEN 'team' THEN 2 WHEN 'auto' THEN 3 WHEN 'project' THEN 4 ELSE 5 END,term
        ), effective AS (
            SELECT coalesce(c.term,o.term) AS term,coalesce(c.source,'manual') AS source,
                CASE WHEN o.state IN ('removed','rejected') THEN o.state ELSE coalesce(c.state,'removed') END AS state,
                coalesce(nullif(c.sounds_like,'null'),'[]') || coalesce(nullif(o.extra_sounds_like,'null'),'[]') AS sounds_like,
                greatest(c.hits,o.hits,0) AS hits,coalesce(c.seen,0) AS seen,coalesce(o.restore_revision,0) AS revision
            FROM chosen c FULL JOIN (SELECT * FROM user_vocab_overrides WHERE user_id=$1) o USING(term_key)
        ), ranked AS (
            SELECT effective.*, (strpos(lower($3),lower(term))>0 OR EXISTS (
                SELECT FROM jsonb_array_elements_text(sounds_like) alias(word)
                WHERE word<>'' AND strpos(lower($3),lower(word))>0
            )) AS mentioned FROM effective
        )
        SELECT term,source,state,sounds_like,hits,seen,revision FROM ranked
        WHERE ($4::int=0 OR state='active') AND (NOT $5 OR mentioned)
        ORDER BY mentioned DESC, CASE source WHEN 'manual' THEN 0 WHEN 'learned' THEN 1 WHEN 'team' THEN 2 WHEN 'auto' THEN 3 ELSE 4 END,
        hits DESC, lower(term),term LIMIT nullif($4,0)`, uid, builtInWords, hint, limit, relevantOnly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ClientTermPayload{}
	for rows.Next() {
		var t ClientTermPayload
		if err = rows.Scan(&t.Term, &t.Source, &t.State, &t.SoundsLike, &t.Hits, &t.Seen, &t.RestoreRevision); err != nil {
			return nil, err
		}
		t.SoundsLike = MergeSoundsLike(nil, t.SoundsLike, MaxSoundsLike)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) ModelWords(ctx context.Context, uid uuid.UUID, hint string, limit int, relevantOnly bool) ([]string, error) {
	terms, err := s.cloudWords(ctx, uid, hint, limit, relevantOnly)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(terms))
	for _, t := range terms {
		names = append(names, t.Term)
	}
	return names, nil
}

func (s *Service) handleWords(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	terms, err := s.cloudWords(r.Context(), u.UserID, "", 0, false)
	if err != nil {
		httpx.WriteError(w, 500, "list_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"user_id": u.UserID, "terms": terms})
}

func (s *Service) changeWords(w http.ResponseWriter, r *http.Request, importing bool) {
	var req struct {
		SyncRequest
		UserID *uuid.UUID `json:"user_id"`
	}
	if err := httpx.DecodeJSON(r, &req, 4<<20); err != nil {
		httpx.WriteError(w, 400, "bad_request", err.Error())
		return
	}
	u, _ := auth.FromContext(r.Context())
	if req.UserID != nil && *req.UserID != u.UserID {
		httpx.WriteError(w, http.StatusConflict, "account_changed", "account changed")
		return
	}
	ctx := r.Context()
	tx, err := s.pool.Begin(ctx)
	if err == nil {
		defer tx.Rollback(ctx)
		// Serialize edits/imports from multiple devices, including a remove followed by an undo.
		_, err = tx.Exec(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", u.UserID)
		for _, word := range req.Terms {
			if err != nil {
				break
			}
			err = writeMemberWord(ctx, tx, u.UserID, word, importing)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
	}
	if errors.Is(err, errWordChanged) {
		httpx.WriteError(w, http.StatusConflict, "vocab_changed", err.Error())
		return
	}
	if errors.Is(err, errInvalidWord) {
		httpx.WriteError(w, 400, "invalid_term", err.Error())
		return
	}
	if err != nil {
		httpx.WriteError(w, 500, "vocab_update_failed", err.Error())
		return
	}
	s.handleWords(w, r)
}

var errWordChanged = errors.New("vocabulary changed")
var errInvalidWord = errors.New("invalid vocabulary entry")

func writeMemberWord(ctx context.Context, tx pgx.Tx, uid uuid.UUID, t ClientTermPayload, importing bool) error {
	term := strings.TrimSpace(t.Term)
	key := NormalizeTermKey(term)
	if key == "" || utf8.RuneCountInString(term) > 256 || strings.IndexFunc(term, unicode.IsControl) >= 0 ||
		(t.State != "active" && t.State != "suggested" && t.State != "removed" && t.State != "rejected") {
		return errInvalidWord
	}
	hidden := t.State == "removed" || t.State == "rejected"
	personal := t.Source == "manual" || t.Source == "learned" || t.Source == "auto"
	if !personal && t.Source != "team" && t.Source != "project" && t.Source != "default" {
		return errInvalidWord
	}
	if !importing && t.ExpectedRevision != nil {
		var current int64
		err := tx.QueryRow(ctx, `SELECT coalesce((SELECT restore_revision FROM user_vocab_overrides WHERE user_id=$1 AND term_key=$2),0)`, uid, key).Scan(&current)
		if err != nil {
			return err
		}
		if current != *t.ExpectedRevision {
			return errWordChanged
		}
	}
	if importing {
		if !hidden && (!personal || t.Source == "auto") {
			return nil
		}
		var protected, existing bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM user_vocab_overrides WHERE user_id=$1 AND term_key=$2
                AND (cloud_managed OR restore_revision>0 OR state IN ('removed','rejected'))),
            EXISTS(SELECT FROM vocab_terms WHERE scope='user' AND owner_id=$1 AND term_key=$2 AND source IN ('manual','learned'))`, uid, key).Scan(&protected, &existing)
		if err != nil {
			return err
		}
		if protected || (!hidden && existing) {
			// Adopt already-synchronized personal data without replacing it with this device's spelling.
			_, err = tx.Exec(ctx, `INSERT INTO user_vocab_overrides(user_id,term_key,term,state,cloud_managed)
                VALUES($1,$2,$3,'active',true) ON CONFLICT(user_id,term_key) DO UPDATE SET cloud_managed=true`, uid, key, term)
			return err
		}
	}
	state := "active"
	if hidden {
		state = t.State
	}
	sl := MergeSoundsLike(nil, t.SoundsLike, MaxSoundsLike)
	if sl == nil {
		sl = []string{}
	}
	// Preserve the web restore revision. A stale old client cannot re-hide a restored word.
	_, err := tx.Exec(ctx, `INSERT INTO user_vocab_overrides(user_id,term_key,term,state,extra_sounds_like,hits,cloud_managed,restore_revision)
        VALUES($1,$2,$3,$4,to_jsonb($5::text[]),$6,true,1)
        ON CONFLICT(user_id,term_key) DO UPDATE SET term=excluded.term,state=excluded.state,cloud_managed=true,
        hits=greatest(user_vocab_overrides.hits,excluded.hits),extra_sounds_like=excluded.extra_sounds_like,
        restore_revision=user_vocab_overrides.restore_revision+1,updated_at=now()`, uid, key, term, state, sl, max(0, t.Hits))
	if err != nil || hidden {
		return err
	}
	if !personal && t.State != "suggested" {
		// Undoing a personal spelling restores the underlying team or seed spelling.
		_, err = tx.Exec(ctx, `DELETE FROM vocab_terms WHERE scope='user' AND owner_id=$1 AND term_key=$2 AND source IN ('manual','learned')`, uid, key)
		return err
	}
	if !personal {
		t.Source = "learned"
	}
	_, err = tx.Exec(ctx, `INSERT INTO vocab_terms(id,scope,owner_id,term_key,term,source,state,sounds_like,hits,seen)
        VALUES($1,'user',$2,$3,$4,$5,$6,to_jsonb($7::text[]),$8,$9)
        ON CONFLICT(owner_id,term_key) WHERE scope='user' DO UPDATE SET term=excluded.term,source=excluded.source,
        state=excluded.state,sounds_like=excluded.sounds_like,hits=greatest(vocab_terms.hits,excluded.hits),
        seen=greatest(vocab_terms.seen,excluded.seen),updated_at=now()`, httpx.NewULID(), uid, key, term, t.Source, t.State, sl, max(0, t.Hits), max(0, t.Seen))
	return err
}

package vocab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/memory"
)

// Term represents one personal or team-shared vocabulary entry.
type Term struct {
	RestoreRevision int64      `json:"restore_revision,omitempty"`
	ID              string     `json:"id"`
	Scope           string     `json:"scope"` // "user" | "team"
	OwnerID         *uuid.UUID `json:"owner_id,omitempty"`
	Term            string     `json:"term"`
	TermKey         string     `json:"term_key"`
	SoundsLike      []string   `json:"sounds_like"`
	Source          string     `json:"source"` // "manual" | "learned" | "auto" | "team"
	State           string     `json:"state"`  // "active" | "suggested"
	Hits            int        `json:"hits"`
	Seen            int        `json:"seen"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// Override represents a per-user tombstone or local override for a term_key.
type Override struct {
	RestoreRevision int64     `json:"restore_revision,omitempty"`
	TermKey         string    `json:"term_key"`
	Term            string    `json:"term"`
	State           string    `json:"state"` // "active" | "removed" | "rejected"
	ExtraSoundsLike []string  `json:"extra_sounds_like"`
	Hits            int       `json:"hits"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// MaxSuggestedTerms caps unreviewed suggested vocabulary terms per member to the most recent entries.
const MaxSuggestedTerms = 20

// ClientTermPayload is sent by clients during POST /api/v1/vocab/sync.
type ClientTermPayload struct {
	ExpectedRevision *int64   `json:"if_revision,omitempty"`
	RestoreRevision  int64    `json:"restore_revision,omitempty"`
	Term             string   `json:"term"`
	SoundsLike       []string `json:"sounds_like,omitempty"`
	Source           string   `json:"source"` // manual | learned | auto | team | project | default
	State            string   `json:"state"`  // active | suggested | removed | rejected
	Hits             int      `json:"hits,omitempty"`
	Seen             int      `json:"seen,omitempty"`
	Added            string   `json:"added,omitempty"`
}

// SyncRequest is uploaded by clients to synchronize vocabulary without conflict.
type SyncRequest struct {
	Terms []ClientTermPayload `json:"terms"`
}

// SyncResponse returns merged active/suggested terms and user tombstones for client vocabulary.json.
type SyncResponse struct {
	Terms      []Term     `json:"terms"`
	Overrides  []Override `json:"overrides"`
	ServerTime time.Time  `json:"server_time"`
}

// TeamListFilter filters admin team vocabulary queries.
type TeamListFilter struct {
	Page     int
	PageSize int
	Query    string
	Source   string
}

// Service manages personal + team auto-vocabulary mining, conflict-free client sync, and admin management.
type Service struct {
	pool   *pgxpool.Pool
	logger *slog.Logger

	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

// NewService creates the vocabulary service and optionally starts the background miner.
func NewService(pool *pgxpool.Pool, startWorker bool, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Service{
		pool:   pool,
		logger: logger,
		stopCh: make(chan struct{}),
	}
	if startWorker {
		s.wg.Add(1)
		go s.minerLoop()
	}
	return s
}

// Stop shuts down the background vocab miner cleanly.
func (s *Service) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

func (s *Service) minerLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			if err := s.RunMiningCycle(ctx); err != nil {
				s.logger.Warn("vocab mining cycle failed", "err", err)
			}
			cancel()
		case <-s.stopCh:
			return
		}
	}
}

// IngestCandidates records domain terms extracted by the memory worker. Every
// term goes to the member's personal vocabulary. When projectID names the
// project whose kept work content the terms came from and that project is
// public, the project is recorded as a source of the term and the term may be
// promoted to the team vocabulary.
func (s *Service) IngestCandidates(ctx context.Context, userID uuid.UUID, projectID string, candidates []memory.VocabCandidate) {
	teamEligible := s.isPublicProject(ctx, projectID)
	for _, c := range candidates {
		term := strings.TrimSpace(c.Term)
		if !ValidateTerm(term) {
			continue
		}
		key := NormalizeTermKey(term)
		if key == "" {
			continue
		}
		// Never resurrect a tombstoned term for this user.
		if s.isUserTombstoned(ctx, userID, key) {
			continue
		}
		_ = s.upsertAutoUserTerm(ctx, userID, term, key, c.SoundsLike, false)
		if teamEligible {
			if ok, err := s.recordSourceIfPublic(ctx, key, projectID); err == nil && ok {
				_ = s.maybePromoteTeamTerm(ctx, term, key, c.SoundsLike)
			}
		}
	}
}

// RunMiningCycle scans recent user corrections and shared projects/items to mine personal and team vocabulary.
func (s *Service) RunMiningCycle(ctx context.Context) error {
	// 1. Mine explicit user corrections from voice_assets (raw_text vs corrected_text).
	// A correction may feed team vocabulary only when the take's work content was
	// kept in a public project; every correction feeds the speaker's own vocabulary.
	rows, err := s.pool.Query(ctx, `
		SELECT v.user_id, v.raw_text, v.corrected_text,
		       CASE WHEN v.project_memory_status = 'included'
		             AND p.visibility = 'public' AND p.deleted_at IS NULL
		            THEN p.id ELSE '' END
		FROM voice_assets v
		LEFT JOIN projects p ON p.id = v.project_id
		WHERE v.deleted_at IS NULL
		  AND v.corrected_text IS NOT NULL
		  AND v.corrected_text <> ''
		  AND v.raw_text <> ''
		  AND v.updated_at >= now() - interval '7 days'
		ORDER BY v.updated_at DESC
		LIMIT 500
	`)
	if err != nil {
		return err
	}
	type corrRow struct {
		uid           uuid.UUID
		raw           string
		corrected     string
		publicProject string
	}
	var corrList []corrRow
	for rows.Next() {
		var r corrRow
		if rows.Scan(&r.uid, &r.raw, &r.corrected, &r.publicProject) == nil {
			corrList = append(corrList, r)
		}
	}
	rows.Close()

	for _, r := range corrList {
		pairs := ExtractCorrections(r.raw, r.corrected)
		for _, pair := range pairs {
			key := NormalizeTermKey(pair.Term)
			if key == "" || s.isUserTombstoned(ctx, r.uid, key) {
				continue
			}
			// Explicit user correction is strong evidence -> promote directly to active for this user.
			_ = s.upsertAutoUserTerm(ctx, r.uid, pair.Term, key, []string{pair.SoundsLike}, true)
			if r.publicProject != "" {
				_ = s.recordSource(ctx, key, r.publicProject)
				_ = s.maybePromoteTeamTerm(ctx, pair.Term, key, []string{pair.SoundsLike})
			}
		}
	}

	// 2. Mine public project names into team vocabulary (public projects only).
	pRows, err := s.pool.Query(ctx, `
		SELECT id, name FROM projects
		WHERE deleted_at IS NULL AND visibility = 'public'
	`)
	if err != nil {
		return err
	}
	type publicProject struct{ id, name string }
	var public []publicProject
	for pRows.Next() {
		var p publicProject
		if pRows.Scan(&p.id, &p.name) == nil {
			public = append(public, p)
		}
	}
	pRows.Close()
	for _, p := range public {
		name := strings.TrimSpace(p.name)
		if !ValidateTerm(name) {
			continue
		}
		key := NormalizeTermKey(name)
		_ = s.recordSource(ctx, key, p.id)
		_ = s.upsertTeamTerm(ctx, name, key, nil, "team", true)
	}
	return nil
}

// RecomputeTeamVocab is the nightly team vocabulary pass: a learned team term
// stays only while at least one of the projects it was learned from is still
// public (and not deleted). Terms an admin added by hand are never removed here,
// and members' own tombstones are untouched.
func (s *Service) RecomputeTeamVocab(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM vocab_terms t
		WHERE t.scope = 'team'
		  AND t.source <> 'manual'
		  AND NOT EXISTS (
			SELECT 1 FROM vocab_term_sources src
			JOIN projects p ON p.id = src.project_id
			WHERE src.term_key = t.term_key
			  AND p.visibility = 'public'
			  AND p.deleted_at IS NULL
		  )
	`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// isPublicProject reports whether projectID names a live public project.
func (s *Service) isPublicProject(ctx context.Context, projectID string) bool {
	if strings.TrimSpace(projectID) == "" {
		return false
	}
	var public bool
	err := s.pool.QueryRow(ctx, `
		SELECT visibility = 'public' AND deleted_at IS NULL FROM projects WHERE id = $1
	`, projectID).Scan(&public)
	return err == nil && public
}

// recordSource notes that a team-vocabulary candidate was seen in a public project.
func (s *Service) recordSource(ctx context.Context, termKey, projectID string) error {
	_, err := s.recordSourceIfPublic(ctx, termKey, projectID)
	return err
}

// recordSourceIfPublic locks the project row with FOR SHARE so a concurrent
// DeleteProject cannot race and leave an orphaned vocab_term_sources row.
func (s *Service) recordSourceIfPublic(ctx context.Context, termKey, projectID string) (bool, error) {
	if strings.TrimSpace(projectID) == "" {
		return false, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var livePublic int
	if err := tx.QueryRow(ctx, `
		SELECT 1 FROM projects WHERE id = $1 AND visibility = 'public' AND deleted_at IS NULL FOR SHARE
	`, projectID).Scan(&livePublic); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO vocab_term_sources (term_key, project_id, hits, updated_at)
		VALUES ($1, $2, 1, now())
		ON CONFLICT (term_key, project_id) DO UPDATE SET
			hits = vocab_term_sources.hits + 1,
			updated_at = now()
	`, termKey, projectID); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// Sync executes the 4 conflict-free merge rules between a client's vocabulary.json and cloud personal/team tables.
func (s *Service) Sync(ctx context.Context, userID uuid.UUID, req SyncRequest) (*SyncResponse, error) {
	if len(req.Terms) > 0 {
		if err := s.applyLegacySnapshot(ctx, userID, req); err != nil {
			return nil, err
		}
	}
	// Build merged response: overrides + personal terms + non-tombstoned team terms.
	overrides, overrideMap, err := s.listUserOverrides(ctx, userID)
	if err != nil {
		return nil, err
	}
	userTerms, err := s.listTerms(ctx, "user", &userID)
	if err != nil {
		return nil, err
	}
	teamTerms, err := s.listTerms(ctx, "team", nil)
	if err != nil {
		return nil, err
	}

	mergedByKey := make(map[string]Term, len(userTerms)+len(teamTerms))
	// Insert team terms first (lowest precedence vs manual/learned).
	for _, tt := range teamTerms {
		if ov, ok := overrideMap[tt.TermKey]; ok {
			if ov.State == "removed" || ov.State == "rejected" {
				continue // Rule 1: tombstoned for this user only
			}
			tt.RestoreRevision = ov.RestoreRevision
			tt.SoundsLike = MergeSoundsLike(tt.SoundsLike, ov.ExtraSoundsLike, MaxSoundsLike)
			if ov.Hits > tt.Hits {
				tt.Hits = ov.Hits
			}
		}
		mergedByKey[tt.TermKey] = tt
	}
	// Overlay user terms (manual/learned/auto).
	for _, ut := range userTerms {
		if ov, ok := overrideMap[ut.TermKey]; ok {
			if ov.State == "removed" || ov.State == "rejected" {
				continue
			}
			ut.RestoreRevision = ov.RestoreRevision
			ut.SoundsLike = MergeSoundsLike(ut.SoundsLike, ov.ExtraSoundsLike, MaxSoundsLike)
			if ov.Hits > ut.Hits {
				ut.Hits = ov.Hits
			}
		}
		if existing, exists := mergedByKey[ut.TermKey]; exists {
			// Union sounds_like and preserve manual/learned priority.
			ut.SoundsLike = MergeSoundsLike(ut.SoundsLike, existing.SoundsLike, MaxSoundsLike)
			if ut.Source == "auto" && existing.Source == "team" || existing.RestoreRevision > 0 && (ut.Source == "auto" || ut.State == "suggested") {
				existing.SoundsLike = ut.SoundsLike
				mergedByKey[ut.TermKey] = existing
				continue
			}
		}
		mergedByKey[ut.TermKey] = ut
	}

	outTerms := capSuggestedTerms(mergedByKey, MaxSuggestedTerms)

	return &SyncResponse{
		Terms:      outTerms,
		Overrides:  overrides,
		ServerTime: time.Now().UTC(),
	}, nil
}

func (s *Service) applyLegacySnapshot(ctx context.Context, userID uuid.UUID, req SyncRequest) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", userID); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, "SELECT term_key FROM user_vocab_overrides WHERE user_id=$1 AND cloud_managed", userID)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	managed := make(map[string]bool, len(keys))
	for _, k := range keys {
		managed[k] = true
	}
	for _, ct := range req.Terms {
		term := strings.TrimSpace(ct.Term)
		key := NormalizeTermKey(term)
		if key == "" {
			continue
		}
		if managed[key] {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(ct.State))
		source := strings.ToLower(strings.TrimSpace(ct.Source))

		// A removal only wins if the device has seen the latest explicit restore.
		if state == "removed" || state == "rejected" {
			if err := s.upsertOverride(ctx, tx, userID, key, term, state, ct.SoundsLike, ct.Hits, ct.RestoreRevision); err != nil {
				return err
			}
			continue
		}

		// Ignore built-in / project-only client seeds from polluting cloud personal tables unless tombstoned above.
		if source == "default" || source == "project" {
			continue
		}

		// Rule 2 & 3: Active manual/learned user terms roam across devices and union sounds_like + hits.
		if source == "manual" || source == "learned" {
			if state != "active" && state != "suggested" {
				state = "active"
			}
			// If the user explicitly re-added a previously removed term as manual, clear its tombstone.
			if source == "manual" && state == "active" {
				if _, err := tx.Exec(ctx, `UPDATE user_vocab_overrides SET state = 'active', updated_at = now()
					WHERE user_id = $1 AND term_key = $2 AND state IN ('removed','rejected')`, userID, key); err != nil {
					return err
				}
			}
			if err := s.upsertUserRoamingTerm(ctx, tx, userID, term, key, ct.SoundsLike, source, state, ct.Hits, ct.Seen); err != nil {
				return err
			}
			continue
		}

		// For auto/team terms that the user accepted or updated hits/sounds_like on, record active override metadata.
		if (source == "auto" || source == "team") && state == "active" && (len(ct.SoundsLike) > 0 || ct.Hits > 0) {
			if err := s.upsertOverride(ctx, tx, userID, key, term, "active", ct.SoundsLike, ct.Hits, ct.RestoreRevision); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func sourcePriority(src string) int {
	switch src {
	case "manual":
		return 0
	case "learned":
		return 1
	case "auto":
		return 2
	case "team":
		return 3
	default:
		return 4
	}
}

// ListTeamVocabPaged lists team-shared vocabulary terms for the admin portal.
func (s *Service) ListTeamVocabPaged(ctx context.Context, f TeamListFilter) ([]Term, int64, error) {
	page := f.Page
	if page <= 0 {
		page = 1
	}
	pageSize := f.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	args := []any{}
	conds := []string{"scope = 'team'"}
	if q := strings.TrimSpace(f.Query); q != "" {
		args = append(args, "%"+q+"%")
		n := len(args)
		conds = append(conds, fmt.Sprintf("(term ILIKE $%d OR sounds_like::text ILIKE $%d)", n, n))
	}
	if src := strings.TrimSpace(f.Source); src != "" {
		args = append(args, src)
		conds = append(conds, fmt.Sprintf("source = $%d", len(args)))
	}
	whereClause := strings.Join(conds, " AND ")

	var total int64
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM vocab_terms WHERE `+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * pageSize
	queryArgs := append(append([]any{}, args...), pageSize, offset)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, scope, owner_id, term, term_key, sounds_like, source, state, hits, seen, created_at, updated_at
		FROM vocab_terms
		WHERE %s
		ORDER BY updated_at DESC
		LIMIT $%d OFFSET $%d
	`, whereClause, len(args)+1, len(args)+2), queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]Term, 0)
	for rows.Next() {
		t, err := scanTerm(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, t)
	}
	return out, total, rows.Err()
}

// CreateTeamVocab creates or updates an admin-managed team vocabulary entry.
func (s *Service) CreateTeamVocab(ctx context.Context, term string, soundsLike []string) (*Term, error) {
	term = strings.TrimSpace(term)
	if term == "" || len([]rune(term)) > 60 {
		return nil, fmt.Errorf("term must be 1..60 characters")
	}
	key := NormalizeTermKey(term)
	if key == "" {
		return nil, fmt.Errorf("invalid term")
	}
	if err := s.upsertTeamTerm(ctx, term, key, soundsLike, "manual", true); err != nil {
		return nil, err
	}
	return s.getTeamTermByKey(ctx, key)
}

// UpdateTeamVocab updates a team vocabulary entry by ID.
func (s *Service) UpdateTeamVocab(ctx context.Context, id string, term *string, soundsLike *[]string, state *string) (*Term, error) {
	var cur Term
	var slBytes []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, scope, owner_id, term, term_key, sounds_like, source, state, hits, seen, created_at, updated_at
		FROM vocab_terms WHERE id = $1 AND scope = 'team'
	`, id).Scan(&cur.ID, &cur.Scope, &cur.OwnerID, &cur.Term, &cur.TermKey, &slBytes, &cur.Source, &cur.State, &cur.Hits, &cur.Seen, &cur.CreatedAt, &cur.UpdatedAt)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(slBytes, &cur.SoundsLike)

	newTerm := cur.Term
	newKey := cur.TermKey
	if term != nil && strings.TrimSpace(*term) != "" {
		newTerm = strings.TrimSpace(*term)
		newKey = NormalizeTermKey(newTerm)
	}
	newSL := cur.SoundsLike
	if soundsLike != nil {
		newSL = MergeSoundsLike(*soundsLike, nil, MaxSoundsLike)
	}
	newState := cur.State
	if state != nil && (*state == "active" || *state == "suggested") {
		newState = *state
	}
	newSLBytes, _ := json.Marshal(newSL)
	_, err = s.pool.Exec(ctx, `
		UPDATE vocab_terms
		SET term = $2, term_key = $3, sounds_like = $4, state = $5, updated_at = now()
		WHERE id = $1 AND scope = 'team'
	`, id, newTerm, newKey, newSLBytes, newState)
	if err != nil {
		return nil, err
	}
	if newKey != cur.TermKey {
		// Keep the renamed term's source projects, so the nightly pass still finds them.
		_, _ = s.pool.Exec(ctx, `
			INSERT INTO vocab_term_sources (term_key, project_id, hits, updated_at)
			SELECT $2, project_id, hits, now() FROM vocab_term_sources WHERE term_key = $1
			ON CONFLICT (term_key, project_id) DO UPDATE SET
				hits = vocab_term_sources.hits + EXCLUDED.hits,
				updated_at = now()
		`, cur.TermKey, newKey)
	}
	return s.getTeamTermByKey(ctx, newKey)
}

// DeleteTeamVocab deletes a team vocabulary entry by ID (idempotent).
func (s *Service) DeleteTeamVocab(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM vocab_terms WHERE id = $1 AND scope = 'team'`, strings.TrimSpace(id))
	return err
}

func (s *Service) isUserTombstoned(ctx context.Context, userID uuid.UUID, termKey string) bool {
	var state string
	err := s.pool.QueryRow(ctx, `
		SELECT state FROM user_vocab_overrides WHERE user_id = $1 AND term_key = $2
	`, userID, termKey).Scan(&state)
	return err == nil && (state == "removed" || state == "rejected")
}

func (s *Service) upsertOverride(ctx context.Context, tx pgx.Tx, userID uuid.UUID, key, term, state string, extraSL []string, hits int, revision int64) error {
	var curSLBytes []byte
	var curHits int
	_ = tx.QueryRow(ctx, `SELECT extra_sounds_like, hits FROM user_vocab_overrides WHERE user_id = $1 AND term_key = $2`, userID, key).Scan(&curSLBytes, &curHits)
	var curSL []string
	_ = json.Unmarshal(curSLBytes, &curSL)
	mergedSL := MergeSoundsLike(curSL, extraSL, MaxSoundsLike)
	if hits < curHits {
		hits = curHits
	}
	slBytes, _ := json.Marshal(mergedSL)
	_, err := tx.Exec(ctx, `
		WITH applied AS (
			INSERT INTO user_vocab_overrides (user_id, term_key, term, state, extra_sounds_like, hits, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, now())
			ON CONFLICT (user_id, term_key) DO UPDATE SET
				term = EXCLUDED.term,
				state = EXCLUDED.state,
				extra_sounds_like = EXCLUDED.extra_sounds_like,
				hits = GREATEST(user_vocab_overrides.hits, EXCLUDED.hits),
				updated_at = now()
			WHERE user_vocab_overrides.restore_revision = $7
			  AND (EXCLUDED.state <> 'active' OR user_vocab_overrides.state = 'active')
			RETURNING user_id, term_key, state
		)
		DELETE FROM vocab_terms t USING applied a
		WHERE a.state IN ('removed','rejected') AND t.scope = 'user'
		  AND t.owner_id = a.user_id AND t.term_key = a.term_key
	`, userID, key, term, state, slBytes, hits, revision)
	return err
}

func (s *Service) upsertUserRoamingTerm(ctx context.Context, tx pgx.Tx, userID uuid.UUID, term, key string, soundsLike []string, source, state string, hits, seen int) error {
	var curSLBytes []byte
	var curSource string
	var curHits, curSeen int
	err := tx.QueryRow(ctx, `
		SELECT sounds_like, source, hits, seen
		FROM vocab_terms WHERE scope = 'user' AND owner_id = $1 AND term_key = $2
	`, userID, key).Scan(&curSLBytes, &curSource, &curHits, &curSeen)
	var curSL []string
	if err == nil {
		_ = json.Unmarshal(curSLBytes, &curSL)
		if curSource == "manual" && source != "manual" {
			source = "manual"
		}
	}
	mergedSL := MergeSoundsLike(curSL, soundsLike, MaxSoundsLike)
	slBytes, _ := json.Marshal(mergedSL)
	if seen <= 0 {
		seen = 1
	}
	if curSeen > seen {
		seen = curSeen
	}
	if curHits > hits {
		hits = curHits
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO vocab_terms (id, scope, owner_id, term, term_key, sounds_like, source, state, hits, seen, created_at, updated_at)
		VALUES ($1, 'user', $2, $3, $4, $5, $6, $7, $8, $9, now(), now())
		ON CONFLICT (owner_id, term_key) WHERE scope = 'user' DO UPDATE SET
			term = EXCLUDED.term,
			sounds_like = EXCLUDED.sounds_like,
			source = EXCLUDED.source,
			state = EXCLUDED.state,
			hits = GREATEST(vocab_terms.hits, EXCLUDED.hits),
			seen = GREATEST(vocab_terms.seen, EXCLUDED.seen),
			updated_at = now()
	`, httpx.NewULID(), userID, term, key, slBytes, source, state, hits, seen)
	if err != nil || state != "suggested" {
		return err
	}
	return pruneUserSuggestionsTx(ctx, tx, userID, MaxSuggestedTerms)
}

func (s *Service) upsertAutoUserTerm(ctx context.Context, userID uuid.UUID, term, key string, soundsLike []string, strongEvidence bool) error {
	var curSLBytes []byte
	var curSource, curState string
	var curSeen int
	err := s.pool.QueryRow(ctx, `
		SELECT sounds_like, source, state, seen
		FROM vocab_terms WHERE scope = 'user' AND owner_id = $1 AND term_key = $2
	`, userID, key).Scan(&curSLBytes, &curSource, &curState, &curSeen)
	var curSL []string
	newSeen := 1
	newSource := "auto"
	newState := "suggested"
	if strongEvidence {
		newState = "active"
	}
	if err == nil {
		_ = json.Unmarshal(curSLBytes, &curSL)
		newSeen = curSeen + 1
		if curSource == "manual" || curSource == "learned" {
			newSource = curSource
		}
		if curState == "active" || newSeen >= 2 {
			newState = "active"
		}
	}
	mergedSL := MergeSoundsLike(curSL, soundsLike, MaxSoundsLike)
	slBytes, _ := json.Marshal(mergedSL)
	_, err = s.pool.Exec(ctx, `
		INSERT INTO vocab_terms (id, scope, owner_id, term, term_key, sounds_like, source, state, hits, seen, created_at, updated_at)
		VALUES ($1, 'user', $2, $3, $4, $5, $6, $7, 0, $8, now(), now())
		ON CONFLICT (owner_id, term_key) WHERE scope = 'user' DO UPDATE SET
			sounds_like = EXCLUDED.sounds_like,
			state = EXCLUDED.state,
			seen = EXCLUDED.seen,
			updated_at = now()
	`, httpx.NewULID(), userID, term, key, slBytes, newSource, newState, newSeen)
	if err != nil || newState != "suggested" {
		return err
	}
	return s.pruneUserSuggestions(ctx, userID, MaxSuggestedTerms)
}

func (s *Service) maybePromoteTeamTerm(ctx context.Context, term, key string, soundsLike []string) error {
	// Promote to team vocabulary when seen across >= 2 distinct members (or already in team vocab).
	var memberCount int
	_ = s.pool.QueryRow(ctx, `
		SELECT COUNT(DISTINCT owner_id) FROM vocab_terms WHERE scope = 'user' AND term_key = $1
	`, key).Scan(&memberCount)
	if memberCount < 2 {
		var exists bool
		_ = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vocab_terms WHERE scope = 'team' AND term_key = $1)`, key).Scan(&exists)
		if !exists {
			return nil
		}
	}
	return s.upsertTeamTerm(ctx, term, key, soundsLike, "team", true)
}

func (s *Service) upsertTeamTerm(ctx context.Context, term, key string, soundsLike []string, source string, active bool) error {
	var curSLBytes []byte
	incomingManual := source == "manual"
	var curSource string
	var curSeen int
	err := s.pool.QueryRow(ctx, `
		SELECT sounds_like, source, seen FROM vocab_terms WHERE scope = 'team' AND term_key = $1
	`, key).Scan(&curSLBytes, &curSource, &curSeen)
	var curSL []string
	newSeen := 1
	if err == nil {
		_ = json.Unmarshal(curSLBytes, &curSL)
		newSeen = curSeen + 1
		if curSource == "manual" && source != "manual" {
			source = "manual"
		}
	}
	mergedSL := MergeSoundsLike(curSL, soundsLike, MaxSoundsLike)
	slBytes, _ := json.Marshal(mergedSL)
	state := "active"
	if !active {
		state = "suggested"
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO vocab_terms (id, scope, owner_id, term, term_key, sounds_like, source, state, hits, seen, created_at, updated_at)
		VALUES ($1, 'team', NULL, $2, $3, $4, $5, $6, 0, $7, now(), now())
		ON CONFLICT (term_key) WHERE scope = 'team' DO UPDATE SET
			term = CASE WHEN vocab_terms.source='manual' AND NOT $8 THEN vocab_terms.term ELSE EXCLUDED.term END,
			sounds_like = EXCLUDED.sounds_like,
			source = EXCLUDED.source,
			state = EXCLUDED.state,
			seen = EXCLUDED.seen,
			updated_at = now()
	`, httpx.NewULID(), term, key, slBytes, source, state, newSeen, incomingManual)
	return err
}

func (s *Service) getTeamTermByKey(ctx context.Context, key string) (*Term, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, scope, owner_id, term, term_key, sounds_like, source, state, hits, seen, created_at, updated_at
		FROM vocab_terms WHERE scope = 'team' AND term_key = $1
	`, key)
	t, err := scanTerm(row)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Service) listTerms(ctx context.Context, scope string, ownerID *uuid.UUID) ([]Term, error) {
	var rows pgx.Rows
	var err error
	if ownerID != nil {
		rows, err = s.pool.Query(ctx, `
			SELECT id, scope, owner_id, term, term_key, sounds_like, source, state, hits, seen, created_at, updated_at
			FROM vocab_terms WHERE scope = $1 AND owner_id = $2
			ORDER BY updated_at DESC
		`, scope, *ownerID)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, scope, owner_id, term, term_key, sounds_like, source, state, hits, seen, created_at, updated_at
			FROM vocab_terms WHERE scope = $1
			ORDER BY updated_at DESC
		`, scope)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Term, 0)
	for rows.Next() {
		t, err := scanTerm(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) listUserOverrides(ctx context.Context, userID uuid.UUID) ([]Override, map[string]Override, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT term_key, term, state, extra_sounds_like, hits, updated_at, restore_revision
		FROM user_vocab_overrides
		WHERE user_id = $1
		ORDER BY updated_at DESC
	`, userID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	list := make([]Override, 0)
	byKey := make(map[string]Override)
	for rows.Next() {
		var o Override
		var slBytes []byte
		if err := rows.Scan(&o.TermKey, &o.Term, &o.State, &slBytes, &o.Hits, &o.UpdatedAt, &o.RestoreRevision); err != nil {
			return nil, nil, err
		}
		_ = json.Unmarshal(slBytes, &o.ExtraSoundsLike)
		if o.ExtraSoundsLike == nil {
			o.ExtraSoundsLike = []string{}
		}
		list = append(list, o)
		byKey[o.TermKey] = o
	}
	return list, byKey, rows.Err()
}

type termScanner interface {
	Scan(dest ...any) error
}

func scanTerm(sc termScanner) (Term, error) {
	var t Term
	var slBytes []byte
	err := sc.Scan(&t.ID, &t.Scope, &t.OwnerID, &t.Term, &t.TermKey, &slBytes, &t.Source, &t.State, &t.Hits, &t.Seen, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return t, err
	}
	_ = json.Unmarshal(slBytes, &t.SoundsLike)
	if t.SoundsLike == nil {
		t.SoundsLike = []string{}
	}
	return t, nil
}

var ErrNotFound = errors.New("vocab term not found")

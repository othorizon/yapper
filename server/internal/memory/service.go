package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/assets"
	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/proxy"
)

const TeamBankID = "team_workspace"

// UserBankID returns the isolated Hindsight memory bank ID for a single user.
func UserBankID(userID uuid.UUID) string {
	return "user_" + userID.String()
}

// VocabCandidate is a domain term extracted during episode processing.
type VocabCandidate struct {
	Term       string   `json:"term"`
	SoundsLike []string `json:"sounds_like,omitempty"`
}

// CandidateVocabHook receives candidate domain terms extracted from episodes.
type CandidateVocabHook func(ctx context.Context, userID uuid.UUID, teamEligible bool, terms []VocabCandidate)

// Options configures background windowing & worker startup for the memory service.
type Options struct {
	WindowIdle    time.Duration
	WindowMaxSpan time.Duration
	StartWorkers  bool
}

// Service manages Hindsight memory ingestion, work-signal filtering, item sync, retraction, and ACL-gated recall.
type Service struct {
	pool          *pgxpool.Pool
	client        Client
	proxy         *proxy.Service
	assets        *assets.Pipeline
	collab        *collab.Service
	logger        *slog.Logger
	windowIdle    time.Duration
	windowMaxSpan time.Duration

	mu        sync.RWMutex
	vocabHook CandidateVocabHook

	itemCh   chan itemSyncJob
	projCh   chan string
	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

type itemSyncJob struct {
	itemID  string
	deleted bool
}

// NewService constructs the memory service and optionally starts background workers.
func NewService(
	pool *pgxpool.Pool,
	client Client,
	proxySvc *proxy.Service,
	assetPipe *assets.Pipeline,
	collabSvc *collab.Service,
	opts Options,
	logger *slog.Logger,
) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.WindowIdle <= 0 {
		opts.WindowIdle = 10 * time.Minute
	}
	if opts.WindowMaxSpan <= 0 {
		opts.WindowMaxSpan = 15 * time.Minute
	}
	s := &Service{
		pool:          pool,
		client:        client,
		proxy:         proxySvc,
		assets:        assetPipe,
		collab:        collabSvc,
		logger:        logger,
		windowIdle:    opts.WindowIdle,
		windowMaxSpan: opts.WindowMaxSpan,
		itemCh:        make(chan itemSyncJob, 256),
		projCh:        make(chan string, 64),
		stopCh:        make(chan struct{}),
	}
	if opts.StartWorkers {
		s.wg.Add(2)
		go s.episodeLoop()
		go s.itemLoop()
	}
	return s
}

// SetVocabHook attaches the vocab miner callback to receive extracted domain terms.
func (s *Service) SetVocabHook(fn CandidateVocabHook) {
	s.mu.Lock()
	s.vocabHook = fn
	s.mu.Unlock()
}

// Enabled reports whether a Hindsight Sidecar is configured.
func (s *Service) Enabled() bool {
	return s != nil && s.client != nil && s.client.Enabled()
}

// Client returns the underlying Hindsight client (for reports archival).
func (s *Service) Client() Client {
	return s.client
}

// Stop shuts down background workers gracefully.
func (s *Service) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

// EnqueueItemSync schedules an asynchronous Hindsight upsert/delete for one item.
func (s *Service) EnqueueItemSync(itemID string, deleted bool) {
	if !s.Enabled() || strings.TrimSpace(itemID) == "" {
		return
	}
	select {
	case s.itemCh <- itemSyncJob{itemID: itemID, deleted: deleted}:
	default:
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_ = s.SyncItem(ctx, itemID)
		}()
	}
}

// EnqueueProjectSync schedules re-indexing all items in a project after its sharing visibility changed.
func (s *Service) EnqueueProjectSync(projectID string) {
	if !s.Enabled() || strings.TrimSpace(projectID) == "" {
		return
	}
	select {
	case s.projCh <- projectID:
	default:
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = s.SyncProjectItems(ctx, projectID)
		}()
	}
}

func (s *Service) episodeLoop() {
	defer s.wg.Done()
	// Run an initial shared-item backfill once on startup if Hindsight is enabled.
	if s.Enabled() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		if err := s.BackfillSharedItems(ctx); err != nil {
			s.logger.Warn("shared items backfill finished with error", "err", err)
		}
		cancel()
	}

	ticker := time.NewTicker(45 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			if err := s.ProcessPendingEpisodes(ctx, false); err != nil {
				s.logger.Warn("process pending episodes failed", "err", err)
			}
			cancel()
		case <-s.stopCh:
			return
		}
	}
}

func (s *Service) itemLoop() {
	defer s.wg.Done()
	for {
		select {
		case job := <-s.itemCh:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if err := s.SyncItem(ctx, job.itemID); err != nil {
				s.logger.Warn("sync item to hindsight failed", "item_id", job.itemID, "err", err)
			}
			cancel()
		case pid := <-s.projCh:
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			if err := s.SyncProjectItems(ctx, pid); err != nil {
				s.logger.Warn("sync project items to hindsight failed", "project_id", pid, "err", err)
			}
			cancel()
		case <-s.stopCh:
			return
		}
	}
}

type pendingAssetRow struct {
	ID                   string
	TakeID               string
	UserID               uuid.UUID
	Timestamp            time.Time
	SourceType           string
	AppName              string
	AppBundle            string
	RawText              string
	PolishedText         string
	CorrectedText        *string
	PersonalMemoryStatus string
	TeamMemoryStatus     string
}

func (r pendingAssetRow) effectiveText() string {
	if r.CorrectedText != nil && strings.TrimSpace(*r.CorrectedText) != "" {
		return strings.TrimSpace(*r.CorrectedText)
	}
	if strings.TrimSpace(r.PolishedText) != "" {
		return strings.TrimSpace(r.PolishedText)
	}
	return strings.TrimSpace(r.RawText)
}

func isTrivialNoise(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return true
	}
	if utf8.RuneCountInString(s) <= 1 {
		return true
	}
	lower := strings.ToLower(s)
	switch lower {
	case "嗯", "啊", "哦", "呃", "哈", "喂", "测试", "test", "ok", "hmm", "uh", "um":
		return true
	}
	return false
}

// ProcessPendingEpisodes groups pending voice_assets by user into time-window episodes
// and ingests personal + desensitive team work signals.
// When forceFlush is true (used in tests), windows are sealed immediately regardless of idle time.
func (s *Service) ProcessPendingEpisodes(ctx context.Context, forceFlush bool) error {
	rows, err := s.pool.Query(ctx, `
		SELECT id, take_id, user_id, timestamp, source_type, app_name, app_bundle,
		       raw_text, polished_text, corrected_text, personal_memory_status, team_memory_status
		FROM voice_assets
		WHERE deleted_at IS NULL
		  AND (personal_memory_status = 'pending' OR team_memory_status = 'pending')
		ORDER BY user_id, timestamp ASC
		LIMIT 500
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	byUser := make(map[uuid.UUID][]pendingAssetRow)
	userOrder := make([]uuid.UUID, 0)
	for rows.Next() {
		var r pendingAssetRow
		if err := rows.Scan(
			&r.ID, &r.TakeID, &r.UserID, &r.Timestamp, &r.SourceType, &r.AppName, &r.AppBundle,
			&r.RawText, &r.PolishedText, &r.CorrectedText, &r.PersonalMemoryStatus, &r.TeamMemoryStatus,
		); err != nil {
			return err
		}
		if _, exists := byUser[r.UserID]; !exists {
			userOrder = append(userOrder, r.UserID)
		}
		byUser[r.UserID] = append(byUser[r.UserID], r)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	now := time.Now().UTC()
	for _, uid := range userOrder {
		episodes := s.groupEpisodes(byUser[uid], now, forceFlush)
		for _, ep := range episodes {
			if err := s.processOneEpisode(ctx, uid, ep); err != nil {
				s.logger.Warn("episode processing failed", "user_id", uid, "count", len(ep), "err", err)
			}
		}
	}
	return nil
}

func (s *Service) groupEpisodes(items []pendingAssetRow, now time.Time, forceFlush bool) [][]pendingAssetRow {
	if len(items) == 0 {
		return nil
	}
	var sealed [][]pendingAssetRow
	var cur []pendingAssetRow
	curChars := 0

	flushCur := func(force bool) {
		if len(cur) == 0 {
			return
		}
		span := cur[len(cur)-1].Timestamp.Sub(cur[0].Timestamp)
		idle := now.Sub(cur[len(cur)-1].Timestamp)
		if force || forceFlush || idle >= s.windowIdle || span >= s.windowMaxSpan || curChars >= 3000 {
			ep := make([]pendingAssetRow, len(cur))
			copy(ep, cur)
			sealed = append(sealed, ep)
			cur = nil
			curChars = 0
		}
	}

	for _, it := range items {
		if len(cur) > 0 {
			gap := it.Timestamp.Sub(cur[len(cur)-1].Timestamp)
			span := it.Timestamp.Sub(cur[0].Timestamp)
			if gap >= s.windowIdle || span >= s.windowMaxSpan || curChars >= 3000 {
				flushCur(true)
			}
		}
		cur = append(cur, it)
		curChars += utf8.RuneCountInString(it.effectiveText())
	}
	flushCur(false)
	return sealed
}

func (s *Service) processOneEpisode(ctx context.Context, userID uuid.UUID, ep []pendingAssetRow) error {
	if len(ep) == 0 {
		return nil
	}
	episodeID := httpx.NewULID()

	// Load user info & current privacy prefs.
	var userDisplay, userEmail string
	_ = s.pool.QueryRow(ctx, `SELECT display_name, email FROM users WHERE id = $1`, userID).Scan(&userDisplay, &userEmail)
	authorLabel := strings.TrimSpace(userDisplay)
	if authorLabel == "" {
		authorLabel = userEmail
	}
	var prefs *assets.MemoryPrefs
	if s.assets != nil {
		prefs, _ = s.assets.GetMemoryPrefs(ctx, userID)
	}

	// 1. Personal track
	personalRows := make([]pendingAssetRow, 0, len(ep))
	personalSkipped := make([]string, 0)
	for _, r := range ep {
		if r.PersonalMemoryStatus != "pending" {
			continue
		}
		if isTrivialNoise(r.effectiveText()) {
			personalSkipped = append(personalSkipped, r.TakeID)
			continue
		}
		personalRows = append(personalRows, r)
	}
	if len(personalSkipped) > 0 {
		_, _ = s.pool.Exec(ctx, `
			UPDATE voice_assets SET personal_memory_status = 'skipped', memory_status = 'indexed', updated_at = now()
			WHERE take_id = ANY($1) AND user_id = $2
		`, personalSkipped, userID)
	}
	if len(personalRows) > 0 && s.Enabled() {
		docID := "ep_user_" + episodeID
		content := formatEpisodeContent(authorLabel, personalRows)
		tags := collectEpisodePersonalTags(personalRows)
		if err := s.client.UpsertDocument(ctx, UserBankID(userID), DocumentItem{
			DocumentID: docID,
			Content:    content,
			Timestamp:  personalRows[0].Timestamp.UTC().Format(time.RFC3339),
			Tags:       tags,
			Metadata: map[string]any{
				"user_id": userID.String(),
				"count":   len(personalRows),
			},
		}); err != nil {
			return fmt.Errorf("upsert personal episode: %w", err)
		}
		ids := make([]string, 0, len(personalRows))
		for _, r := range personalRows {
			ids = append(ids, r.TakeID)
		}
		_, _ = s.pool.Exec(ctx, `
			UPDATE voice_assets
			SET personal_memory_status = 'indexed',
			    personal_doc_id = $3,
			    memory_status = 'indexed',
			    updated_at = now()
			WHERE take_id = ANY($1) AND user_id = $2 AND deleted_at IS NULL
		`, ids, userID, docID)
	}

	// 2. Team track (privacy gate + AI work-signal extraction)
	teamCandidates := make([]pendingAssetRow, 0, len(ep))
	for _, r := range ep {
		if r.TeamMemoryStatus != "pending" {
			continue
		}
		if isTrivialNoise(r.effectiveText()) {
			_, _ = s.pool.Exec(ctx, `
				UPDATE voice_assets SET team_memory_status = 'filtered_non_work', updated_at = now()
				WHERE take_id = $1 AND user_id = $2
			`, r.TakeID, userID)
			continue
		}
		if prefs != nil {
			if !prefs.ShareDictationToTeam {
				_, _ = s.pool.Exec(ctx, `
					UPDATE voice_assets SET team_memory_status = 'excluded', team_exclude_reason = 'setting_off', updated_at = now()
					WHERE take_id = $1 AND user_id = $2
				`, r.TakeID, userID)
				continue
			}
			if r.SourceType == "dictation" && assets.MatchesExcludedApp(prefs.ExcludedApps, r.AppBundle, r.AppName) {
				_, _ = s.pool.Exec(ctx, `
					UPDATE voice_assets SET team_memory_status = 'excluded', team_exclude_reason = 'app_excluded', updated_at = now()
					WHERE take_id = $1 AND user_id = $2
				`, r.TakeID, userID)
				continue
			}
		}
		teamCandidates = append(teamCandidates, r)
	}

	if len(teamCandidates) == 0 {
		return nil
	}

	extracted, err := s.extractWorkSignals(ctx, authorLabel, teamCandidates)
	if err != nil {
		// If provider is not configured, keep pending until configured instead of marking failed permanently.
		if errors.Is(err, proxy.ErrProviderNotConfigured) {
			return nil
		}
		return err
	}

	// Dispatch extracted candidate vocab terms (strictly respecting team eligibility).
	if len(extracted.Vocab) > 0 {
		s.mu.RLock()
		vh := s.vocabHook
		s.mu.RUnlock()
		if vh != nil {
			hasWork := len(extracted.WorkItems) > 0
			vh(ctx, userID, hasWork, extracted.Vocab)
		}
	}

	summaryByTake := make(map[string]string, len(extracted.WorkItems))
	var teamLines []string
	includedTakes := make([]string, 0)
	for _, wi := range extracted.WorkItems {
		sum := strings.TrimSpace(wi.Summary)
		if sum == "" {
			continue
		}
		if wi.TakeID != "" {
			summaryByTake[wi.TakeID] = sum
		}
		teamLines = append(teamLines, fmt.Sprintf("- [%s] %s", authorLabel, sum))
	}

	filteredTakes := make([]string, 0)
	for _, r := range teamCandidates {
		if sum, ok := summaryByTake[r.TakeID]; ok && sum != "" {
			includedTakes = append(includedTakes, r.TakeID)
		} else {
			filteredTakes = append(filteredTakes, r.TakeID)
		}
	}
	if len(filteredTakes) > 0 {
		_, _ = s.pool.Exec(ctx, `
			UPDATE voice_assets SET team_memory_status = 'filtered_non_work', updated_at = now()
			WHERE take_id = ANY($1) AND user_id = $2 AND deleted_at IS NULL
		`, filteredTakes, userID)
	}

	if len(includedTakes) == 0 {
		return nil
	}

	teamDocID := "ep_team_" + episodeID
	if s.Enabled() {
		docContent := fmt.Sprintf("工作动态汇总（成员：%s，时间：%s）：\n%s",
			authorLabel,
			teamCandidates[0].Timestamp.UTC().Format("2006-01-02 15:04 UTC"),
			strings.Join(teamLines, "\n"),
		)
		tags := []string{"visibility:team", "author:" + userID.String(), "source:" + teamCandidates[0].SourceType}
		if err := s.client.UpsertDocument(ctx, TeamBankID, DocumentItem{
			DocumentID: teamDocID,
			Content:    docContent,
			Timestamp:  teamCandidates[0].Timestamp.UTC().Format(time.RFC3339),
			Tags:       tags,
			Metadata: map[string]any{
				"author_id":   userID.String(),
				"author_name": authorLabel,
				"take_ids":    includedTakes,
			},
		}); err != nil {
			return fmt.Errorf("upsert team episode: %w", err)
		}
	} else {
		teamDocID = ""
	}

	for _, takeID := range includedTakes {
		_, _ = s.pool.Exec(ctx, `
			UPDATE voice_assets
			SET team_memory_status = 'included',
			    team_summary = $3,
			    team_doc_id = $4,
			    updated_at = now()
			WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
		`, takeID, userID, summaryByTake[takeID], teamDocID)
	}
	return nil
}

type workSignalResult struct {
	WorkItems []struct {
		TakeID  string `json:"take_id"`
		Summary string `json:"summary"`
	} `json:"work_items"`
	Vocab []VocabCandidate `json:"vocab"`
}

func (s *Service) extractWorkSignals(ctx context.Context, author string, rows []pendingAssetRow) (*workSignalResult, error) {
	if s.proxy == nil {
		return nil, proxy.ErrProviderNotConfigured
	}
	var sb strings.Builder
	for _, r := range rows {
		app := r.AppName
		if app == "" {
			app = r.AppBundle
		}
		fmt.Fprintf(&sb, "- take_id=%s | time=%s | source=%s | app=%s | text=%s\n",
			r.TakeID, r.Timestamp.UTC().Format("15:04:05"), r.SourceType, app, r.effectiveText())
	}
	messages := []map[string]string{
		{
			"role": "system",
			"content": `You are a privacy-first enterprise work signal extractor for Yapper Team Cloud.
Given chronological speech snippets from one team member, return strict JSON:
{"work_items":[{"take_id":"...","summary":"concise objective third-person work fact"}],"vocab":[{"term":"ProperNoun","sounds_like":["misheard"]}]}
Rules:
1. STRICT PRIVACY FILTER: Discard personal chats, family/life matters, complaints, salary/HR, passwords/secrets, and casual small talk. Omit such take_ids from work_items.
2. Only include objective engineering, product, project progress, technical decisions, bug investigation findings, or planned work tasks in work_items. Write concise third-person summaries in the same language as the input.
3. In vocab, extract only domain-specific proper nouns, technical names, service/project names, or acronyms (2-30 chars, max 3 English words, no generic everyday words).
4. Return ONLY valid JSON.`,
		},
		{
			"role":    "user",
			"content": fmt.Sprintf("Member: %s\nSnippets:\n%s", author, sb.String()),
		},
	}

	raw, _, err := s.proxy.SystemChatCompletion(ctx, "", "memory", messages, 1200, true)
	if err != nil {
		return nil, err
	}
	cleaned := stripJSONFence(raw)
	var out workSignalResult
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return &workSignalResult{}, nil
	}
	return &out, nil
}

// RetractOrReindexDoc deletes a Hindsight document if no active voice_assets remain attached to it,
// or re-upserts the remaining entries under the same deterministic document_id.
func (s *Service) RetractOrReindexDoc(ctx context.Context, bankID, docID string) {
	if !s.Enabled() || strings.TrimSpace(bankID) == "" || strings.TrimSpace(docID) == "" {
		return
	}
	if bankID == TeamBankID {
		rows, err := s.pool.Query(ctx, `
			SELECT v.user_id, COALESCE(u.display_name, u.email), v.timestamp, v.source_type, v.team_summary
			FROM voice_assets v
			LEFT JOIN users u ON u.id = v.user_id
			WHERE v.team_doc_id = $1
			  AND v.deleted_at IS NULL
			  AND v.team_memory_status = 'included'
			  AND v.team_summary <> ''
			ORDER BY v.timestamp ASC
		`, docID)
		if err != nil {
			s.logger.Warn("query remaining team doc rows failed", "doc_id", docID, "err", err)
			return
		}
		defer rows.Close()

		var lines []string
		var firstTS time.Time
		var authorID uuid.UUID
		var sourceType string
		for rows.Next() {
			var uid uuid.UUID
			var name, src, summary string
			var ts time.Time
			if err := rows.Scan(&uid, &name, &ts, &src, &summary); err != nil {
				continue
			}
			if firstTS.IsZero() {
				firstTS = ts
				authorID = uid
				sourceType = src
			}
			lines = append(lines, fmt.Sprintf("- [%s] %s", name, summary))
		}
		if len(lines) == 0 {
			if err := s.client.DeleteDocument(ctx, TeamBankID, docID); err != nil {
				s.logger.Warn("delete team hindsight doc failed", "doc_id", docID, "err", err)
			}
			return
		}
		_ = s.client.UpsertDocument(ctx, TeamBankID, DocumentItem{
			DocumentID: docID,
			Content:    "工作动态汇总：\n" + strings.Join(lines, "\n"),
			Timestamp:  firstTS.UTC().Format(time.RFC3339),
			Tags:       []string{"visibility:team", "author:" + authorID.String(), "source:" + sourceType},
		})
		return
	}

	// Personal bank re-index or delete
	rows, err := s.pool.Query(ctx, `
		SELECT id, take_id, user_id, timestamp, source_type, app_name, app_bundle,
		       raw_text, polished_text, corrected_text, personal_memory_status, team_memory_status
		FROM voice_assets
		WHERE personal_doc_id = $1
		  AND deleted_at IS NULL
		  AND personal_memory_status = 'indexed'
		ORDER BY timestamp ASC
	`, docID)
	if err != nil {
		s.logger.Warn("query remaining personal doc rows failed", "doc_id", docID, "err", err)
		return
	}
	defer rows.Close()

	var rem []pendingAssetRow
	for rows.Next() {
		var r pendingAssetRow
		if err := rows.Scan(
			&r.ID, &r.TakeID, &r.UserID, &r.Timestamp, &r.SourceType, &r.AppName, &r.AppBundle,
			&r.RawText, &r.PolishedText, &r.CorrectedText, &r.PersonalMemoryStatus, &r.TeamMemoryStatus,
		); err == nil {
			rem = append(rem, r)
		}
	}
	if len(rem) == 0 {
		if err := s.client.DeleteDocument(ctx, bankID, docID); err != nil {
			s.logger.Warn("delete personal hindsight doc failed", "bank_id", bankID, "doc_id", docID, "err", err)
		}
		return
	}
	_ = s.client.UpsertDocument(ctx, bankID, DocumentItem{
		DocumentID: docID,
		Content:    formatEpisodeContent("", rem),
		Timestamp:  rem[0].Timestamp.UTC().Format(time.RFC3339),
		Tags:       collectEpisodePersonalTags(rem),
	})
}

// SyncItem idempotently synchronizes one collaboration item to its owner's personal bank
// and (when shared via project or direct item share) to team_workspace with deterministic ACL tags.
func (s *Service) SyncItem(ctx context.Context, itemID string) error {
	if !s.Enabled() || strings.TrimSpace(itemID) == "" {
		return nil
	}
	var (
		ownerID    uuid.UUID
		ownerName  string
		projectID  *string
		projName   string
		projVis    string
		itemCode   string
		itemVis    string
		kind       string
		state      string
		title      string
		bodyMD     string
		quote      string
		workBytes  []byte
		updatedAt  time.Time
		deletedAt  *time.Time
	)
	err := s.pool.QueryRow(ctx, `
		SELECT i.owner_id, COALESCE(u.display_name, u.email), i.project_id, COALESCE(p.name, ''), COALESCE(p.visibility, ''),
		       i.item_code, i.visibility, i.kind, i.state, i.title, i.body_md, i.quote, i.work_meta, i.updated_at, i.deleted_at
		FROM items i
		LEFT JOIN users u ON u.id = i.owner_id
		LEFT JOIN projects p ON p.id = i.project_id
		WHERE i.id = $1
	`, itemID).Scan(
		&ownerID, &ownerName, &projectID, &projName, &projVis,
		&itemCode, &itemVis, &kind, &state, &title, &bodyMD, &quote, &workBytes, &updatedAt, &deletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = s.client.DeleteDocument(ctx, TeamBankID, "item_"+itemID)
		return nil
	}
	if err != nil {
		return err
	}

	docID := "item_" + itemID
	if deletedAt != nil || state == "discarded" {
		_ = s.client.DeleteDocument(ctx, UserBankID(ownerID), docID)
		_ = s.client.DeleteDocument(ctx, TeamBankID, docID)
		return nil
	}

	var workSummary string
	if len(workBytes) > 0 && string(workBytes) != "{}" {
		var wm map[string]any
		if json.Unmarshal(workBytes, &wm) == nil && len(wm) > 0 {
			var parts []string
			for _, k := range []string{"claim", "pr", "commit", "note", "agent"} {
				if v, ok := wm[k].(string); ok && strings.TrimSpace(v) != "" {
					parts = append(parts, k+": "+strings.TrimSpace(v))
				}
			}
			workSummary = strings.Join(parts, "; ")
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s] %s (类型: %s, 状态: %s, 负责人: %s", itemCode, title, kind, state, ownerName)
	if projName != "" {
		fmt.Fprintf(&sb, ", 项目: %s", projName)
	}
	sb.WriteString(")\n")
	if strings.TrimSpace(bodyMD) != "" {
		sb.WriteString(strings.TrimSpace(bodyMD) + "\n")
	}
	if strings.TrimSpace(quote) != "" {
		sb.WriteString("摘录: " + strings.TrimSpace(quote) + "\n")
	}
	if workSummary != "" {
		sb.WriteString("交付与修复记录: " + workSummary + "\n")
	}
	content := strings.TrimSpace(sb.String())

	// Personal bank always retains owner's items.
	personalTags := []string{"source:item"}
	if projectID != nil && *projectID != "" {
		personalTags = append(personalTags, "project:"+*projectID)
	}
	if err := s.client.UpsertDocument(ctx, UserBankID(ownerID), DocumentItem{
		DocumentID: docID,
		Content:    content,
		Timestamp:  updatedAt.UTC().Format(time.RFC3339),
		Tags:       personalTags,
		Metadata:   map[string]any{"item_id": itemID, "item_code": itemCode, "state": state},
	}); err != nil {
		return err
	}

	// Team bank retains only projects other members can see (public / invite-only) or explicitly shared items.
	var teamTags []string
	if projectID != nil && *projectID != "" && (projVis == "public" || projVis == "invite_only") {
		teamTags = []string{"project:" + *projectID, "author:" + ownerID.String(), "source:item"}
	} else if itemVis == "shared" {
		teamTags = []string{"item:" + itemID, "author:" + ownerID.String(), "source:item"}
	}
	if len(teamTags) > 0 {
		return s.client.UpsertDocument(ctx, TeamBankID, DocumentItem{
			DocumentID: docID,
			Content:    content,
			Timestamp:  updatedAt.UTC().Format(time.RFC3339),
			Tags:       teamTags,
			Metadata:   map[string]any{"item_id": itemID, "item_code": itemCode, "state": state, "author_id": ownerID.String()},
		})
	}
	// Item is private: ensure it does not linger in team_workspace.
	_ = s.client.DeleteDocument(ctx, TeamBankID, docID)
	return nil
}

// SyncProjectItems re-indexes every item belonging to projectID after project sharing changes.
func (s *Service) SyncProjectItems(ctx context.Context, projectID string) error {
	if !s.Enabled() {
		return nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id FROM items WHERE project_id = $1`, projectID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		if err := s.SyncItem(ctx, id); err != nil {
			s.logger.Warn("sync project item failed", "project_id", projectID, "item_id", id, "err", err)
		}
	}
	return nil
}

// BackfillSharedItems idempotently indexes existing shared items into Hindsight on startup.
func (s *Service) BackfillSharedItems(ctx context.Context) error {
	if !s.Enabled() {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT i.id
		FROM items i
		LEFT JOIN projects p ON p.id = i.project_id
		WHERE i.deleted_at IS NULL AND i.state <> 'discarded'
		  AND (i.visibility = 'shared' OR COALESCE(p.visibility, '') IN ('public', 'invite_only'))
		ORDER BY i.updated_at DESC
		LIMIT 500
	`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		if err := s.SyncItem(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// RecallParams holds arguments for ACL-enforced memory retrieval.
type RecallParams struct {
	Query     string `json:"query"`
	Scope     string `json:"scope"` // "mine" | "team" | "all"
	ProjectID string `json:"project_id,omitempty"`
	Member    string `json:"member,omitempty"`
	StartDate string `json:"start_date,omitempty"`
	EndDate   string `json:"end_date,omitempty"`
	Mode      string `json:"mode"` // "facts" | "reflect"
	Limit     int    `json:"limit"`
}

// RecallResult is returned to MCP callers.
type RecallResult struct {
	Query    string       `json:"query"`
	Scope    string       `json:"scope"`
	Mode     string       `json:"mode"`
	Degraded bool         `json:"degraded,omitempty"`
	Notice   string       `json:"notice,omitempty"`
	Answer   string       `json:"answer,omitempty"`
	Facts    []RecallFact `json:"facts"`
}

// RecallMemory queries personal and/or team Hindsight banks with strict two-level ACL enforcement.
func (s *Service) RecallMemory(ctx context.Context, userID uuid.UUID, p RecallParams) (*RecallResult, error) {
	query := strings.TrimSpace(p.Query)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	scope := strings.ToLower(strings.TrimSpace(p.Scope))
	if scope != "mine" && scope != "team" && scope != "all" {
		scope = "all"
	}
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode != "reflect" {
		mode = "facts"
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	// Enforce project ACL upfront whenever project_id is supplied.
	projectID := strings.TrimSpace(p.ProjectID)
	if projectID != "" && s.collab != nil {
		acc, err := s.collab.ResolveProjectAccess(ctx, userID, projectID)
		if err != nil || !acc.CanRead() {
			return nil, collab.ErrForbidden
		}
	}

	var memberUID *uuid.UUID
	if m := strings.TrimSpace(p.Member); m != "" {
		uid, err := s.resolveMember(ctx, userID, m)
		if err != nil {
			return nil, err
		}
		memberUID = &uid
	}

	startISO, endISO := normalizeDateRange(p.StartDate, p.EndDate)

	// Graceful degradation when Hindsight sidecar is not configured.
	if !s.Enabled() {
		facts, err := s.fallbackRecallPG(ctx, userID, query, scope, projectID, memberUID, limit)
		if err != nil {
			return nil, err
		}
		return &RecallResult{
			Query:    query,
			Scope:    scope,
			Mode:     mode,
			Degraded: true,
			Notice:   "Hindsight memory engine is not configured; returning PostgreSQL fallback results.",
			Facts:    facts,
		}, nil
	}

	var (
		allFacts []RecallFact
		answers  []string
	)

	// 1. Personal bank query
	if scope == "mine" || scope == "all" {
		personalTags := []string{}
		if projectID != "" {
			personalTags = append(personalTags, "project:"+projectID)
		}
		if mode == "reflect" {
			resp, err := s.client.Reflect(ctx, UserBankID(userID), ReflectRequest{
				Query:         query,
				Tags:          personalTags,
				TagsMatch:     "any_strict",
				OccurredStart: startISO,
				OccurredEnd:   endISO,
			})
			if err != nil {
				return nil, err
			}
			if resp.Answer != "" {
				answers = append(answers, "[个人记忆]\n"+resp.Answer)
			}
			allFacts = append(allFacts, resp.BasedOn...)
		} else {
			resp, err := s.client.Recall(ctx, UserBankID(userID), RecallRequest{
				Query:         query,
				Tags:          personalTags,
				TagsMatch:     "any_strict",
				OccurredStart: startISO,
				OccurredEnd:   endISO,
				Limit:         limit,
			})
			if err != nil {
				return nil, err
			}
			allFacts = append(allFacts, resp.Results...)
		}
	}

	// 2. Team bank query with strict ACL tag set
	if scope == "team" || scope == "all" {
		teamTags, err := s.buildTeamACLTags(ctx, userID, projectID)
		if err != nil {
			return nil, err
		}
		if mode == "reflect" {
			resp, err := s.client.Reflect(ctx, TeamBankID, ReflectRequest{
				Query:         query,
				Tags:          teamTags,
				TagsMatch:     "any_strict",
				OccurredStart: startISO,
				OccurredEnd:   endISO,
			})
			if err != nil {
				return nil, err
			}
			if resp.Answer != "" {
				answers = append(answers, "[团队记忆]\n"+resp.Answer)
			}
			allFacts = append(allFacts, filterFactsByMember(resp.BasedOn, memberUID)...)
		} else {
			resp, err := s.client.Recall(ctx, TeamBankID, RecallRequest{
				Query:         query,
				Tags:          teamTags,
				TagsMatch:     "any_strict",
				OccurredStart: startISO,
				OccurredEnd:   endISO,
				Limit:         limit,
			})
			if err != nil {
				return nil, err
			}
			allFacts = append(allFacts, filterFactsByMember(resp.Results, memberUID)...)
		}
	}

	// Deduplicate by (document_id, text) and enforce limit.
	dedup := make([]RecallFact, 0, len(allFacts))
	seen := make(map[string]struct{}, len(allFacts))
	for _, f := range allFacts {
		key := f.DocumentID + "|" + f.Text
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		dedup = append(dedup, f)
	}
	sort.SliceStable(dedup, func(i, j int) bool {
		if dedup[i].Score != dedup[j].Score {
			return dedup[i].Score > dedup[j].Score
		}
		return dedup[i].OccurredAt > dedup[j].OccurredAt
	})
	if len(dedup) > limit {
		dedup = dedup[:limit]
	}

	return &RecallResult{
		Query:  query,
		Scope:  scope,
		Mode:   mode,
		Answer: strings.Join(answers, "\n\n"),
		Facts:  dedup,
	}, nil
}

func (s *Service) buildTeamACLTags(ctx context.Context, userID uuid.UUID, projectID string) ([]string, error) {
	if projectID != "" {
		return []string{"project:" + projectID}, nil
	}
	tags := []string{"visibility:team"}
	if s.collab != nil {
		pids, err := s.collab.ListAccessibleProjectIDs(ctx, userID)
		if err != nil {
			return nil, err
		}
		for _, pid := range pids {
			tags = append(tags, "project:"+pid)
		}
		iids, err := s.collab.ListDirectlySharedItemIDs(ctx, userID)
		if err != nil {
			return nil, err
		}
		for _, iid := range iids {
			tags = append(tags, "item:"+iid)
		}
	}
	return tags, nil
}

func filterFactsByMember(facts []RecallFact, memberUID *uuid.UUID) []RecallFact {
	if memberUID == nil {
		return facts
	}
	targetTag := "author:" + memberUID.String()
	out := make([]RecallFact, 0, len(facts))
	for _, f := range facts {
		matched := false
		for _, t := range f.Tags {
			if t == targetTag {
				matched = true
				break
			}
		}
		if !matched && f.Metadata != nil {
			if aid, ok := f.Metadata["author_id"].(string); ok && aid == memberUID.String() {
				matched = true
			}
		}
		if matched {
			out = append(out, f)
		}
	}
	return out
}

func (s *Service) resolveMember(ctx context.Context, self uuid.UUID, member string) (uuid.UUID, error) {
	m := strings.TrimSpace(member)
	if strings.EqualFold(m, "me") {
		return self, nil
	}
	if uid, err := uuid.Parse(m); err == nil {
		return uid, nil
	}
	var uid uuid.UUID
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM users
		WHERE lower(email) = lower($1) OR lower(display_name) = lower($1)
		LIMIT 1
	`, m).Scan(&uid)
	if err != nil {
		return uuid.Nil, fmt.Errorf("member %q not found", m)
	}
	return uid, nil
}

func (s *Service) fallbackRecallPG(ctx context.Context, userID uuid.UUID, query, scope, projectID string, memberUID *uuid.UUID, limit int) ([]RecallFact, error) {
	pattern := "%" + query + "%"
	out := make([]RecallFact, 0, limit)
	if scope == "mine" || scope == "all" {
		rows, err := s.pool.Query(ctx, `
			SELECT take_id, timestamp, COALESCE(NULLIF(corrected_text, ''), NULLIF(polished_text, ''), raw_text), source_type
			FROM voice_assets
			WHERE user_id = $1 AND deleted_at IS NULL
			  AND (raw_text ILIKE $2 OR polished_text ILIKE $2 OR COALESCE(corrected_text, '') ILIKE $2)
			ORDER BY timestamp DESC LIMIT $3
		`, userID, pattern, limit)
		if err == nil {
			for rows.Next() {
				var takeID, txt, src string
				var ts time.Time
				if rows.Scan(&takeID, &ts, &txt, &src) == nil && strings.TrimSpace(txt) != "" {
					out = append(out, RecallFact{
						DocumentID: "take_" + takeID,
						Text:       txt,
						Type:       src,
						OccurredAt: ts.UTC().Format(time.RFC3339),
						Bank:       UserBankID(userID),
					})
				}
			}
			rows.Close()
		}
	}
	if scope == "team" || scope == "all" {
		args := []any{pattern, limit}
		memberCond := ""
		if memberUID != nil {
			args = append(args, *memberUID)
			memberCond = fmt.Sprintf(" AND v.user_id = $%d", len(args))
		}
		if projectID == "" {
			rows, err := s.pool.Query(ctx, `
				SELECT v.take_id, v.timestamp, v.team_summary, COALESCE(u.display_name, u.email)
				FROM voice_assets v
				LEFT JOIN users u ON u.id = v.user_id
				WHERE v.deleted_at IS NULL AND v.team_memory_status = 'included'
				  AND v.team_summary ILIKE $1`+memberCond+`
				ORDER BY v.timestamp DESC LIMIT $2
			`, args...)
			if err == nil {
				for rows.Next() {
					var takeID, summary, author string
					var ts time.Time
					if rows.Scan(&takeID, &ts, &summary, &author) == nil && strings.TrimSpace(summary) != "" {
						out = append(out, RecallFact{
							DocumentID: "take_" + takeID,
							Text:       fmt.Sprintf("[%s] %s", author, summary),
							Type:       "team_summary",
							OccurredAt: ts.UTC().Format(time.RFC3339),
							Bank:       TeamBankID,
						})
					}
				}
				rows.Close()
			}
		}
		if s.collab != nil {
			items, err := s.collab.ListItems(ctx, userID, collab.ListItemsQuery{
				Scope:     "all",
				ProjectID: projectID,
				Query:     query,
				Limit:     limit,
			})
			if err == nil {
				for _, it := range items {
					if memberUID != nil && it.OwnerID != *memberUID {
						continue
					}
					out = append(out, RecallFact{
						DocumentID: "item_" + it.ID,
						Text:       fmt.Sprintf("[%s] %s: %s", it.ItemCode, it.Title, strings.TrimSpace(it.BodyMD)),
						Type:       "item",
						OccurredAt: it.UpdatedAt.UTC().Format(time.RFC3339),
						Bank:       TeamBankID,
					})
				}
			}
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SaveNoteParams holds input for save_memory_note MCP tool.
type SaveNoteParams struct {
	Content   string `json:"content"`
	Scope     string `json:"scope"` // "mine" | "project"
	ProjectID string `json:"project_id,omitempty"`
	Title     string `json:"title,omitempty"`
}

// SaveMemoryNote writes a curated note to either the caller's personal bank or a writable shared project in team_workspace.
func (s *Service) SaveMemoryNote(ctx context.Context, userID uuid.UUID, p SaveNoteParams) (map[string]any, error) {
	content := strings.TrimSpace(p.Content)
	if content == "" {
		return nil, fmt.Errorf("content is required")
	}
	scope := strings.ToLower(strings.TrimSpace(p.Scope))
	if scope == "" {
		scope = "mine"
	}
	if scope != "mine" && scope != "project" {
		return nil, fmt.Errorf("scope must be mine or project")
	}

	bankID := UserBankID(userID)
	tags := []string{"source:note"}
	projectID := strings.TrimSpace(p.ProjectID)
	if scope == "project" {
		if projectID == "" {
			return nil, fmt.Errorf("project_id is required when scope=project")
		}
		if s.collab != nil {
			acc, err := s.collab.ResolveProjectAccess(ctx, userID, projectID)
			if err != nil || !acc.CanWrite() {
				return nil, collab.ErrForbidden
			}
		}
		bankID = TeamBankID
		tags = []string{"project:" + projectID, "author:" + userID.String(), "source:note"}
	}

	docID := "note_" + httpx.NewULID()
	fullText := content
	if t := strings.TrimSpace(p.Title); t != "" {
		fullText = t + "\n\n" + content
	}
	if !s.Enabled() {
		return map[string]any{
			"ok":          false,
			"degraded":    true,
			"document_id": docID,
			"message":     "Hindsight memory engine is not configured on server.",
		}, nil
	}
	if err := s.client.UpsertDocument(ctx, bankID, DocumentItem{
		DocumentID: docID,
		Content:    fullText,
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Tags:       tags,
		Metadata: map[string]any{
			"author_id":  userID.String(),
			"project_id": projectID,
			"title":      strings.TrimSpace(p.Title),
		},
	}); err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":          true,
		"bank_id":     bankID,
		"document_id": docID,
		"tags":        tags,
	}, nil
}

func formatEpisodeContent(author string, rows []pendingAssetRow) string {
	var sb strings.Builder
	if author != "" {
		fmt.Fprintf(&sb, "说话人：%s\n", author)
	}
	for _, r := range rows {
		app := r.AppName
		if app == "" {
			app = r.AppBundle
		}
		if app != "" {
			fmt.Fprintf(&sb, "[%s | %s | %s] %s\n", r.Timestamp.UTC().Format("2006-01-02 15:04:05"), r.SourceType, app, r.effectiveText())
		} else {
			fmt.Fprintf(&sb, "[%s | %s] %s\n", r.Timestamp.UTC().Format("2006-01-02 15:04:05"), r.SourceType, r.effectiveText())
		}
	}
	return strings.TrimSpace(sb.String())
}

func collectEpisodePersonalTags(rows []pendingAssetRow) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, 2)
	for _, r := range rows {
		tag := "source:" + r.SourceType
		if _, ok := seen[tag]; !ok {
			seen[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	return out
}

func normalizeDateRange(startDate, endDate string) (string, string) {
	parseOne := func(raw string, endOfDay bool) string {
		s := strings.TrimSpace(raw)
		if s == "" {
			return ""
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC().Format(time.RFC3339)
		}
		if t, err := time.Parse("2006-01-02", s); err == nil {
			if endOfDay {
				t = t.Add(24*time.Hour - time.Second)
			}
			return t.UTC().Format(time.RFC3339)
		}
		return ""
	}
	return parseOne(startDate, false), parseOne(endDate, true)
}

func stripJSONFence(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "```") {
		if idx := strings.Index(t, "\n"); idx >= 0 {
			t = t[idx+1:]
		}
		t = strings.TrimSuffix(strings.TrimSpace(t), "```")
	}
	return strings.TrimSpace(t)
}

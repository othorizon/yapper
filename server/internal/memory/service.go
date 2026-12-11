package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

// ProjectBankID returns the Hindsight memory bank ID for one project.
// There is no team-wide bank: shared memory always belongs to a project (ADR 0001).
func ProjectBankID(projectID string) string {
	return "project_" + projectID
}

// SharedItemsBankID is the one bank holding directly shared items outside public
// projects; recall reaches a document there only through its item:<id> tag.
const SharedItemsBankID = "shared_items"

// UserBankID returns the isolated Hindsight memory bank ID for a single user.
func UserBankID(userID uuid.UUID) string {
	return "user_" + userID.String()
}

// VocabCandidate is a domain term extracted during episode processing.
type VocabCandidate struct {
	Term       string   `json:"term"`
	SoundsLike []string `json:"sounds_like,omitempty"`
}

// CandidateVocabHook receives candidate domain terms extracted from a member's
// dictations. projectID is the project whose kept work content the terms came
// from, or "" when they came from anything else (unassigned dictations, snippets
// the work filter left out); only the former may feed team vocabulary, and only
// when that project is public.
type CandidateVocabHook func(ctx context.Context, userID uuid.UUID, projectID string, terms []VocabCandidate)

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
	purgeCh  chan string
	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

type itemSyncJob struct {
	itemID string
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
		purgeCh:       make(chan string, 64),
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

// EnqueueItemSync schedules an asynchronous Hindsight sync for one item: its owner's
// bank, its project's bank and shared_items. The bank of a project the item moved
// out of is cleared by the scheduler from the recorded move_out event.
func (s *Service) EnqueueItemSync(itemID string, deleted bool) {
	if !s.Enabled() || strings.TrimSpace(itemID) == "" {
		return
	}
	job := itemSyncJob{itemID: itemID}
	select {
	case s.itemCh <- job:
	default:
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_ = s.runItemSync(ctx, job)
		}()
	}
}

func (s *Service) runItemSync(ctx context.Context, job itemSyncJob) error {
	return s.SyncItem(ctx, job.itemID)
}

// FlushItemSyncs runs every queued item and project sync now and returns once the
// queues are empty. The background worker does the same one job at a time; this is
// for callers (tests, one-off tools) that run without it.
func (s *Service) FlushItemSyncs(ctx context.Context) error {
	var errs []error
	for {
		select {
		case job := <-s.itemCh:
			if err := s.runItemSync(ctx, job); err != nil {
				errs = append(errs, fmt.Errorf("item %s: %w", job.itemID, err))
			}
		case pid := <-s.projCh:
			if err := s.SyncProjectItems(ctx, pid); err != nil {
				errs = append(errs, fmt.Errorf("project %s: %w", pid, err))
			}
		case pid := <-s.purgeCh:
			if err := s.PurgeProject(ctx, pid); err != nil {
				errs = append(errs, fmt.Errorf("purge project %s: %w", pid, err))
			}
		default:
			return errors.Join(errs...)
		}
	}
}

// EnqueueProjectSync schedules SyncProjectItems after who can see a project changed.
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

// EnqueueProjectPurge schedules PurgeProject for a project that was just deleted.
// If it fails (Hindsight down), PurgeDeletedProjects retries it on the next round.
func (s *Service) EnqueueProjectPurge(projectID string) {
	if !s.Enabled() || strings.TrimSpace(projectID) == "" {
		return
	}
	select {
	case s.purgeCh <- projectID:
	default:
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := s.PurgeProject(ctx, projectID); err != nil {
				s.logger.Warn("purge deleted project's memory failed; the next round retries", "project_id", projectID, "err", err)
			}
		}()
	}
}

// PurgeProject removes a deleted project's memory from Hindsight: it clears the
// overview mental model, then deletes project_{pid}, or, when the Sidecar can't
// delete banks, every document in it one by one. projects.memory_purged_at records
// that it is done. A project that isn't deleted is never touched.
func (s *Service) PurgeProject(ctx context.Context, projectID string) error {
	if !s.Enabled() {
		return nil
	}
	var pending bool
	err := s.pool.QueryRow(ctx, `
		SELECT deleted_at IS NOT NULL AND memory_purged_at IS NULL FROM projects WHERE id = $1
	`, projectID).Scan(&pending)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !pending) {
		return nil
	}
	if err != nil {
		return err
	}
	bank := ProjectBankID(projectID)
	if err := s.client.ClearMentalModel(ctx, bank, "overview"); err != nil {
		return fmt.Errorf("clear overview: %w", err)
	}
	if err := s.client.DeleteBank(ctx, bank); err != nil {
		if !errors.Is(err, ErrBankDeleteUnsupported) {
			return fmt.Errorf("delete bank: %w", err)
		}
		if err := s.deleteAllDocuments(ctx, bank); err != nil {
			return fmt.Errorf("delete bank documents: %w", err)
		}
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE projects SET memory_purged_at = now() WHERE id = $1 AND deleted_at IS NOT NULL AND memory_purged_at IS NULL
	`, projectID)
	return err
}

// deleteAllDocuments empties bankID one document at a time (the fallback when
// the Sidecar can't delete a bank). Each pass lists from the start, since what was
// deleted drops out of the listing.
func (s *Service) deleteAllDocuments(ctx context.Context, bankID string) error {
	const page, maxPasses = 500, 200
	for pass := 0; pass < maxPasses; pass++ {
		ids, _, err := s.client.ListDocumentIDs(ctx, bankID, page, 0)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		for _, id := range ids {
			if err := s.client.DeleteDocument(ctx, bankID, id); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("%s still has documents after %d passes", bankID, maxPasses)
}

// PurgeDeletedProjects purges every deleted project whose memory isn't purged yet
// (Hindsight was down when it was deleted). The scheduler runs it every round.
func (s *Service) PurgeDeletedProjects(ctx context.Context) error {
	if !s.Enabled() {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM projects WHERE deleted_at IS NOT NULL AND memory_purged_at IS NULL ORDER BY deleted_at LIMIT 50
	`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := s.PurgeProject(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("purge project %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) episodeLoop() {
	defer s.wg.Done()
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
			if err := s.runItemSync(ctx, job); err != nil {
				s.logger.Warn("sync item to hindsight failed", "item_id", job.itemID, "err", err)
			}
			cancel()
		case pid := <-s.projCh:
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			if err := s.SyncProjectItems(ctx, pid); err != nil {
				s.logger.Warn("sync project items to hindsight failed", "project_id", pid, "err", err)
			}
			cancel()
		case pid := <-s.purgeCh:
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			if err := s.PurgeProject(ctx, pid); err != nil {
				s.logger.Warn("purge deleted project's memory failed; the next round retries", "project_id", pid, "err", err)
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
	ProjectID            *string
	ProjectMemoryStatus  string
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

// ProcessPendingEpisodes ingests pending dictations on two independent tracks:
// the personal track cuts episodes per member and writes the full text to the
// member's own bank; the project track cuts episodes per (member, project) and
// writes only the work filter's output to that project's bank. Unassigned takes
// only ever take the personal track.
// When forceFlush is true (used in tests), windows are sealed immediately regardless of idle time.
func (s *Service) ProcessPendingEpisodes(ctx context.Context, forceFlush bool) error {
	rows, err := s.pool.Query(ctx, `
		SELECT id, take_id, user_id, timestamp, source_type, app_name, app_bundle,
		       raw_text, polished_text, corrected_text, personal_memory_status, project_id, project_memory_status
		FROM voice_assets
		WHERE deleted_at IS NULL
		  AND (personal_memory_status = 'pending'
		       OR (project_id IS NOT NULL AND project_memory_status = 'pending'))
		ORDER BY user_id, timestamp ASC
		LIMIT 500
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type projectTrack struct {
		userID    uuid.UUID
		projectID string
	}
	personal := make(map[uuid.UUID][]pendingAssetRow)
	userOrder := make([]uuid.UUID, 0)
	project := make(map[projectTrack][]pendingAssetRow)
	trackOrder := make([]projectTrack, 0)
	for rows.Next() {
		var r pendingAssetRow
		if err := rows.Scan(
			&r.ID, &r.TakeID, &r.UserID, &r.Timestamp, &r.SourceType, &r.AppName, &r.AppBundle,
			&r.RawText, &r.PolishedText, &r.CorrectedText, &r.PersonalMemoryStatus, &r.ProjectID, &r.ProjectMemoryStatus,
		); err != nil {
			return err
		}
		if r.PersonalMemoryStatus == "pending" {
			if _, exists := personal[r.UserID]; !exists {
				userOrder = append(userOrder, r.UserID)
			}
			personal[r.UserID] = append(personal[r.UserID], r)
		}
		if r.ProjectID != nil && *r.ProjectID != "" && r.ProjectMemoryStatus == "pending" {
			k := projectTrack{userID: r.UserID, projectID: *r.ProjectID}
			if _, exists := project[k]; !exists {
				trackOrder = append(trackOrder, k)
			}
			project[k] = append(project[k], r)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	now := time.Now().UTC()
	authors := make(map[uuid.UUID]string)
	author := func(uid uuid.UUID) string {
		if name, ok := authors[uid]; ok {
			return name
		}
		var display, email string
		_ = s.pool.QueryRow(ctx, `SELECT display_name, email FROM users WHERE id = $1`, uid).Scan(&display, &email)
		name := strings.TrimSpace(display)
		if name == "" {
			name = email
		}
		authors[uid] = name
		return name
	}
	for _, uid := range userOrder {
		for _, ep := range s.groupEpisodes(personal[uid], now, forceFlush) {
			if err := s.processPersonalEpisode(ctx, uid, author(uid), ep); err != nil {
				s.logger.Warn("personal episode failed", "user_id", uid, "count", len(ep), "err", err)
			}
		}
	}
	for _, k := range trackOrder {
		for _, ep := range s.groupEpisodes(project[k], now, forceFlush) {
			if err := s.processProjectEpisode(ctx, k.userID, author(k.userID), k.projectID, ep); err != nil {
				s.logger.Warn("project episode failed", "user_id", k.userID, "project_id", k.projectID, "count", len(ep), "err", err)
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

// processPersonalEpisode writes one member episode, full text, to the member's own bank.
func (s *Service) processPersonalEpisode(ctx context.Context, userID uuid.UUID, authorLabel string, ep []pendingAssetRow) error {
	personalRows := make([]pendingAssetRow, 0, len(ep))
	personalSkipped := make([]string, 0)
	for _, r := range ep {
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
	if len(personalRows) == 0 || !s.Enabled() {
		return nil
	}
	docID := "ep_user_" + httpx.NewULID()
	if err := s.client.UpsertDocument(ctx, UserBankID(userID), DocumentItem{
		DocumentID: docID,
		Content:    formatEpisodeContent(authorLabel, personalRows),
		Timestamp:  personalRows[0].Timestamp.UTC().Format(time.RFC3339),
		Tags:       collectEpisodePersonalTags(personalRows),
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

	// Personal vocabulary learns from all of a member's dictations. Takes filed in a
	// project get their terms from the project filter; unassigned takes get a
	// vocabulary-only pass here, once, after the episode is indexed.
	unassigned := make([]pendingAssetRow, 0, len(personalRows))
	for _, r := range personalRows {
		if r.ProjectID == nil || *r.ProjectID == "" {
			unassigned = append(unassigned, r)
		}
	}
	if len(unassigned) > 0 {
		terms, err := s.extractPersonalVocab(ctx, unassigned)
		if err != nil && !errors.Is(err, proxy.ErrProviderNotConfigured) {
			s.logger.Warn("personal vocab extraction failed", "user_id", userID, "err", err)
		}
		s.dispatchVocab(ctx, userID, "", terms)
	}
	return nil
}

// extractPersonalVocab asks the model for domain terms only (no work filtering),
// for dictations that feed nothing but the speaker's own vocabulary.
func (s *Service) extractPersonalVocab(ctx context.Context, rows []pendingAssetRow) ([]VocabCandidate, error) {
	if s.proxy == nil {
		return nil, proxy.ErrProviderNotConfigured
	}
	var sb strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&sb, "- take_id=%s | text=%s\n", r.TakeID, r.effectiveText())
	}
	messages := []map[string]string{
		{
			"role": "system",
			"content": `You build one person's speech-recognition vocabulary in Yapper from their dictations.
Return strict JSON: {"vocab":[{"term":"ProperNoun","sounds_like":["misheard"]}]}
Rules:
1. Extract only domain-specific proper nouns, technical names, product, service or project names, or acronyms (2-30 chars, max 3 English words, no generic everyday words).
2. sounds_like lists how speech recognition may have misheard the term, if the text suggests it; otherwise leave it empty.
3. Return an empty list when there is nothing worth adding. Return ONLY valid JSON.`,
		},
		{"role": "user", "content": "Dictations:\n" + sb.String()},
	}
	raw, _, err := s.proxy.SystemChatCompletion(ctx, "", "vocab", messages, 600, true)
	if err != nil {
		return nil, err
	}
	var out struct {
		Vocab []VocabCandidate `json:"vocab"`
	}
	if err := json.Unmarshal([]byte(stripJSONFence(raw)), &out); err != nil {
		return nil, nil
	}
	return out.Vocab, nil
}

// processProjectEpisode filters one (member, project) episode and writes the kept
// work content to the project bank.
func (s *Service) processProjectEpisode(ctx context.Context, userID uuid.UUID, authorLabel, projectID string, ep []pendingAssetRow) error {
	candidates := make([]pendingAssetRow, 0, len(ep))
	noise := make([]string, 0)
	for _, r := range ep {
		if isTrivialNoise(r.effectiveText()) {
			noise = append(noise, r.TakeID)
			continue
		}
		candidates = append(candidates, r)
	}
	if len(noise) > 0 {
		_, _ = s.pool.Exec(ctx, `
			UPDATE voice_assets SET project_memory_status = 'filtered_non_work', updated_at = now()
			WHERE take_id = ANY($1) AND user_id = $2 AND deleted_at IS NULL
			  AND project_id = $3 AND project_memory_status = 'pending'
		`, noise, userID, projectID)
	}
	if len(candidates) == 0 {
		return nil
	}
	extracted, err := s.extractWorkSignals(ctx, authorLabel, candidates)
	if err != nil {
		// If provider is not configured, keep pending until configured instead of marking failed permanently.
		if errors.Is(err, proxy.ErrProviderNotConfigured) {
			return nil
		}
		return err
	}

	summaryByTake := make(map[string]string, len(extracted.WorkItems))
	var lines []string
	for _, wi := range extracted.WorkItems {
		sum := strings.TrimSpace(wi.Summary)
		if sum == "" {
			continue
		}
		if wi.TakeID != "" {
			summaryByTake[wi.TakeID] = sum
		}
		lines = append(lines, fmt.Sprintf("- [%s] %s", authorLabel, sum))
	}

	includedTakes := make([]string, 0)
	filteredTakes := make([]string, 0)
	for _, r := range candidates {
		if sum, ok := summaryByTake[r.TakeID]; ok && sum != "" {
			includedTakes = append(includedTakes, r.TakeID)
		} else {
			filteredTakes = append(filteredTakes, r.TakeID)
		}
	}
	if len(filteredTakes) > 0 {
		_, _ = s.pool.Exec(ctx, `
			UPDATE voice_assets SET project_memory_status = 'filtered_non_work', updated_at = now()
			WHERE take_id = ANY($1) AND user_id = $2 AND deleted_at IS NULL
			  AND project_id = $3 AND project_memory_status = 'pending'
		`, filteredTakes, userID, projectID)
	}

	// Every term goes to the member's personal vocabulary; only terms said in a
	// snippet the filter kept are attributed to the project (team candidates).
	keptText := make([]string, 0, len(includedTakes))
	for _, r := range candidates {
		if _, ok := summaryByTake[r.TakeID]; ok {
			keptText = append(keptText, r.effectiveText())
		}
	}
	live, err := s.isProjectLive(ctx, projectID)
	if err != nil {
		return err
	}
	fromWork, fromRest := splitVocabByText(extracted.Vocab, strings.Join(keptText, "\n"))
	if live {
		s.dispatchVocab(ctx, userID, projectID, fromWork)
	}
	s.dispatchVocab(ctx, userID, "", fromRest)
	if !live || len(includedTakes) == 0 {
		return nil
	}

	docID := "ep_proj_" + httpx.NewULID()
	if s.Enabled() {
		live, err = s.isProjectLive(ctx, projectID)
		if err != nil {
			return err
		}
		if !live {
			return nil
		}
		docContent := fmt.Sprintf("工作动态（成员：%s，时间：%s）：\n%s",
			authorLabel,
			candidates[0].Timestamp.UTC().Format("2006-01-02 15:04 UTC"),
			strings.Join(lines, "\n"),
		)
		if err := s.client.UpsertDocument(ctx, ProjectBankID(projectID), DocumentItem{
			DocumentID: docID,
			Content:    docContent,
			Timestamp:  candidates[0].Timestamp.UTC().Format(time.RFC3339),
			Tags:       []string{"project:" + projectID, "author:" + userID.String(), "source:" + candidates[0].SourceType},
			Metadata: map[string]any{
				"author_id":   userID.String(),
				"author_name": authorLabel,
				"take_ids":    includedTakes,
			},
		}); err != nil {
			return fmt.Errorf("upsert project episode: %w", err)
		}
	} else {
		docID = ""
	}

	// A take moved or deleted while the filter ran keeps its new state; the
	// episode document is then rebuilt from the takes that are still here.
	stale := false
	for _, takeID := range includedTakes {
		tag, err := s.pool.Exec(ctx, `
			UPDATE voice_assets
			SET project_memory_status = 'included',
			    project_summary = $3,
			    project_doc_id = $4,
			    updated_at = now()
			WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
			  AND project_id = $5 AND project_memory_status = 'pending'
		`, takeID, userID, summaryByTake[takeID], docID, projectID)
		if err == nil && tag.RowsAffected() == 0 {
			stale = true
		}
	}
	if stale && docID != "" {
		return s.ReindexDoc(ctx, ProjectBankID(projectID), docID)
	}
	return nil
}

// isProjectLive reports whether projectID exists and has not been soft-deleted.
func (s *Service) isProjectLive(ctx context.Context, projectID string) (bool, error) {
	if strings.TrimSpace(projectID) == "" {
		return false, nil
	}
	var live bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL)
	`, projectID).Scan(&live)
	return live, err
}

// dispatchVocab hands candidate terms to the vocab hook, if one is attached.
// When projectID is non-empty, terms are skipped if the project has been deleted.
func (s *Service) dispatchVocab(ctx context.Context, userID uuid.UUID, projectID string, terms []VocabCandidate) {
	if len(terms) == 0 {
		return
	}
	if strings.TrimSpace(projectID) != "" {
		if live, err := s.isProjectLive(ctx, projectID); err != nil || !live {
			return
		}
	}
	s.mu.RLock()
	vh := s.vocabHook
	s.mu.RUnlock()
	if vh != nil {
		vh(ctx, userID, projectID, terms)
	}
}

// splitVocabByText separates the terms that occur in text (case-insensitive) from the rest.
func splitVocabByText(terms []VocabCandidate, text string) (in, out []VocabCandidate) {
	lower := strings.ToLower(text)
	for _, t := range terms {
		term := strings.ToLower(strings.TrimSpace(t.Term))
		if term != "" && strings.Contains(lower, term) {
			in = append(in, t)
		} else {
			out = append(out, t)
		}
	}
	return in, out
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
			"content": `You filter one team member's dictations before they enter a project's shared memory in Yapper Team Cloud.
The member filed these snippets into a project; teammates will read what you keep (in daily reports and project memory), never the original text.
Return strict JSON:
{"work_items":[{"take_id":"...","summary":"the work content of this snippet"}],"vocab":[{"term":"ProperNoun","sounds_like":["misheard"]}]}
Rules:
1. PRIVACY FILTER: leave out snippets that are clearly personal chat, family or life matters, venting, salary or HR matters, or passwords, keys and other secrets. Omit their take_ids from work_items. Inside a work snippet, drop such details and keep the rest.
2. KEEP THE WORK CONTEXT: do not compress a work snippet into a headline. Keep item codes such as [PROJ-12], ticket, PR, commit, branch and module names, the symptom or finding, who or what it responds to, and any decision or conclusion. Only remove filler words and false starts. Write in the third person and in the same language as the snippet.
3. Do not add causes, conclusions or plans the snippet does not state.
4. In vocab, extract only domain-specific proper nouns, technical names, service/project names, or acronyms (2-30 chars, max 3 English words, no generic everyday words).
5. Return ONLY valid JSON.`,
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
// or re-upserts the remaining entries under the same deterministic document_id. Failures are logged.
func (s *Service) RetractOrReindexDoc(ctx context.Context, bankID, docID string) {
	if err := s.ReindexDoc(ctx, bankID, docID); err != nil {
		s.logger.Warn("retract or reindex hindsight doc failed", "bank_id", bankID, "doc_id", docID, "err", err)
	}
}

// ReindexDoc rebuilds one episode document of bankID (a project_<pid> or
// user_<uid> bank) from the takes still attached to it, or deletes it when none
// are left.
func (s *Service) ReindexDoc(ctx context.Context, bankID, docID string) error {
	if !s.Enabled() || strings.TrimSpace(bankID) == "" || strings.TrimSpace(docID) == "" {
		return nil
	}
	if strings.HasPrefix(bankID, "project_") {
		projectID := strings.TrimPrefix(bankID, "project_")
		rows, err := s.pool.Query(ctx, `
			SELECT v.user_id, COALESCE(u.display_name, u.email), v.timestamp, v.source_type, v.project_summary
			FROM voice_assets v
			LEFT JOIN users u ON u.id = v.user_id
			WHERE v.project_doc_id = $1
			  AND v.project_id = $2
			  AND v.deleted_at IS NULL
			  AND v.project_memory_status = 'included'
			  AND v.project_summary <> ''
			ORDER BY v.timestamp ASC
		`, docID, projectID)
		if err != nil {
			return fmt.Errorf("query remaining project doc rows: %w", err)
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
		if err := rows.Err(); err != nil {
			return err
		}
		if len(lines) == 0 {
			return s.client.DeleteDocument(ctx, bankID, docID)
		}
		live, err := s.isProjectLive(ctx, projectID)
		if err != nil {
			return err
		}
		if !live {
			return nil
		}
		return s.client.UpsertDocument(ctx, bankID, DocumentItem{
			DocumentID: docID,
			Content:    "工作动态：\n" + strings.Join(lines, "\n"),
			Timestamp:  firstTS.UTC().Format(time.RFC3339),
			Tags:       []string{"project:" + projectID, "author:" + authorID.String(), "source:" + sourceType},
		})
	}

	// Personal bank re-index or delete
	rows, err := s.pool.Query(ctx, `
		SELECT id, take_id, user_id, timestamp, source_type, app_name, app_bundle,
		       raw_text, polished_text, corrected_text, personal_memory_status, project_id, project_memory_status
		FROM voice_assets
		WHERE personal_doc_id = $1
		  AND deleted_at IS NULL
		  AND personal_memory_status = 'indexed'
		ORDER BY timestamp ASC
	`, docID)
	if err != nil {
		return fmt.Errorf("query remaining personal doc rows: %w", err)
	}
	defer rows.Close()

	var rem []pendingAssetRow
	for rows.Next() {
		var r pendingAssetRow
		if err := rows.Scan(
			&r.ID, &r.TakeID, &r.UserID, &r.Timestamp, &r.SourceType, &r.AppName, &r.AppBundle,
			&r.RawText, &r.PolishedText, &r.CorrectedText, &r.PersonalMemoryStatus, &r.ProjectID, &r.ProjectMemoryStatus,
		); err == nil {
			rem = append(rem, r)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(rem) == 0 {
		return s.client.DeleteDocument(ctx, bankID, docID)
	}
	return s.client.UpsertDocument(ctx, bankID, DocumentItem{
		DocumentID: docID,
		Content:    formatEpisodeContent("", rem),
		Timestamp:  rem[0].Timestamp.UTC().Format(time.RFC3339),
		Tags:       collectEpisodePersonalTags(rem),
	})
}

// SyncItem idempotently synchronizes one item as item_<id> to:
//   - its owner's personal bank (tags source:item, project:<pid|unassigned>);
//   - its project's bank, while it is in a project (project:<pid>, author:<uid>, source:item);
//   - shared_items, while it has direct shares and is not in a public project
//     (item:<id>, author:<uid>, source:item). Everyone already reads a public
//     project's bank, so a direct share there adds no one.
//
// Deleted and discarded items are removed from all three. The bank of a project the
// item moved out of is cleared by the scheduler (reports.ProcessPendingEvents).
func (s *Service) SyncItem(ctx context.Context, itemID string) error {
	if !s.Enabled() || strings.TrimSpace(itemID) == "" {
		return nil
	}
	var (
		ownerID       uuid.UUID
		ownerName     string
		projectID     *string
		projName      string
		projVis       string
		projectShared bool
		hasShares     bool
		itemCode      string
		kind          string
		state         string
		title         string
		bodyMD        string
		quote         string
		workBytes     []byte
		updatedAt     time.Time
		deletedAt     *time.Time
	)
	err := s.pool.QueryRow(ctx, `
		SELECT i.owner_id, COALESCE(u.display_name, u.email), i.project_id, COALESCE(p.name, ''),
		       COALESCE(p.visibility, ''), i.project_shared, EXISTS (SELECT 1 FROM item_shares sh WHERE sh.item_id = i.id),
		       i.item_code, i.kind, i.state, i.title, i.body_md, i.quote, i.work_meta, i.updated_at, i.deleted_at
		FROM items i
		LEFT JOIN users u ON u.id = i.owner_id
		LEFT JOIN projects p ON p.id = i.project_id AND p.deleted_at IS NULL
		WHERE i.id = $1
	`, itemID).Scan(
		&ownerID, &ownerName, &projectID, &projName, &projVis, &projectShared, &hasShares,
		&itemCode, &kind, &state, &title, &bodyMD, &quote, &workBytes, &updatedAt, &deletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	docID := "item_" + itemID
	inProject := projectID != nil && *projectID != ""
	if deletedAt != nil || state == "discarded" {
		var errs []error
		errs = append(errs, s.client.DeleteDocument(ctx, UserBankID(ownerID), docID))
		if inProject {
			errs = append(errs, s.client.DeleteDocument(ctx, ProjectBankID(*projectID), docID))
		}
		errs = append(errs, s.client.DeleteDocument(ctx, SharedItemsBankID, docID))
		return errors.Join(errs...)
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

	ts := updatedAt.UTC().Format(time.RFC3339)
	meta := map[string]any{"item_id": itemID, "item_code": itemCode, "state": state, "author_id": ownerID.String()}
	personalTags := []string{"source:item", "project:unassigned"}
	if inProject {
		personalTags[1] = "project:" + *projectID
		meta["project_id"] = *projectID
	}
	if err := s.client.UpsertDocument(ctx, UserBankID(ownerID), DocumentItem{
		DocumentID: docID, Content: content, Timestamp: ts, Tags: personalTags, Metadata: meta,
	}); err != nil {
		return err
	}
	author := "author:" + ownerID.String()
	if inProject {
		if projectShared {
			live, err := s.isProjectLive(ctx, *projectID)
			if err != nil {
				return err
			}
			if live {
				if err := s.client.UpsertDocument(ctx, ProjectBankID(*projectID), DocumentItem{
					DocumentID: docID, Content: content, Timestamp: ts,
					Tags:     []string{"project:" + *projectID, author, "source:item"},
					Metadata: meta,
				}); err != nil {
					return err
				}
			}
		} else {
			if err := s.client.DeleteDocument(ctx, ProjectBankID(*projectID), docID); err != nil {
				return err
			}
		}
	}
	if hasShares && !(projectShared && collab.Visibility(projVis) == collab.VisibilityPublic) {
		return s.client.UpsertDocument(ctx, SharedItemsBankID, DocumentItem{
			DocumentID: docID, Content: content, Timestamp: ts,
			Tags:     []string{"item:" + itemID, author, "source:item"},
			Metadata: meta,
		})
	}
	return s.client.DeleteDocument(ctx, SharedItemsBankID, docID)
}

// SyncProjectItems re-syncs the directly shared items of projectID after who can see
// the project changed: going public or not decides whether they sit in shared_items.
// Other items' banks do not depend on visibility, so they are left alone.
func (s *Service) SyncProjectItems(ctx context.Context, projectID string) error {
	if !s.Enabled() {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT i.id FROM items i
		WHERE i.project_id = $1 AND i.deleted_at IS NULL
		  AND EXISTS (SELECT 1 FROM item_shares sh WHERE sh.item_id = i.id)
	`, projectID)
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

// RecallParams holds arguments for ACL-enforced memory retrieval.
type RecallParams struct {
	Query     string `json:"query"`
	Scope     string `json:"scope"` // "mine" | "project" | "all"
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

// RecallMemory queries the memory the caller may read, by scope:
//   - mine: the caller's personal bank;
//   - project: with project_id, that project's bank after a read check; without,
//     every project bank the caller can read plus the items directly shared with
//     them (shared_items, by item:<id> tag);
//   - all (default): both.
//
// Only member-side access counts: an admin recalls like any member.
func (s *Service) RecallMemory(ctx context.Context, userID uuid.UUID, p RecallParams) (*RecallResult, error) {
	query := strings.TrimSpace(p.Query)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	scope := strings.ToLower(strings.TrimSpace(p.Scope))
	if scope == "" {
		scope = "all"
	}
	if scope != "mine" && scope != "project" && scope != "all" {
		return nil, fmt.Errorf("scope must be mine, project or all")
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

	targets, err := s.recallTargets(ctx, userID, scope, projectID, memberUID)
	if err != nil {
		return nil, err
	}
	results := make([]recallOutcome, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, recallFanOut)
	for i, tg := range targets {
		wg.Add(1)
		go func(i int, tg recallTarget) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = s.recallOne(ctx, tg, query, mode, startISO, endISO, limit)
		}(i, tg)
	}
	wg.Wait()

	var (
		allFacts []RecallFact
		answers  []string
	)
	for i, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		facts := r.facts
		if !targets[i].personal {
			facts = filterFactsByMember(facts, memberUID)
		}
		allFacts = append(allFacts, facts...)
		if r.answer != "" {
			answers = append(answers, "["+targets[i].label+"]\n"+r.answer)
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

// recallFanOut bounds how many banks one recall queries at a time.
const recallFanOut = 8

// recallTarget is one bank a recall reads, with the tags that narrow it.
type recallTarget struct {
	bank     string
	tags     []string
	label    string // heads this bank's part of a reflect answer
	personal bool
}

type recallOutcome struct {
	facts  []RecallFact
	answer string
	err    error
}

// recallTargets lists the banks scope reaches for userID. A member filter on
// someone else skips the personal bank: it only holds the caller's own memories.
func (s *Service) recallTargets(ctx context.Context, userID uuid.UUID, scope, projectID string, memberUID *uuid.UUID) ([]recallTarget, error) {
	var out []recallTarget
	if (scope == "mine" || scope == "all") && (memberUID == nil || *memberUID == userID) {
		var tags []string
		if projectID != "" {
			tags = []string{"project:" + projectID}
		}
		out = append(out, recallTarget{bank: UserBankID(userID), tags: tags, label: "个人记忆", personal: true})
	}
	if scope == "mine" {
		return out, nil
	}
	pids := []string{projectID}
	if projectID == "" {
		if s.collab == nil {
			return out, nil
		}
		var err error
		if pids, err = s.collab.ListAccessibleProjectIDs(ctx, userID); err != nil {
			return nil, err
		}
	}
	names, err := s.projectNames(ctx, pids)
	if err != nil {
		return nil, err
	}
	for _, pid := range pids {
		out = append(out, recallTarget{bank: ProjectBankID(pid), label: "项目：" + names[pid]})
	}
	if projectID == "" {
		iids, err := s.collab.ListDirectlySharedItemIDs(ctx, userID)
		if err != nil {
			return nil, err
		}
		if len(iids) > 0 {
			tags := make([]string, 0, len(iids))
			for _, id := range iids {
				tags = append(tags, "item:"+id)
			}
			out = append(out, recallTarget{bank: SharedItemsBankID, tags: tags, label: "分享给我的事项"})
		}
	}
	return out, nil
}

func (s *Service) projectNames(ctx context.Context, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id, name FROM projects WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func (s *Service) recallOne(ctx context.Context, tg recallTarget, query, mode, startISO, endISO string, limit int) recallOutcome {
	if mode == "reflect" {
		resp, err := s.client.Reflect(ctx, tg.bank, ReflectRequest{
			Query:         query,
			Tags:          tg.tags,
			TagsMatch:     "any_strict",
			OccurredStart: startISO,
			OccurredEnd:   endISO,
		})
		if err != nil {
			return recallOutcome{err: err}
		}
		return recallOutcome{facts: resp.BasedOn, answer: resp.Answer}
	}
	resp, err := s.client.Recall(ctx, tg.bank, RecallRequest{
		Query:         query,
		Tags:          tg.tags,
		TagsMatch:     "any_strict",
		OccurredStart: startISO,
		OccurredEnd:   endISO,
		Limit:         limit,
	})
	if err != nil {
		return recallOutcome{err: err}
	}
	return recallOutcome{facts: resp.Results}
}

// filterFactsByMember keeps facts written by memberUID (author:<uid> tag or author_id metadata).
func filterFactsByMember(facts []RecallFact, memberUID *uuid.UUID) []RecallFact {
	if memberUID == nil {
		return facts
	}
	tag := "author:" + memberUID.String()
	out := make([]RecallFact, 0, len(facts))
	for _, f := range facts {
		if slices.Contains(f.Tags, tag) {
			out = append(out, f)
			continue
		}
		if aid, ok := f.Metadata["author_id"].(string); ok && aid == memberUID.String() {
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

func escapeLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// fallbackRecallPG answers recall from PostgreSQL text search when Hindsight is off,
// over the same reach as the banks: mine = the caller's dictations and items;
// project = items in projects they can read plus items directly shared with them;
// all = both.
func (s *Service) fallbackRecallPG(ctx context.Context, userID uuid.UUID, query, scope, projectID string, memberUID *uuid.UUID, limit int) ([]RecallFact, error) {
	pattern := "%" + escapeLikePattern(query) + "%"
	out := make([]RecallFact, 0, limit)
	self := memberUID == nil || *memberUID == userID
	if (scope == "mine" || scope == "all") && self {
		rows, err := s.pool.Query(ctx, `
			SELECT take_id, timestamp, COALESCE(NULLIF(corrected_text, ''), NULLIF(polished_text, ''), raw_text), source_type
			FROM voice_assets
			WHERE user_id = $1 AND deleted_at IS NULL
			  AND ($4 = '' OR project_id = $4)
			  AND (raw_text ILIKE $2 ESCAPE '\' OR polished_text ILIKE $2 ESCAPE '\' OR COALESCE(corrected_text, '') ILIKE $2 ESCAPE '\')
			ORDER BY timestamp DESC LIMIT $3
		`, userID, pattern, limit, projectID)
		if err != nil {
			return nil, err
		}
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
	if s.collab != nil {
		items, err := s.collab.ListItems(ctx, userID, collab.ListItemsQuery{
			Scope:     "all",
			ProjectID: projectID,
			Query:     query,
			Limit:     limit,
		})
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			mine := it.OwnerID == userID
			// Reached through a project bank or shared_items rather than the personal bank.
			shared := (it.ProjectID != nil && it.ProjectShared) || !mine
			if (scope == "mine" && !mine) || (scope == "project" && !shared) {
				continue
			}
			if memberUID != nil && it.OwnerID != *memberUID {
				continue
			}
			out = append(out, RecallFact{
				DocumentID: "item_" + it.ID,
				Text:       fmt.Sprintf("[%s] %s: %s", it.ItemCode, it.Title, strings.TrimSpace(it.BodyMD)),
				Type:       "item",
				OccurredAt: it.UpdatedAt.UTC().Format(time.RFC3339),
			})
		}
	}
	if (scope == "project" || scope == "all") && s.collab != nil {
		pids := []string{projectID}
		if projectID == "" {
			var err error
			if pids, err = s.collab.ListAccessibleProjectIDs(ctx, userID); err != nil {
				return nil, err
			}
		}
		if len(pids) > 0 {
			rows, err := s.pool.Query(ctx, `
				SELECT project_id, hindsight_doc_id, title, content, updated_at
				FROM memory_notes
				WHERE project_id = ANY($1) AND deleted_at IS NULL
				  AND ($2::uuid IS NULL OR author_id = $2)
				  AND (title ILIKE $3 ESCAPE '\' OR content ILIKE $3 ESCAPE '\')
				ORDER BY updated_at DESC LIMIT $4
			`, pids, memberUID, pattern, limit)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var pid, docID, title, content string
				var ts time.Time
				if rows.Scan(&pid, &docID, &title, &content, &ts) == nil {
					txt := strings.TrimSpace(content)
					if t := strings.TrimSpace(title); t != "" {
						txt = t + "\n\n" + txt
					}
					out = append(out, RecallFact{
						DocumentID: docID,
						Text:       txt,
						Type:       "note",
						OccurredAt: ts.UTC().Format(time.RFC3339),
						Bank:       ProjectBankID(pid),
					})
				}
			}
			rows.Close()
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

// SaveMemoryNote writes a curated note to either the caller's personal bank or
// (with write access) both memory_notes and the project's bank.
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

	title := strings.TrimSpace(p.Title)
	fullText := content
	if title != "" {
		fullText = title + "\n\n" + content
	}

	if scope == "mine" {
		bankID := UserBankID(userID)
		tags := []string{"source:note"}
		docID := "note_" + httpx.NewULID()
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
				"author_id": userID.String(),
				"title":     title,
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

	projectID := strings.TrimSpace(p.ProjectID)
	if projectID == "" {
		return nil, fmt.Errorf("project_id is required when scope=project")
	}
	if s.collab != nil {
		acc, err := s.collab.ResolveProjectAccess(ctx, userID, projectID)
		if err != nil || !acc.CanWrite() {
			return nil, collab.ErrForbidden
		}
	}

	noteID := httpx.NewULID()
	docID := "note_" + noteID
	bankID := ProjectBankID(projectID)
	tags := []string{"project:" + projectID, "author:" + userID.String(), "source:note"}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var liveProject int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, projectID).Scan(&liveProject); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, collab.ErrNotFound
		}
		return nil, err
	}

	var createdAt time.Time
	if err := tx.QueryRow(ctx, `
		INSERT INTO memory_notes (id, project_id, author_id, title, content, hindsight_doc_id)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING created_at
	`, noteID, projectID, userID, title, content, docID).Scan(&createdAt); err != nil {
		return nil, err
	}

	if s.Enabled() {
		if err := s.client.UpsertDocument(ctx, bankID, DocumentItem{
			DocumentID: docID,
			Content:    fullText,
			Timestamp:  createdAt.UTC().Format(time.RFC3339),
			Tags:       tags,
			Metadata: map[string]any{
				"note_id":    noteID,
				"author_id":  userID.String(),
				"project_id": projectID,
				"title":      title,
			},
		}); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	res := map[string]any{
		"ok":          true,
		"note_id":     noteID,
		"project_id":  projectID,
		"bank_id":     bankID,
		"document_id": docID,
		"tags":        tags,
	}
	if !s.Enabled() {
		res["degraded"] = true
		res["message"] = "Saved to project notes; Hindsight memory engine is not configured on server."
	}
	return res, nil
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
	add := func(tag string) {
		if _, ok := seen[tag]; !ok {
			seen[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	for _, r := range rows {
		add("source:" + r.SourceType)
		if r.ProjectID != nil && *r.ProjectID != "" {
			add("project:" + *r.ProjectID)
		} else {
			add("project:unassigned")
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

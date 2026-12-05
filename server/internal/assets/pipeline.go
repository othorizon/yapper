package assets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/blurt/team-server/internal/storage"
)

// RetractHook is invoked asynchronously when a deleted or excluded voice asset was previously indexed into Hindsight.
type RetractHook func(ctx context.Context, bankID, docID string)

// VoiceAsset represents one enterprise speech asset row (Hindsight-ready).
type VoiceAsset struct {
	ID                   string         `json:"id"`
	TakeID               string         `json:"take_id"`
	UserID               uuid.UUID      `json:"user_id"`
	UserEmail            string         `json:"user_email,omitempty"`
	UserDisplayName      string         `json:"user_display_name,omitempty"`
	Timestamp            time.Time      `json:"timestamp"`
	SourceType           string         `json:"source_type"`
	AudioPath            string         `json:"audio_path"`
	AudioFileID          *string        `json:"audio_file_id,omitempty"`
	RawText              string         `json:"raw_text"`
	PolishedText         string         `json:"polished_text"`
	CorrectedText        *string        `json:"corrected_text,omitempty"`
	DurationMS           int            `json:"duration_ms"`
	ASRModel             string         `json:"asr_model"`
	PolishModel          string         `json:"polish_model"`
	Metadata             map[string]any `json:"metadata"`
	MemoryStatus         string         `json:"memory_status"`
	AppName              string         `json:"app_name"`
	AppBundle            string         `json:"app_bundle"`
	PersonalMemoryStatus string         `json:"personal_memory_status"`
	PersonalDocID        string         `json:"personal_doc_id,omitempty"`
	TeamMemoryStatus     string         `json:"team_memory_status"`
	TeamExcludeReason    string         `json:"team_exclude_reason,omitempty"`
	TeamSummary          string         `json:"team_summary,omitempty"`
	TeamDocID            string         `json:"team_doc_id,omitempty"`
	DeletedAt            *time.Time     `json:"deleted_at,omitempty"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
}

// ASRArchiveEvent is dispatched asynchronously after an ASR proxy call returns.
type ASRArchiveEvent struct {
	UserID            uuid.UUID
	TakeID            string
	SourceType        string
	AudioBytes        []byte
	RawText           string
	DurationMS        int
	ASRModel          string
	AppName           string
	AppBundle         string
	TeamEligible      *bool
	TeamExcludeReason string
	Timestamp         time.Time
}

// PolishArchiveEvent is dispatched asynchronously after a polish proxy call returns.
type PolishArchiveEvent struct {
	UserID            uuid.UUID
	TakeID            string
	SourceType        string
	PolishedText      string
	PolishModel       string
	AppName           string
	AppBundle         string
	TeamEligible      *bool
	TeamExcludeReason string
	Timestamp         time.Time
}

// FinalizeInput is sent by clients at take completion or when the user edits a transcript.
type FinalizeInput struct {
	TakeID        string         `json:"take_id"`
	SourceType    string         `json:"source_type,omitempty"`
	RawText       *string        `json:"raw_text,omitempty"`
	PolishedText  *string        `json:"polished_text,omitempty"`
	CorrectedText *string        `json:"corrected_text,omitempty"`
	AudioFileID   *string        `json:"audio_file_id,omitempty"`
	AudioPath     *string        `json:"audio_path,omitempty"`
	DurationMS    *int           `json:"duration_ms,omitempty"`
	AppName       *string        `json:"app_name,omitempty"`
	AppBundle     *string        `json:"app_bundle,omitempty"`
	TeamEligible  *bool          `json:"team_eligible,omitempty"`
	ExcludeReason *string        `json:"exclude_reason,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	Timestamp     *time.Time     `json:"timestamp,omitempty"`
}

// UserSyncQuery filters member dictation history sync queries.
type UserSyncQuery struct {
	SourceType     string
	AfterUpdatedAt *time.Time
	IncludeDeleted bool
	Page           int
	PageSize       int
}

// AdminListFilter filters admin enterprise voice asset queries.
type AdminListFilter struct {
	Page                 int
	PageSize             int
	UserID               *uuid.UUID
	SourceType           string
	MemoryStatus         string
	PersonalMemoryStatus string
	TeamMemoryStatus     string
	Query                string
	From                 *time.Time
	To                   *time.Time
	IncludeDeleted       bool
}

// Pipeline handles non-blocking background archival of audio to OSS, voice_assets upserts,
// privacy preferences, multi-device dictation sync, and idempotent full-chain deletion.
type Pipeline struct {
	pool   *pgxpool.Pool
	oss    storage.ObjectStore
	prefix string
	logger *slog.Logger

	mu          sync.RWMutex
	retractHook RetractHook

	asrCh    chan ASRArchiveEvent
	polishCh chan PolishArchiveEvent
	wg       sync.WaitGroup
	stopOnce sync.Once
	stopCh   chan struct{}
}

// NewPipeline starts `workers` background goroutines to archive voice assets without blocking model latency.
func NewPipeline(pool *pgxpool.Pool, oss storage.ObjectStore, ossPrefix string, workers int, logger *slog.Logger) *Pipeline {
	if workers <= 0 {
		workers = 4
	}
	if logger == nil {
		logger = slog.Default()
	}
	p := &Pipeline{
		pool:     pool,
		oss:      oss,
		prefix:   strings.Trim(ossPrefix, "/"),
		logger:   logger,
		asrCh:    make(chan ASRArchiveEvent, 512),
		polishCh: make(chan PolishArchiveEvent, 512),
		stopCh:   make(chan struct{}),
	}
	for i := 0; i < workers; i++ {
		p.wg.Add(1)
		go p.worker()
	}
	return p
}

// SetRetractHook registers the callback invoked when an indexed voice asset is deleted, corrected, or removed from team memory.
func (p *Pipeline) SetRetractHook(fn RetractHook) {
	p.mu.Lock()
	p.retractHook = fn
	p.mu.Unlock()
}

func (p *Pipeline) triggerRetract(bankID, docID string) {
	if strings.TrimSpace(bankID) == "" || strings.TrimSpace(docID) == "" {
		return
	}
	p.mu.RLock()
	fn := p.retractHook
	p.mu.RUnlock()
	if fn == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		fn(ctx, bankID, docID)
	}()
}

// EnqueueASR queues an ASR result + raw audio bytes for background archival.
func (p *Pipeline) EnqueueASR(ev ASRArchiveEvent) {
	if ev.TakeID == "" {
		ev.TakeID = "take-" + httpx.NewULID()
	}
	ev.SourceType = normalizeSourceType(ev.SourceType)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	select {
	case p.asrCh <- ev:
	default:
		p.logger.Warn("voice asset ASR queue full, processing inline", "take_id", ev.TakeID)
		p.processASR(context.Background(), ev)
	}
}

// EnqueuePolish queues a polished transcript update for background merge into voice_assets.
func (p *Pipeline) EnqueuePolish(ev PolishArchiveEvent) {
	if ev.TakeID == "" {
		return
	}
	ev.SourceType = normalizeSourceType(ev.SourceType)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	select {
	case p.polishCh <- ev:
	default:
		p.logger.Warn("voice asset polish queue full, processing inline", "take_id", ev.TakeID)
		p.processPolish(context.Background(), ev)
	}
}

// Stop drains queued archive jobs gracefully.
func (p *Pipeline) Stop() {
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	p.wg.Wait()
}

func (p *Pipeline) worker() {
	defer p.wg.Done()
	for {
		select {
		case ev := <-p.asrCh:
			p.processASR(context.Background(), ev)
		case ev := <-p.polishCh:
			p.processPolish(context.Background(), ev)
		case <-p.stopCh:
			for {
				select {
				case ev := <-p.asrCh:
					p.processASR(context.Background(), ev)
				case ev := <-p.polishCh:
					p.processPolish(context.Background(), ev)
				default:
					return
				}
			}
		}
	}
}

// ProcessASRSync archives audio + raw_text immediately (also useful in deterministic tests).
func (p *Pipeline) ProcessASRSync(ctx context.Context, ev ASRArchiveEvent) error {
	return p.processASR(ctx, ev)
}

// ProcessPolishSync merges polished_text immediately (also useful in deterministic tests).
func (p *Pipeline) ProcessPolishSync(ctx context.Context, ev PolishArchiveEvent) error {
	return p.processPolish(ctx, ev)
}

func (p *Pipeline) resolveTeamStatus(ctx context.Context, userID uuid.UUID, sourceType, appBundle, appName string, teamEligible *bool, excludeReason string) (string, string) {
	if teamEligible != nil && !*teamEligible {
		reason := strings.TrimSpace(excludeReason)
		if reason == "" {
			reason = "client_excluded"
		}
		return "excluded", reason
	}
	prefs, err := p.GetMemoryPrefs(ctx, userID)
	if err == nil && prefs != nil {
		if !prefs.ShareDictationToTeam {
			return "excluded", "setting_off"
		}
		if sourceType == "dictation" && MatchesExcludedApp(prefs.ExcludedApps, appBundle, appName) {
			return "excluded", "app_excluded"
		}
	}
	return "pending", ""
}

func (p *Pipeline) processASR(ctx context.Context, ev ASRArchiveEvent) error {
	if ev.TakeID == "" {
		ev.TakeID = "take-" + httpx.NewULID()
	}
	ev.SourceType = normalizeSourceType(ev.SourceType)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}

	teamStatus, teamReason := p.resolveTeamStatus(ctx, ev.UserID, ev.SourceType, ev.AppBundle, ev.AppName, ev.TeamEligible, ev.TeamExcludeReason)

	var audioPath string
	var audioFileID *string

	if len(ev.AudioBytes) > 0 {
		safeTake := sanitizeKeySegment(ev.TakeID)
		key := fmt.Sprintf("users/%s/asr-audio/%s/%s.wav", ev.UserID.String(), ev.Timestamp.UTC().Format("2006/01/02"), safeTake)
		if p.prefix != "" {
			key = p.prefix + "/" + key
		}
		audioPath = key

		if p.oss != nil && p.oss.Configured() {
			etag, err := p.oss.PutObject(ctx, key, "audio/wav", ev.AudioBytes)
			if err != nil {
				p.logger.Error("failed to archive ASR audio to OSS", "take_id", ev.TakeID, "err", err)
			} else {
				sum := sha256.Sum256(ev.AudioBytes)
				fid := httpx.NewULID()
				var returnedID string
				dbErr := p.pool.QueryRow(ctx, `
					INSERT INTO user_files (id, user_id, category, object_key, filename, sha256, size_bytes, content_type, etag, status, committed_at)
					VALUES ($1, $2, 'asr_audio', $3, $4, $5, $6, 'audio/wav', $7, 'committed', now())
					ON CONFLICT (object_key) DO UPDATE SET etag = EXCLUDED.etag, size_bytes = EXCLUDED.size_bytes, committed_at = now()
					RETURNING id
				`, fid, ev.UserID, key, safeTake+".wav", hex.EncodeToString(sum[:]), int64(len(ev.AudioBytes)), etag).Scan(&returnedID)
				if dbErr == nil && returnedID != "" {
					audioFileID = &returnedID
				}
			}
		}
	}

	_, err := p.pool.Exec(ctx, `
		INSERT INTO voice_assets (
			id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id, raw_text, duration_ms, asr_model,
			memory_status, app_name, app_bundle, personal_memory_status, team_memory_status, team_exclude_reason
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending', $11, $12, 'pending', $13, $14)
		ON CONFLICT (take_id) DO UPDATE SET
			audio_path = CASE WHEN EXCLUDED.audio_path <> '' THEN EXCLUDED.audio_path ELSE voice_assets.audio_path END,
			audio_file_id = COALESCE(EXCLUDED.audio_file_id, voice_assets.audio_file_id),
			raw_text = CASE
				WHEN voice_assets.raw_text = '' THEN EXCLUDED.raw_text
				WHEN EXCLUDED.raw_text = '' THEN voice_assets.raw_text
				ELSE voice_assets.raw_text || ' ' || EXCLUDED.raw_text
			END,
			duration_ms = voice_assets.duration_ms + EXCLUDED.duration_ms,
			asr_model = CASE WHEN EXCLUDED.asr_model <> '' THEN EXCLUDED.asr_model ELSE voice_assets.asr_model END,
			app_name = CASE WHEN EXCLUDED.app_name <> '' THEN EXCLUDED.app_name ELSE voice_assets.app_name END,
			app_bundle = CASE WHEN EXCLUDED.app_bundle <> '' THEN EXCLUDED.app_bundle ELSE voice_assets.app_bundle END,
			team_memory_status = CASE WHEN EXCLUDED.team_memory_status = 'excluded' THEN 'excluded' ELSE voice_assets.team_memory_status END,
			team_exclude_reason = CASE WHEN EXCLUDED.team_memory_status = 'excluded' THEN EXCLUDED.team_exclude_reason ELSE voice_assets.team_exclude_reason END,
			updated_at = now()
		WHERE voice_assets.deleted_at IS NULL
	`, httpx.NewULID(), ev.TakeID, ev.UserID, ev.Timestamp, ev.SourceType, audioPath, audioFileID, strings.TrimSpace(ev.RawText), ev.DurationMS, ev.ASRModel, strings.TrimSpace(ev.AppName), strings.TrimSpace(ev.AppBundle), teamStatus, teamReason)
	if err != nil {
		p.logger.Error("failed to upsert voice_assets from ASR", "take_id", ev.TakeID, "err", err)
	}
	return err
}

func (p *Pipeline) processPolish(ctx context.Context, ev PolishArchiveEvent) error {
	if ev.TakeID == "" {
		return nil
	}
	ev.SourceType = normalizeSourceType(ev.SourceType)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}

	teamStatus, teamReason := p.resolveTeamStatus(ctx, ev.UserID, ev.SourceType, ev.AppBundle, ev.AppName, ev.TeamEligible, ev.TeamExcludeReason)

	_, err := p.pool.Exec(ctx, `
		INSERT INTO voice_assets (
			id, take_id, user_id, timestamp, source_type, polished_text, polish_model,
			memory_status, app_name, app_bundle, personal_memory_status, team_memory_status, team_exclude_reason
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', $8, $9, 'pending', $10, $11)
		ON CONFLICT (take_id) DO UPDATE SET
			polished_text = CASE WHEN EXCLUDED.polished_text <> '' THEN EXCLUDED.polished_text ELSE voice_assets.polished_text END,
			polish_model = CASE WHEN EXCLUDED.polish_model <> '' THEN EXCLUDED.polish_model ELSE voice_assets.polish_model END,
			app_name = CASE WHEN EXCLUDED.app_name <> '' THEN EXCLUDED.app_name ELSE voice_assets.app_name END,
			app_bundle = CASE WHEN EXCLUDED.app_bundle <> '' THEN EXCLUDED.app_bundle ELSE voice_assets.app_bundle END,
			team_memory_status = CASE WHEN EXCLUDED.team_memory_status = 'excluded' THEN 'excluded' ELSE voice_assets.team_memory_status END,
			team_exclude_reason = CASE WHEN EXCLUDED.team_memory_status = 'excluded' THEN EXCLUDED.team_exclude_reason ELSE voice_assets.team_exclude_reason END,
			updated_at = now()
		WHERE voice_assets.deleted_at IS NULL
	`, httpx.NewULID(), ev.TakeID, ev.UserID, ev.Timestamp, ev.SourceType, strings.TrimSpace(ev.PolishedText), ev.PolishModel, strings.TrimSpace(ev.AppName), strings.TrimSpace(ev.AppBundle), teamStatus, teamReason)
	if err != nil {
		p.logger.Error("failed to upsert voice_assets from polish", "take_id", ev.TakeID, "err", err)
	}
	return err
}

// Finalize updates or creates a finalized voice asset with stitched text, app metadata, privacy flags, or user corrections.
func (p *Pipeline) Finalize(ctx context.Context, userID uuid.UUID, in FinalizeInput) (*VoiceAsset, error) {
	takeID := strings.TrimSpace(in.TakeID)
	if takeID == "" {
		return nil, fmt.Errorf("take_id is required")
	}
	sourceType := normalizeSourceType(in.SourceType)
	ts := time.Now().UTC()
	if in.Timestamp != nil {
		ts = *in.Timestamp
	}
	metaJSON := []byte("{}")
	if len(in.Metadata) > 0 {
		if b, err := json.Marshal(in.Metadata); err == nil {
			metaJSON = b
		}
	}

	appName := ""
	if in.AppName != nil {
		appName = strings.TrimSpace(*in.AppName)
	} else if v, ok := in.Metadata["app"].(string); ok {
		appName = strings.TrimSpace(v)
	}
	appBundle := ""
	if in.AppBundle != nil {
		appBundle = strings.TrimSpace(*in.AppBundle)
	} else if v, ok := in.Metadata["bundle"].(string); ok {
		appBundle = strings.TrimSpace(v)
	}
	exclReason := ""
	if in.ExcludeReason != nil {
		exclReason = strings.TrimSpace(*in.ExcludeReason)
	}

	teamStatus, teamReason := p.resolveTeamStatus(ctx, userID, sourceType, appBundle, appName, in.TeamEligible, exclReason)

	// Check existing doc IDs if corrected_text is being updated on an already-indexed row.
	var prevPersonalDoc, prevTeamDoc string
	var prevPersonalStatus, prevTeamStatus string
	_ = p.pool.QueryRow(ctx, `
		SELECT personal_memory_status, personal_doc_id, team_memory_status, team_doc_id
		FROM voice_assets
		WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
	`, takeID, userID).Scan(&prevPersonalStatus, &prevPersonalDoc, &prevTeamStatus, &prevTeamDoc)

	// Resolve audio_path from audio_file_id if provided
	audioPath := ""
	if in.AudioPath != nil {
		audioPath = strings.TrimSpace(*in.AudioPath)
	}
	if audioPath == "" && in.AudioFileID != nil && *in.AudioFileID != "" {
		_ = p.pool.QueryRow(ctx, `SELECT object_key FROM user_files WHERE id = $1 AND user_id = $2`, *in.AudioFileID, userID).Scan(&audioPath)
	}

	rawVal := ""
	hasRaw := false
	if in.RawText != nil {
		rawVal = strings.TrimSpace(*in.RawText)
		hasRaw = true
	}
	polVal := ""
	hasPol := false
	if in.PolishedText != nil {
		polVal = strings.TrimSpace(*in.PolishedText)
		hasPol = true
	}
	durVal := 0
	if in.DurationMS != nil && *in.DurationMS > 0 {
		durVal = *in.DurationMS
	}

	_, err := p.pool.Exec(ctx, `
		INSERT INTO voice_assets (
			id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id,
			raw_text, polished_text, corrected_text, duration_ms, metadata, memory_status,
			app_name, app_bundle, personal_memory_status, team_memory_status, team_exclude_reason
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'pending', $15, $16, 'pending', $17, $18)
		ON CONFLICT (take_id) DO UPDATE SET
			source_type = CASE WHEN $5 <> '' THEN $5 ELSE voice_assets.source_type END,
			audio_path = CASE WHEN $6 <> '' THEN $6 ELSE voice_assets.audio_path END,
			audio_file_id = COALESCE($7, voice_assets.audio_file_id),
			raw_text = CASE WHEN $13 THEN $8 ELSE voice_assets.raw_text END,
			polished_text = CASE WHEN $14 THEN $9 ELSE voice_assets.polished_text END,
			corrected_text = COALESCE($10, voice_assets.corrected_text),
			duration_ms = CASE WHEN $11 > 0 THEN $11 ELSE voice_assets.duration_ms END,
			metadata = voice_assets.metadata || $12,
			app_name = CASE WHEN $15 <> '' THEN $15 ELSE voice_assets.app_name END,
			app_bundle = CASE WHEN $16 <> '' THEN $16 ELSE voice_assets.app_bundle END,
			team_memory_status = CASE WHEN $17 = 'excluded' THEN 'excluded' ELSE voice_assets.team_memory_status END,
			team_exclude_reason = CASE WHEN $17 = 'excluded' THEN $18 ELSE voice_assets.team_exclude_reason END,
			updated_at = now()
		WHERE voice_assets.user_id = $3 AND voice_assets.deleted_at IS NULL
	`, httpx.NewULID(), takeID, userID, ts, sourceType, audioPath, in.AudioFileID, rawVal, polVal, in.CorrectedText, durVal, metaJSON, hasRaw, hasPol, appName, appBundle, teamStatus, teamReason)
	if err != nil {
		return nil, err
	}

	// If a user corrected an already-indexed asset, re-index its episode documents asynchronously.
	if in.CorrectedText != nil {
		if prevPersonalStatus == "indexed" && prevPersonalDoc != "" {
			p.triggerRetract("user_"+userID.String(), prevPersonalDoc)
		}
		if prevTeamStatus == "included" && prevTeamDoc != "" && teamStatus != "excluded" {
			p.triggerRetract("team_workspace", prevTeamDoc)
		}
	}
	if teamStatus == "excluded" && prevTeamDoc != "" {
		_, _ = p.pool.Exec(ctx, `UPDATE voice_assets SET team_doc_id = '', team_summary = '', updated_at = now() WHERE take_id = $1 AND user_id = $2`, takeID, userID)
		p.triggerRetract("team_workspace", prevTeamDoc)
	}

	return p.GetByTakeID(ctx, userID, takeID)
}

// SetTeamVisibility toggles whether a single voice asset is allowed in team memory.
func (p *Pipeline) SetTeamVisibility(ctx context.Context, userID uuid.UUID, takeID string, teamEligible bool) (*VoiceAsset, error) {
	takeID = strings.TrimSpace(takeID)
	if takeID == "" {
		return nil, fmt.Errorf("take_id is required")
	}

	var prevTeamDoc string
	err := p.pool.QueryRow(ctx, `
		SELECT team_doc_id FROM voice_assets
		WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
	`, takeID, userID).Scan(&prevTeamDoc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, pgx.ErrNoRows
	}
	if err != nil {
		return nil, err
	}

	if !teamEligible {
		_, err = p.pool.Exec(ctx, `
			UPDATE voice_assets
			SET team_memory_status = 'excluded',
			    team_exclude_reason = 'user_excluded',
			    team_summary = '',
			    team_doc_id = '',
			    updated_at = now()
			WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
		`, takeID, userID)
		if err != nil {
			return nil, err
		}
		if prevTeamDoc != "" {
			p.triggerRetract("team_workspace", prevTeamDoc)
		}
	} else {
		_, err = p.pool.Exec(ctx, `
			UPDATE voice_assets
			SET team_memory_status = 'pending',
			    team_exclude_reason = '',
			    updated_at = now()
			WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
			  AND team_memory_status IN ('excluded', 'filtered_non_work', 'failed')
		`, takeID, userID)
		if err != nil {
			return nil, err
		}
	}
	return p.GetByTakeID(ctx, userID, takeID)
}

// DeleteByTakeID idempotently deletes one voice asset: removes OSS audio & user_files row,
// clears text fields, writes a deleted_at tombstone for multi-device sync, and triggers Hindsight retraction.
func (p *Pipeline) DeleteByTakeID(ctx context.Context, userID uuid.UUID, takeID string) (bool, error) {
	takeID = strings.TrimSpace(takeID)
	if takeID == "" {
		return false, nil
	}

	var audioPath string
	var audioFileID *string
	var personalDocID, teamDocID string
	var deletedAt *time.Time

	err := p.pool.QueryRow(ctx, `
		SELECT audio_path, audio_file_id, personal_doc_id, team_doc_id, deleted_at
		FROM voice_assets
		WHERE take_id = $1 AND user_id = $2
	`, takeID, userID).Scan(&audioPath, &audioFileID, &personalDocID, &teamDocID, &deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// Idempotent delete: non-existent take_id succeeds cleanly.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if deletedAt != nil {
		// Already deleted tombstoned row: idempotent success.
		return true, nil
	}

	// Resolve object key from user_files if audio_path was empty.
	objectKey := strings.TrimSpace(audioPath)
	if objectKey == "" && audioFileID != nil && *audioFileID != "" {
		_ = p.pool.QueryRow(ctx, `SELECT object_key FROM user_files WHERE id = $1 AND user_id = $2`, *audioFileID, userID).Scan(&objectKey)
	}

	// Delete OSS object first if OSS is configured; fail so client can retry safely.
	if objectKey != "" && p.oss != nil && p.oss.Configured() {
		if err := p.oss.DeleteObject(ctx, objectKey); err != nil {
			return false, fmt.Errorf("delete OSS audio object: %w", err)
		}
	}

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		UPDATE voice_assets
		SET deleted_at = now(),
		    raw_text = '',
		    polished_text = '',
		    corrected_text = NULL,
		    team_summary = '',
		    audio_path = '',
		    audio_file_id = NULL,
		    memory_status = 'indexed',
		    personal_memory_status = 'deleted',
		    personal_doc_id = '',
		    team_memory_status = 'excluded',
		    team_exclude_reason = 'deleted',
		    team_doc_id = '',
		    updated_at = now()
		WHERE take_id = $1 AND user_id = $2
	`, takeID, userID); err != nil {
		return false, err
	}

	if audioFileID != nil && *audioFileID != "" {
		_, _ = tx.Exec(ctx, `DELETE FROM user_files WHERE id = $1 AND user_id = $2`, *audioFileID, userID)
	} else if objectKey != "" {
		_, _ = tx.Exec(ctx, `DELETE FROM user_files WHERE object_key = $1 AND user_id = $2`, objectKey, userID)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	if personalDocID != "" {
		p.triggerRetract("user_"+userID.String(), personalDocID)
	}
	if teamDocID != "" {
		p.triggerRetract("team_workspace", teamDocID)
	}
	return true, nil
}

// BatchDelete idempotently deletes multiple voice assets owned by userID.
func (p *Pipeline) BatchDelete(ctx context.Context, userID uuid.UUID, takeIDs []string) (int, error) {
	deleted := 0
	seen := make(map[string]struct{}, len(takeIDs))
	for _, id := range takeIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ok, err := p.DeleteByTakeID(ctx, userID, id)
		if err != nil {
			return deleted, err
		}
		if ok {
			deleted++
		}
	}
	return deleted, nil
}

// PresignAudioURL generates a short-lived owner-only OSS download URL for a voice asset's archived WAV.
func (p *Pipeline) PresignAudioURL(ctx context.Context, userID uuid.UUID, takeID string, ttl time.Duration) (string, error) {
	var audioPath string
	var audioFileID *string
	err := p.pool.QueryRow(ctx, `
		SELECT audio_path, audio_file_id
		FROM voice_assets
		WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
	`, strings.TrimSpace(takeID), userID).Scan(&audioPath, &audioFileID)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(audioPath)
	if key == "" && audioFileID != nil && *audioFileID != "" {
		_ = p.pool.QueryRow(ctx, `SELECT object_key FROM user_files WHERE id = $1 AND user_id = $2`, *audioFileID, userID).Scan(&key)
	}
	if key == "" {
		return "", pgx.ErrNoRows
	}
	if p.oss == nil || !p.oss.Configured() {
		return "", errors.New("OSS storage is not configured")
	}
	if ttl < time.Minute {
		ttl = 10 * time.Minute
	}
	return p.oss.PresignGet(key, ttl)
}

// GetByTakeID retrieves one voice asset owned by userID.
func (p *Pipeline) GetByTakeID(ctx context.Context, userID uuid.UUID, takeID string) (*VoiceAsset, error) {
	var a VoiceAsset
	var metaBytes []byte
	err := p.pool.QueryRow(ctx, `
		SELECT id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id,
		       raw_text, polished_text, corrected_text, duration_ms, asr_model, polish_model,
		       metadata, memory_status, app_name, app_bundle,
		       personal_memory_status, personal_doc_id, team_memory_status, team_exclude_reason,
		       team_summary, team_doc_id, deleted_at, created_at, updated_at
		FROM voice_assets WHERE take_id = $1 AND user_id = $2
	`, takeID, userID).Scan(
		&a.ID, &a.TakeID, &a.UserID, &a.Timestamp, &a.SourceType, &a.AudioPath, &a.AudioFileID,
		&a.RawText, &a.PolishedText, &a.CorrectedText, &a.DurationMS, &a.ASRModel, &a.PolishModel,
		&metaBytes, &a.MemoryStatus, &a.AppName, &a.AppBundle,
		&a.PersonalMemoryStatus, &a.PersonalDocID, &a.TeamMemoryStatus, &a.TeamExcludeReason,
		&a.TeamSummary, &a.TeamDocID, &a.DeletedAt, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(metaBytes, &a.Metadata)
	return &a, nil
}

// ListForUserSync returns a user's voice assets with incremental updated_at cursor and tombstone support.
func (p *Pipeline) ListForUserSync(ctx context.Context, userID uuid.UUID, q UserSyncQuery) ([]VoiceAsset, int64, error) {
	page := q.Page
	if page <= 0 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = 100
	}
	if pageSize > 500 {
		pageSize = 500
	}

	args := []any{userID}
	conds := []string{"user_id = $1"}
	if st := strings.TrimSpace(q.SourceType); st != "" {
		args = append(args, normalizeSourceType(st))
		conds = append(conds, fmt.Sprintf("source_type = $%d", len(args)))
	}
	if !q.IncludeDeleted {
		conds = append(conds, "deleted_at IS NULL")
	}
	if q.AfterUpdatedAt != nil {
		args = append(args, *q.AfterUpdatedAt)
		conds = append(conds, fmt.Sprintf("updated_at > $%d", len(args)))
	}
	whereClause := strings.Join(conds, " AND ")

	var total int64
	if err := p.pool.QueryRow(ctx, `SELECT COUNT(*) FROM voice_assets WHERE `+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	orderBy := "timestamp DESC"
	if q.AfterUpdatedAt != nil {
		orderBy = "updated_at ASC"
	}
	offset := (page - 1) * pageSize
	queryArgs := append(append([]any{}, args...), pageSize, offset)
	query := fmt.Sprintf(`
		SELECT id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id,
		       raw_text, polished_text, corrected_text, duration_ms, asr_model, polish_model,
		       metadata, memory_status, app_name, app_bundle,
		       personal_memory_status, personal_doc_id, team_memory_status, team_exclude_reason,
		       team_summary, team_doc_id, deleted_at, created_at, updated_at
		FROM voice_assets
		WHERE %s
		ORDER BY %s
		LIMIT $%d OFFSET $%d
	`, whereClause, orderBy, len(args)+1, len(args)+2)

	rows, err := p.pool.Query(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]VoiceAsset, 0)
	for rows.Next() {
		var a VoiceAsset
		var metaBytes []byte
		if err := rows.Scan(
			&a.ID, &a.TakeID, &a.UserID, &a.Timestamp, &a.SourceType, &a.AudioPath, &a.AudioFileID,
			&a.RawText, &a.PolishedText, &a.CorrectedText, &a.DurationMS, &a.ASRModel, &a.PolishModel,
			&metaBytes, &a.MemoryStatus, &a.AppName, &a.AppBundle,
			&a.PersonalMemoryStatus, &a.PersonalDocID, &a.TeamMemoryStatus, &a.TeamExcludeReason,
			&a.TeamSummary, &a.TeamDocID, &a.DeletedAt, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(metaBytes, &a.Metadata)
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// ListAdminPaged returns paginated enterprise voice assets across members for the admin portal.
func (p *Pipeline) ListAdminPaged(ctx context.Context, f AdminListFilter) ([]VoiceAsset, int64, error) {
	page := f.Page
	if page <= 0 {
		page = 1
	}
	pageSize := f.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 500 {
		pageSize = 500
	}

	args := make([]any, 0, 10)
	conds := []string{"1=1"}
	if !f.IncludeDeleted {
		conds = append(conds, "v.deleted_at IS NULL")
	}
	if f.UserID != nil {
		args = append(args, *f.UserID)
		conds = append(conds, fmt.Sprintf("v.user_id = $%d", len(args)))
	}
	if st := strings.TrimSpace(f.SourceType); st != "" {
		args = append(args, normalizeSourceType(st))
		conds = append(conds, fmt.Sprintf("v.source_type = $%d", len(args)))
	}
	if ms := strings.TrimSpace(f.MemoryStatus); ms != "" {
		args = append(args, ms)
		conds = append(conds, fmt.Sprintf("v.memory_status = $%d", len(args)))
	}
	if ps := strings.TrimSpace(f.PersonalMemoryStatus); ps != "" {
		args = append(args, ps)
		conds = append(conds, fmt.Sprintf("v.personal_memory_status = $%d", len(args)))
	}
	if ts := strings.TrimSpace(f.TeamMemoryStatus); ts != "" {
		args = append(args, ts)
		conds = append(conds, fmt.Sprintf("v.team_memory_status = $%d", len(args)))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		args = append(args, "%"+q+"%")
		n := len(args)
		conds = append(conds, fmt.Sprintf("(v.raw_text ILIKE $%d OR v.polished_text ILIKE $%d OR COALESCE(v.corrected_text, '') ILIKE $%d OR v.team_summary ILIKE $%d OR v.app_name ILIKE $%d)", n, n, n, n, n))
	}
	if f.From != nil {
		args = append(args, *f.From)
		conds = append(conds, fmt.Sprintf("v.timestamp >= $%d", len(args)))
	}
	if f.To != nil {
		args = append(args, *f.To)
		conds = append(conds, fmt.Sprintf("v.timestamp <= $%d", len(args)))
	}
	whereClause := strings.Join(conds, " AND ")

	var total int64
	if err := p.pool.QueryRow(ctx, `SELECT COUNT(*) FROM voice_assets v WHERE `+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * pageSize
	queryArgs := append(append([]any{}, args...), pageSize, offset)
	query := fmt.Sprintf(`
		SELECT v.id, v.take_id, v.user_id, COALESCE(u.email, ''), COALESCE(u.display_name, ''),
		       v.timestamp, v.source_type, v.audio_path, v.audio_file_id,
		       v.raw_text, v.polished_text, v.corrected_text, v.duration_ms, v.asr_model, v.polish_model,
		       v.metadata, v.memory_status, v.app_name, v.app_bundle,
		       v.personal_memory_status, v.personal_doc_id, v.team_memory_status, v.team_exclude_reason,
		       v.team_summary, v.team_doc_id, v.deleted_at, v.created_at, v.updated_at
		FROM voice_assets v
		LEFT JOIN users u ON u.id = v.user_id
		WHERE %s
		ORDER BY v.timestamp DESC
		LIMIT $%d OFFSET $%d
	`, whereClause, len(args)+1, len(args)+2)

	rows, err := p.pool.Query(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]VoiceAsset, 0)
	for rows.Next() {
		var a VoiceAsset
		var metaBytes []byte
		if err := rows.Scan(
			&a.ID, &a.TakeID, &a.UserID, &a.UserEmail, &a.UserDisplayName,
			&a.Timestamp, &a.SourceType, &a.AudioPath, &a.AudioFileID,
			&a.RawText, &a.PolishedText, &a.CorrectedText, &a.DurationMS, &a.ASRModel, &a.PolishModel,
			&metaBytes, &a.MemoryStatus, &a.AppName, &a.AppBundle,
			&a.PersonalMemoryStatus, &a.PersonalDocID, &a.TeamMemoryStatus, &a.TeamExcludeReason,
			&a.TeamSummary, &a.TeamDocID, &a.DeletedAt, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(metaBytes, &a.Metadata)
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// List returns voice assets for a user (or across all users when userID == nil for admin/Hindsight).
func (p *Pipeline) List(ctx context.Context, userID *uuid.UUID, memoryStatus string, limit int) ([]VoiceAsset, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	items, _, err := p.ListAdminPaged(ctx, AdminListFilter{
		Page:         1,
		PageSize:     limit,
		UserID:       userID,
		MemoryStatus: memoryStatus,
	})
	return items, err
}

func normalizeSourceType(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "voice_memo", "voice":
		return "voice_memo"
	case "recording", "video":
		return "recording"
	default:
		return "dictation"
	}
}

func sanitizeKeySegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return httpx.NewULID()
	}
	return b.String()
}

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
	"github.com/blurt/team-server/internal/projectevents"
	"github.com/blurt/team-server/internal/storage"
)

// Errors returned by MoveToProject.
var (
	ErrTakeNotFound       = errors.New("take not found")
	ErrProjectNotWritable = errors.New("project not writable")
)

// RetractHook is invoked asynchronously when a deleted or excluded voice asset was previously indexed into Hindsight.
type RetractHook func(ctx context.Context, bankID, docID string)

// ProjectWriteCheck reports whether userID may file content into projectID.
// It must answer false (not an error) for a project that does not exist.
type ProjectWriteCheck func(ctx context.Context, userID uuid.UUID, projectID string) bool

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
	ProjectID            *string        `json:"project_id"` // nil = Unassigned
	ProjectName          string         `json:"project_name"`
	ProjectMemoryStatus  string         `json:"project_memory_status"`
	ProjectSummary       string         `json:"project_summary,omitempty"`
	ProjectDocID         string         `json:"project_doc_id,omitempty"`
	DeletedAt            *time.Time     `json:"deleted_at,omitempty"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
}

// ASRArchiveEvent is dispatched asynchronously after an ASR proxy call returns.
type ASRArchiveEvent struct {
	UserID     uuid.UUID
	TakeID     string
	SourceType string
	AudioBytes []byte
	RawText    string
	DurationMS int
	ASRModel   string
	AppName    string
	AppBundle  string
	// ProjectID is the client's current project at take start ("" = Unassigned).
	ProjectID string
	Timestamp time.Time
}

// PolishArchiveEvent is dispatched asynchronously after a polish call returns.
type PolishArchiveEvent struct {
	UserID       uuid.UUID
	TakeID       string
	SourceType   string
	PolishedText string
	PolishModel  string
	AppName      string
	AppBundle    string
	// ProjectID is the client's current project at take start ("" = Unassigned).
	ProjectID      string
	PromptVersion  string
	PolishMode     string
	StructureLevel string
	Timestamp      time.Time
}

// FinalizeInput is sent by clients at take completion or when the user edits a transcript.
type FinalizeInput struct {
	TakeID         string  `json:"take_id"`
	SourceType     string  `json:"source_type,omitempty"`
	RawText        *string `json:"raw_text,omitempty"`
	PolishedText   *string `json:"polished_text,omitempty"`
	CorrectedText  *string `json:"corrected_text,omitempty"`
	ClearCorrected bool    `json:"clear_corrected,omitempty"`
	AudioFileID    *string `json:"audio_file_id,omitempty"`
	AudioPath      *string `json:"audio_path,omitempty"`
	DurationMS     *int    `json:"duration_ms,omitempty"`
	ASRModel       *string `json:"asr_model,omitempty"`
	PolishModel    *string `json:"polish_model,omitempty"`
	AppName        *string `json:"app_name,omitempty"`
	AppBundle      *string `json:"app_bundle,omitempty"`
	// ProjectID is the client's current project at take start. Absent or null
	// leaves the take where it is; a project the speaker cannot write to counts as Unassigned.
	ProjectID *string        `json:"project_id,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	Timestamp *time.Time     `json:"timestamp,omitempty"`
}

// UserSyncQuery filters member dictation history sync queries.
type UserSyncQuery struct {
	HistoryFilter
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
	ProjectID            string // "" = all, "unassigned" = project_id IS NULL, else exact project_id
	SourceType           string
	MemoryStatus         string
	PersonalMemoryStatus string
	ProjectMemoryStatus  string
	Query                string
	From                 *time.Time
	To                   *time.Time
	IncludeDeleted       bool
}

// Pipeline handles non-blocking background archival of audio to OSS, voice_assets upserts,
// multi-device dictation sync, and idempotent full-chain deletion.
type Pipeline struct {
	pool   *pgxpool.Pool
	oss    storage.ObjectStore
	prefix string
	logger *slog.Logger

	mu           sync.RWMutex
	retractHook  RetractHook
	projectWrite ProjectWriteCheck
	events       *projectevents.Recorder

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

// SetRetractHook registers the callback invoked when an indexed voice asset is deleted or corrected.
func (p *Pipeline) SetRetractHook(fn RetractHook) {
	p.mu.Lock()
	p.retractHook = fn
	p.mu.Unlock()
}

// SetProjectAccess registers the write check used to file a take into its project.
// Without it every take lands in Unassigned.
func (p *Pipeline) SetProjectAccess(fn ProjectWriteCheck) {
	p.mu.Lock()
	p.projectWrite = fn
	p.mu.Unlock()
}

// SetEventRecorder registers the recorder for move and delete events.
func (p *Pipeline) SetEventRecorder(rec *projectevents.Recorder) {
	p.mu.Lock()
	p.events = rec
	p.mu.Unlock()
}

func (p *Pipeline) recorder() *projectevents.Recorder {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.events
}

// writableProject returns projectID when userID can write there, else nil (Unassigned).
func (p *Pipeline) writableProject(ctx context.Context, userID uuid.UUID, projectID string) *string {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil
	}
	p.mu.RLock()
	fn := p.projectWrite
	p.mu.RUnlock()
	if fn == nil || !fn(ctx, userID, projectID) {
		return nil
	}
	return &projectID
}

// projectMergeSQL is the ON CONFLICT rule for a take's project: an event that
// names a writable project ($n) files the take there while its project track has
// not started yet and the speaker has not moved it; an event without one never
// takes the take out of its project. Once moved, only another move changes it.
func projectMergeSQL(n int) string {
	return fmt.Sprintf(`
			project_id = CASE WHEN $%[1]d::text IS NOT NULL AND voice_assets.project_moved_at IS NULL
					AND voice_assets.project_memory_status IN ('unassigned', 'pending')
				THEN $%[1]d::text ELSE voice_assets.project_id END,
			project_memory_status = CASE WHEN $%[1]d::text IS NOT NULL AND voice_assets.project_moved_at IS NULL
					AND voice_assets.project_memory_status IN ('unassigned', 'pending')
				THEN 'pending' ELSE voice_assets.project_memory_status END,`, n)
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

func (p *Pipeline) processASR(ctx context.Context, ev ASRArchiveEvent) error {
	if ev.TakeID == "" {
		ev.TakeID = "take-" + httpx.NewULID()
	}
	ev.SourceType = normalizeSourceType(ev.SourceType)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}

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

	projID := p.writableProject(ctx, ev.UserID, ev.ProjectID)
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		p.logger.Error("failed to begin tx for ASR voice_assets", "take_id", ev.TakeID, "err", err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if projID != nil {
		var live int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *projID).Scan(&live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				projID = nil
			} else {
				p.logger.Error("failed to lock project for ASR voice_assets", "take_id", ev.TakeID, "err", err)
				return err
			}
		}
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO voice_assets (
			id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id, raw_text, duration_ms, asr_model,
			memory_status, app_name, app_bundle, personal_memory_status, project_id, project_memory_status
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending', $11, $12, 'pending', $13::text,
			CASE WHEN $13::text IS NULL THEN 'unassigned' ELSE 'pending' END)
		ON CONFLICT (take_id) DO UPDATE SET`+projectMergeSQL(13)+`
			audio_path = CASE WHEN EXCLUDED.audio_path <> '' THEN EXCLUDED.audio_path ELSE voice_assets.audio_path END,
			audio_file_id = COALESCE(EXCLUDED.audio_file_id, voice_assets.audio_file_id),
			raw_text = CASE WHEN EXCLUDED.raw_text <> '' THEN EXCLUDED.raw_text ELSE voice_assets.raw_text END,
			duration_ms = CASE WHEN EXCLUDED.duration_ms > 0 THEN EXCLUDED.duration_ms ELSE voice_assets.duration_ms END,
			asr_model = CASE WHEN EXCLUDED.asr_model <> '' THEN EXCLUDED.asr_model ELSE voice_assets.asr_model END,
			app_name = CASE WHEN EXCLUDED.app_name <> '' THEN EXCLUDED.app_name ELSE voice_assets.app_name END,
			app_bundle = CASE WHEN EXCLUDED.app_bundle <> '' THEN EXCLUDED.app_bundle ELSE voice_assets.app_bundle END,
			updated_at = now()
		WHERE voice_assets.deleted_at IS NULL
	`, httpx.NewULID(), ev.TakeID, ev.UserID, ev.Timestamp, ev.SourceType, audioPath, audioFileID, strings.TrimSpace(ev.RawText), ev.DurationMS, ev.ASRModel, strings.TrimSpace(ev.AppName), strings.TrimSpace(ev.AppBundle),
		projID)
	if err != nil {
		p.logger.Error("failed to upsert voice_assets from ASR", "take_id", ev.TakeID, "err", err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		p.logger.Error("failed to commit voice_assets from ASR", "take_id", ev.TakeID, "err", err)
		return err
	}
	return nil
}

func (p *Pipeline) processPolish(ctx context.Context, ev PolishArchiveEvent) error {
	if ev.TakeID == "" {
		return nil
	}
	ev.SourceType = normalizeSourceType(ev.SourceType)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}

	projID := p.writableProject(ctx, ev.UserID, ev.ProjectID)
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		p.logger.Error("failed to begin tx for polish voice_assets", "take_id", ev.TakeID, "err", err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if projID != nil {
		var live int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *projID).Scan(&live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				projID = nil
			} else {
				p.logger.Error("failed to lock project for polish voice_assets", "take_id", ev.TakeID, "err", err)
				return err
			}
		}
	}

	meta := map[string]any{}
	if v := strings.TrimSpace(ev.PromptVersion); v != "" {
		meta["prompt_version"] = v
	}
	if m := strings.TrimSpace(ev.PolishMode); m != "" {
		meta["polish_mode"] = m
	}
	if l := strings.TrimSpace(ev.StructureLevel); l != "" {
		meta["structure_level"] = l
	}
	metaBytes, _ := json.Marshal(meta)

	_, err = tx.Exec(ctx, `
		INSERT INTO voice_assets (
			id, take_id, user_id, timestamp, source_type, polished_text, polish_model,
			memory_status, app_name, app_bundle, personal_memory_status, project_id, project_memory_status, metadata
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', $8, $9, 'pending', $10::text,
			CASE WHEN $10::text IS NULL THEN 'unassigned' ELSE 'pending' END, $11::jsonb)
		ON CONFLICT (take_id) DO UPDATE SET`+projectMergeSQL(10)+`
			polished_text = CASE WHEN EXCLUDED.polished_text <> '' THEN EXCLUDED.polished_text ELSE voice_assets.polished_text END,
			polish_model = CASE WHEN EXCLUDED.polish_model <> '' THEN EXCLUDED.polish_model ELSE voice_assets.polish_model END,
			app_name = CASE WHEN EXCLUDED.app_name <> '' THEN EXCLUDED.app_name ELSE voice_assets.app_name END,
			app_bundle = CASE WHEN EXCLUDED.app_bundle <> '' THEN EXCLUDED.app_bundle ELSE voice_assets.app_bundle END,
			metadata = COALESCE(voice_assets.metadata, '{}'::jsonb) || EXCLUDED.metadata,
			updated_at = now()
		WHERE voice_assets.deleted_at IS NULL
	`, httpx.NewULID(), ev.TakeID, ev.UserID, ev.Timestamp, ev.SourceType, strings.TrimSpace(ev.PolishedText), ev.PolishModel, strings.TrimSpace(ev.AppName), strings.TrimSpace(ev.AppBundle),
		projID, metaBytes)
	if err != nil {
		p.logger.Error("failed to upsert voice_assets from polish", "take_id", ev.TakeID, "err", err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		p.logger.Error("failed to commit voice_assets from polish", "take_id", ev.TakeID, "err", err)
		return err
	}
	return nil
}

// Finalize updates or creates a finalized voice asset with stitched text, app metadata, or user corrections.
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
	var projectID *string
	if in.ProjectID != nil {
		projectID = p.writableProject(ctx, userID, *in.ProjectID)
	}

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
	asrModel := ""
	if in.ASRModel != nil {
		asrModel = strings.TrimSpace(*in.ASRModel)
	}
	polishModel := ""
	if in.PolishModel != nil {
		polishModel = strings.TrimSpace(*in.PolishModel)
	}

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock the target project row (if any) with FOR SHARE so a concurrent DeleteProject serializes cleanly.
	if projectID != nil {
		var live int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *projectID).Scan(&live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				projectID = nil
			} else {
				return nil, err
			}
		}
	}

	// Check existing doc IDs & project status inside the transaction (FOR UPDATE) if this take already exists.
	var prevPersonalDoc, prevProjectDoc string
	var prevPersonalStatus, prevProjectStatus string
	var prevProjectID *string
	var prevTimestamp time.Time
	_ = tx.QueryRow(ctx, `
		SELECT personal_memory_status, personal_doc_id, project_id, project_memory_status, project_doc_id, timestamp
		FROM voice_assets
		WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
		FOR UPDATE
	`, takeID, userID).Scan(&prevPersonalStatus, &prevPersonalDoc, &prevProjectID, &prevProjectStatus, &prevProjectDoc, &prevTimestamp)

	requeueProject := (in.CorrectedText != nil || in.ClearCorrected) && prevProjectID != nil && prevProjectStatus == "included"
	if requeueProject && (projectID == nil || *projectID != *prevProjectID) {
		var live int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *prevProjectID).Scan(&live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				requeueProject = false
			} else {
				return nil, err
			}
		}
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO voice_assets (
			id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id,
			raw_text, polished_text, corrected_text, duration_ms, metadata, memory_status,
			app_name, app_bundle, personal_memory_status, project_id, project_memory_status,
			asr_model, polish_model
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'pending', $15, $16, 'pending', $17::text,
			CASE WHEN $17::text IS NULL THEN 'unassigned' ELSE 'pending' END, $19, $20)
		ON CONFLICT (take_id) DO UPDATE SET
			project_id = CASE WHEN $17::text IS NOT NULL AND voice_assets.project_moved_at IS NULL
					AND voice_assets.project_memory_status IN ('unassigned', 'pending')
				THEN $17::text ELSE voice_assets.project_id END,
			project_memory_status = CASE
				WHEN $18 AND voice_assets.project_id IS NOT NULL AND voice_assets.project_memory_status = 'included'
					THEN 'pending'
				WHEN $17::text IS NOT NULL AND voice_assets.project_moved_at IS NULL
					AND voice_assets.project_memory_status IN ('unassigned', 'pending')
					THEN 'pending'
				ELSE voice_assets.project_memory_status
			END,
			project_summary = CASE
				WHEN $18 AND voice_assets.project_id IS NOT NULL AND voice_assets.project_memory_status = 'included'
					THEN ''
				ELSE voice_assets.project_summary
			END,
			project_doc_id = CASE
				WHEN $18 AND voice_assets.project_id IS NOT NULL AND voice_assets.project_memory_status = 'included'
					THEN ''
				ELSE voice_assets.project_doc_id
			END,
			source_type = CASE WHEN $5 <> '' THEN $5 ELSE voice_assets.source_type END,
			audio_path = CASE WHEN $6 <> '' THEN $6 ELSE voice_assets.audio_path END,
			audio_file_id = COALESCE($7, voice_assets.audio_file_id),
			raw_text = CASE WHEN $13 THEN $8 ELSE voice_assets.raw_text END,
			polished_text = CASE WHEN $14 THEN $9 ELSE voice_assets.polished_text END,
			corrected_text = CASE WHEN $21 THEN NULL ELSE COALESCE($10, voice_assets.corrected_text) END,
			duration_ms = CASE WHEN $11 > 0 THEN $11 ELSE voice_assets.duration_ms END,
			metadata = voice_assets.metadata || $12,
			app_name = CASE WHEN $15 <> '' THEN $15 ELSE voice_assets.app_name END,
			app_bundle = CASE WHEN $16 <> '' THEN $16 ELSE voice_assets.app_bundle END,
			asr_model = CASE WHEN $19 <> '' THEN $19 ELSE voice_assets.asr_model END,
			polish_model = CASE WHEN $20 <> '' THEN $20 ELSE voice_assets.polish_model END,
			updated_at = now()
		WHERE voice_assets.user_id = $3 AND voice_assets.deleted_at IS NULL
	`, httpx.NewULID(), takeID, userID, ts, sourceType, audioPath, in.AudioFileID, rawVal, polVal, in.CorrectedText, durVal, metaJSON, hasRaw, hasPol, appName, appBundle, projectID, requeueProject, asrModel, polishModel, in.ClearCorrected)
	if err != nil {
		return nil, err
	}

	if requeueProject {
		affectedAt := prevTimestamp
		if affectedAt.IsZero() {
			affectedAt = ts
		}
		if err := p.recorder().Record(ctx, tx, projectevents.Event{
			ProjectID:   *prevProjectID,
			SubjectType: projectevents.SubjectVoice,
			SubjectID:   takeID,
			EventType:   projectevents.Change,
			DocID:       prevProjectDoc,
			AffectedAt:  affectedAt,
		}); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	// If a user corrected or replaced an already-indexed asset, re-index its episode documents asynchronously.
	if in.CorrectedText != nil || in.ClearCorrected {
		if prevPersonalStatus == "indexed" && prevPersonalDoc != "" {
			p.triggerRetract("user_"+userID.String(), prevPersonalDoc)
		}
		if prevProjectID != nil && prevProjectStatus == "included" && prevProjectDoc != "" {
			p.triggerRetract(projectBankID(*prevProjectID), prevProjectDoc)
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
	var personalDocID, projectDocID string
	var projectID *string
	var takenAt time.Time
	var deletedAt *time.Time

	err := p.pool.QueryRow(ctx, `
		SELECT audio_path, audio_file_id, personal_doc_id, project_id, project_doc_id, timestamp, deleted_at
		FROM voice_assets
		WHERE take_id = $1 AND user_id = $2
	`, takeID, userID).Scan(&audioPath, &audioFileID, &personalDocID, &projectID, &projectDocID, &takenAt, &deletedAt)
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
		    project_summary = '',
		    audio_path = '',
		    audio_file_id = NULL,
		    memory_status = 'indexed',
		    personal_memory_status = 'deleted',
		    personal_doc_id = '',
		    project_doc_id = '',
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

	// The project's bank lets go of the take in the next scheduler round.
	if projectID != nil {
		var live int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *projectID).Scan(&live); err == nil {
			if err := p.recorder().Record(ctx, tx, projectevents.Event{
				ProjectID: *projectID, SubjectType: projectevents.SubjectVoice, SubjectID: takeID,
				EventType: projectevents.Delete, DocID: projectDocID, AffectedAt: takenAt,
			}); err != nil {
				return false, err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	if personalDocID != "" {
		p.triggerRetract("user_"+userID.String(), personalDocID)
	}
	return true, nil
}

// MoveToProject moves one of userID's takes into projectID, or to Unassigned when
// projectID is nil or empty. Only the speaker can move a take; a project needs
// write access, Unassigned is always allowed. The take starts its project track
// over (pending in a project, unassigned otherwise) and the move is recorded as
// move_out / move_in events: the old project's bank is cleared by the scheduler,
// the new one gets the take through the episode filter.
func (p *Pipeline) MoveToProject(ctx context.Context, userID uuid.UUID, takeID string, projectID *string) (*VoiceAsset, error) {
	asset, _, err := p.moveToProject(ctx, userID, takeID, projectID)
	return asset, err
}

// moveToProject is MoveToProject that also reports whether the take changed
// project (false when it was already there).
func (p *Pipeline) moveToProject(ctx context.Context, userID uuid.UUID, takeID string, projectID *string) (*VoiceAsset, bool, error) {
	takeID = strings.TrimSpace(takeID)
	var target *string
	if projectID != nil && strings.TrimSpace(*projectID) != "" {
		if target = p.writableProject(ctx, userID, *projectID); target == nil {
			return nil, false, ErrProjectNotWritable
		}
	}

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var current *string
	var docID string
	var takenAt time.Time
	err = tx.QueryRow(ctx, `
		SELECT project_id, project_doc_id, timestamp FROM voice_assets
		WHERE take_id = $1 AND user_id = $2 AND deleted_at IS NULL
		FOR UPDATE
	`, takeID, userID).Scan(&current, &docID, &takenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, ErrTakeNotFound
	}
	if err != nil {
		return nil, false, err
	}
	if (current == nil && target == nil) || (current != nil && target != nil && *current == *target) {
		_ = tx.Rollback(ctx)
		asset, err := p.GetByTakeID(ctx, userID, takeID)
		return asset, false, err
	}

	if target != nil {
		var live int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *target).Scan(&live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, false, ErrProjectNotWritable
			}
			return nil, false, err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE voice_assets
		SET project_id = $3::text,
		    project_memory_status = CASE WHEN $3::text IS NULL THEN 'unassigned' ELSE 'pending' END,
		    project_summary = '',
		    project_doc_id = '',
		    project_moved_at = now(),
		    updated_at = now()
		WHERE take_id = $1 AND user_id = $2
	`, takeID, userID, target); err != nil {
		return nil, false, err
	}
	var events []projectevents.Event
	if current != nil {
		var curLive int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *current).Scan(&curLive); err == nil {
			events = append(events, projectevents.Event{
				ProjectID: *current, SubjectType: projectevents.SubjectVoice, SubjectID: takeID,
				EventType: projectevents.MoveOut, DocID: docID, AffectedAt: takenAt,
			})
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, false, err
		}
	}
	if target != nil {
		events = append(events, projectevents.Event{
			ProjectID: *target, SubjectType: projectevents.SubjectVoice, SubjectID: takeID,
			EventType: projectevents.MoveIn, AffectedAt: takenAt,
		})
	}
	if err := p.recorder().Record(ctx, tx, events...); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	asset, err := p.GetByTakeID(ctx, userID, takeID)
	return asset, true, err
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

// PresignAudioURLAdmin generates a short-lived OSS download URL for any member's
// non-deleted voice asset for the admin console (/api/v1/admin/assets/voice/{take_id}/audio-url).
func (p *Pipeline) PresignAudioURLAdmin(ctx context.Context, takeID string, ttl time.Duration) (string, error) {
	var ownerID uuid.UUID
	var audioPath string
	var audioFileID *string
	err := p.pool.QueryRow(ctx, `
		SELECT user_id, audio_path, audio_file_id
		FROM voice_assets
		WHERE take_id = $1 AND deleted_at IS NULL
	`, strings.TrimSpace(takeID)).Scan(&ownerID, &audioPath, &audioFileID)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(audioPath)
	if key == "" && audioFileID != nil && *audioFileID != "" {
		_ = p.pool.QueryRow(ctx, `SELECT object_key FROM user_files WHERE id = $1 AND user_id = $2`, *audioFileID, ownerID).Scan(&key)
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
		SELECT `+voiceAssetColumns+`
		FROM voice_assets v `+voiceAssetProjectJoin+`
		WHERE v.take_id = $1 AND v.user_id = $2
	`, takeID, userID).Scan(a.scanTargets(&metaBytes)...)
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

	conds, args := q.HistoryFilter.conds([]string{"v.user_id = $1"}, []any{userID})
	if !q.IncludeDeleted {
		conds = append(conds, "v.deleted_at IS NULL")
	}
	if q.AfterUpdatedAt != nil {
		args = append(args, *q.AfterUpdatedAt)
		conds = append(conds, fmt.Sprintf("v.updated_at > $%d", len(args)))
	}
	whereClause := strings.Join(conds, " AND ")

	var total int64
	if err := p.pool.QueryRow(ctx, `SELECT COUNT(*) FROM voice_assets v WHERE `+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	orderBy := "v.timestamp DESC, v.take_id DESC"
	if q.AfterUpdatedAt != nil {
		orderBy = "v.updated_at ASC"
	}
	offset := (page - 1) * pageSize
	queryArgs := append(append([]any{}, args...), pageSize, offset)
	query := fmt.Sprintf(`
		SELECT `+voiceAssetColumns+`
		FROM voice_assets v `+voiceAssetProjectJoin+`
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
		if err := rows.Scan(a.scanTargets(&metaBytes)...); err != nil {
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
	if pid := strings.TrimSpace(f.ProjectID); pid != "" {
		if strings.EqualFold(pid, "unassigned") {
			conds = append(conds, "v.project_id IS NULL")
		} else {
			args = append(args, pid)
			conds = append(conds, fmt.Sprintf("v.project_id = $%d", len(args)))
		}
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
	if ts := strings.TrimSpace(f.ProjectMemoryStatus); ts != "" {
		args = append(args, ts)
		conds = append(conds, fmt.Sprintf("v.project_memory_status = $%d", len(args)))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		args = append(args, "%"+q+"%")
		n := len(args)
		conds = append(conds, fmt.Sprintf("(v.raw_text ILIKE $%d OR v.polished_text ILIKE $%d OR COALESCE(v.corrected_text, '') ILIKE $%d OR v.project_summary ILIKE $%d OR v.app_name ILIKE $%d)", n, n, n, n, n))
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
		SELECT COALESCE(u.email, ''), COALESCE(u.display_name, ''), `+voiceAssetColumns+`
		FROM voice_assets v
		LEFT JOIN users u ON u.id = v.user_id `+voiceAssetProjectJoin+`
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
		if err := rows.Scan(append([]any{&a.UserEmail, &a.UserDisplayName}, a.scanTargets(&metaBytes)...)...); err != nil {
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

// voiceAssetColumns selects one VoiceAsset (alias v, joined with voiceAssetProjectJoin);
// scan it with scanTargets.
const voiceAssetColumns = `v.id, v.take_id, v.user_id, v.timestamp, v.source_type, v.audio_path, v.audio_file_id,
		       v.raw_text, v.polished_text, v.corrected_text, v.duration_ms, v.asr_model, v.polish_model,
		       v.metadata, v.memory_status, v.app_name, v.app_bundle,
		       v.personal_memory_status, v.personal_doc_id, v.project_id, COALESCE(vp.name, ''), v.project_memory_status,
		       v.project_summary, v.project_doc_id, v.deleted_at, v.created_at, v.updated_at`

const voiceAssetProjectJoin = `LEFT JOIN projects vp ON vp.id = v.project_id AND vp.deleted_at IS NULL`

func (a *VoiceAsset) scanTargets(metaBytes *[]byte) []any {
	return []any{
		&a.ID, &a.TakeID, &a.UserID, &a.Timestamp, &a.SourceType, &a.AudioPath, &a.AudioFileID,
		&a.RawText, &a.PolishedText, &a.CorrectedText, &a.DurationMS, &a.ASRModel, &a.PolishModel,
		metaBytes, &a.MemoryStatus, &a.AppName, &a.AppBundle,
		&a.PersonalMemoryStatus, &a.PersonalDocID, &a.ProjectID, &a.ProjectName, &a.ProjectMemoryStatus,
		&a.ProjectSummary, &a.ProjectDocID, &a.DeletedAt, &a.CreatedAt, &a.UpdatedAt,
	}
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

// projectBankID mirrors memory.ProjectBankID (assets cannot import memory).
func projectBankID(projectID string) string { return "project_" + projectID }

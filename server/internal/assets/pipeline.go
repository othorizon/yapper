package assets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/storage"
)

// VoiceAsset represents one enterprise speech asset row (Hindsight-ready).
type VoiceAsset struct {
	ID            string         `json:"id"`
	TakeID        string         `json:"take_id"`
	UserID        uuid.UUID      `json:"user_id"`
	Timestamp     time.Time      `json:"timestamp"`
	SourceType    string         `json:"source_type"`
	AudioPath     string         `json:"audio_path"`
	AudioFileID   *string        `json:"audio_file_id,omitempty"`
	RawText       string         `json:"raw_text"`
	PolishedText  string         `json:"polished_text"`
	CorrectedText *string        `json:"corrected_text,omitempty"`
	DurationMS    int            `json:"duration_ms"`
	ASRModel      string         `json:"asr_model"`
	PolishModel   string         `json:"polish_model"`
	Metadata      map[string]any `json:"metadata"`
	MemoryStatus  string         `json:"memory_status"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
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
	Timestamp  time.Time
}

// PolishArchiveEvent is dispatched asynchronously after a polish proxy call returns.
type PolishArchiveEvent struct {
	UserID       uuid.UUID
	TakeID       string
	SourceType   string
	PolishedText string
	PolishModel  string
	Timestamp    time.Time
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
	Metadata      map[string]any `json:"metadata,omitempty"`
	Timestamp     *time.Time     `json:"timestamp,omitempty"`
}

// Pipeline handles non-blocking background archival of audio to OSS and voice_assets upserts.
type Pipeline struct {
	pool   *pgxpool.Pool
	oss    storage.ObjectStore
	prefix string
	logger *slog.Logger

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
				_, dbErr := p.pool.Exec(ctx, `
					INSERT INTO user_files (id, user_id, category, object_key, filename, sha256, size_bytes, content_type, etag, status, committed_at)
					VALUES ($1, $2, 'asr_audio', $3, $4, $5, $6, 'audio/wav', $7, 'committed', now())
					ON CONFLICT (object_key) DO UPDATE SET etag = EXCLUDED.etag, size_bytes = EXCLUDED.size_bytes, committed_at = now()
					RETURNING id
				`, fid, ev.UserID, key, safeTake+".wav", hex.EncodeToString(sum[:]), int64(len(ev.AudioBytes)), etag)
				if dbErr == nil {
					audioFileID = &fid
				}
			}
		}
	}

	_, err := p.pool.Exec(ctx, `
		INSERT INTO voice_assets (id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id, raw_text, duration_ms, asr_model, memory_status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending')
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
			updated_at = now()
	`, httpx.NewULID(), ev.TakeID, ev.UserID, ev.Timestamp, ev.SourceType, audioPath, audioFileID, strings.TrimSpace(ev.RawText), ev.DurationMS, ev.ASRModel)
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

	_, err := p.pool.Exec(ctx, `
		INSERT INTO voice_assets (id, take_id, user_id, timestamp, source_type, polished_text, polish_model, memory_status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending')
		ON CONFLICT (take_id) DO UPDATE SET
			polished_text = CASE WHEN EXCLUDED.polished_text <> '' THEN EXCLUDED.polished_text ELSE voice_assets.polished_text END,
			polish_model = CASE WHEN EXCLUDED.polish_model <> '' THEN EXCLUDED.polish_model ELSE voice_assets.polish_model END,
			updated_at = now()
	`, httpx.NewULID(), ev.TakeID, ev.UserID, ev.Timestamp, ev.SourceType, strings.TrimSpace(ev.PolishedText), ev.PolishModel)
	if err != nil {
		p.logger.Error("failed to upsert voice_assets from polish", "take_id", ev.TakeID, "err", err)
	}
	return err
}

// Finalize updates or creates a finalized voice asset with stitched text, metadata, or user corrections.
func (p *Pipeline) Finalize(ctx context.Context, userID uuid.UUID, in FinalizeInput) (*VoiceAsset, error) {
	if strings.TrimSpace(in.TakeID) == "" {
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
		INSERT INTO voice_assets (id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id, raw_text, polished_text, corrected_text, duration_ms, metadata, memory_status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'pending')
		ON CONFLICT (take_id) DO UPDATE SET
			source_type = CASE WHEN $5 <> '' THEN $5 ELSE voice_assets.source_type END,
			audio_path = CASE WHEN $6 <> '' THEN $6 ELSE voice_assets.audio_path END,
			audio_file_id = COALESCE($7, voice_assets.audio_file_id),
			raw_text = CASE WHEN $13 THEN $8 ELSE voice_assets.raw_text END,
			polished_text = CASE WHEN $14 THEN $9 ELSE voice_assets.polished_text END,
			corrected_text = COALESCE($10, voice_assets.corrected_text),
			duration_ms = CASE WHEN $11 > 0 THEN $11 ELSE voice_assets.duration_ms END,
			metadata = voice_assets.metadata || $12,
			updated_at = now()
		WHERE voice_assets.user_id = $3
	`, httpx.NewULID(), in.TakeID, userID, ts, sourceType, audioPath, in.AudioFileID, rawVal, polVal, in.CorrectedText, durVal, metaJSON, hasRaw, hasPol)
	if err != nil {
		return nil, err
	}
	return p.GetByTakeID(ctx, userID, in.TakeID)
}

// GetByTakeID retrieves one voice asset owned by userID.
func (p *Pipeline) GetByTakeID(ctx context.Context, userID uuid.UUID, takeID string) (*VoiceAsset, error) {
	var a VoiceAsset
	var metaBytes []byte
	err := p.pool.QueryRow(ctx, `
		SELECT id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id,
		       raw_text, polished_text, corrected_text, duration_ms, asr_model, polish_model,
		       metadata, memory_status, created_at, updated_at
		FROM voice_assets WHERE take_id = $1 AND user_id = $2
	`, takeID, userID).Scan(
		&a.ID, &a.TakeID, &a.UserID, &a.Timestamp, &a.SourceType, &a.AudioPath, &a.AudioFileID,
		&a.RawText, &a.PolishedText, &a.CorrectedText, &a.DurationMS, &a.ASRModel, &a.PolishModel,
		&metaBytes, &a.MemoryStatus, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(metaBytes, &a.Metadata)
	return &a, nil
}

// List returns voice assets for a user (or across all users when userID == nil for admin/Hindsight).
func (p *Pipeline) List(ctx context.Context, userID *uuid.UUID, memoryStatus string, limit int) ([]VoiceAsset, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	args := []any{}
	conds := []string{"1=1"}
	if userID != nil {
		args = append(args, *userID)
		conds = append(conds, fmt.Sprintf("user_id = $%d", len(args)))
	}
	if memoryStatus != "" {
		args = append(args, memoryStatus)
		conds = append(conds, fmt.Sprintf("memory_status = $%d", len(args)))
	}
	args = append(args, limit)
	query := fmt.Sprintf(`
		SELECT id, take_id, user_id, timestamp, source_type, audio_path, audio_file_id,
		       raw_text, polished_text, corrected_text, duration_ms, asr_model, polish_model,
		       metadata, memory_status, created_at, updated_at
		FROM voice_assets
		WHERE %s
		ORDER BY timestamp DESC LIMIT $%d
	`, strings.Join(conds, " AND "), len(args))

	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]VoiceAsset, 0)
	for rows.Next() {
		var a VoiceAsset
		var metaBytes []byte
		if err := rows.Scan(
			&a.ID, &a.TakeID, &a.UserID, &a.Timestamp, &a.SourceType, &a.AudioPath, &a.AudioFileID,
			&a.RawText, &a.PolishedText, &a.CorrectedText, &a.DurationMS, &a.ASRModel, &a.PolishModel,
			&metaBytes, &a.MemoryStatus, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(metaBytes, &a.Metadata)
		out = append(out, a)
	}
	return out, rows.Err()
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

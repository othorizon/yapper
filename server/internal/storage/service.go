package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/httpx"
)

const (
	MaxSinglePartBytes = 16 * 1024 * 1024 // 16 MiB
	MultipartChunkSize = 8 * 1024 * 1024  // 8 MiB
	MaxUploadSizeBytes = 2 << 30          // 2 GiB
)

// FileRecord represents one cloud file metadata row in user_files.
type FileRecord struct {
	ID          string         `json:"id"`
	UserID      uuid.UUID      `json:"user_id"`
	Category    string         `json:"category"`
	ObjectKey   string         `json:"object_key"`
	Filename    string         `json:"filename"`
	SHA256      string         `json:"sha256"`
	SizeBytes   int64          `json:"size_bytes"`
	ContentType string         `json:"content_type"`
	ETag        string         `json:"etag"`
	Status      string         `json:"status"`
	LocalMeta   map[string]any `json:"local_meta,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	CommittedAt *time.Time     `json:"committed_at,omitempty"`
}

// PresignUploadRequest is sent by clients before uploading directly to OSS.
type PresignUploadRequest struct {
	Category    string         `json:"category"` // voice_memo | screenshot | recording | item_media | asr_audio
	Filename    string         `json:"filename"`
	ContentType string         `json:"content_type"`
	SizeBytes   int64          `json:"size_bytes"`
	SHA256      string         `json:"sha256"`
	LocalMeta   map[string]any `json:"local_meta,omitempty"`
}

// PresignedPart describes one multipart chunk upload URL.
type PresignedPart struct {
	PartNumber int    `json:"part_number"`
	UploadURL  string `json:"upload_url"`
	Offset     int64  `json:"offset"`
	Size       int64  `json:"size"`
}

// PresignUploadResponse returns direct OSS upload instructions (or deduplicated hit).
type PresignUploadResponse struct {
	OK           bool              `json:"ok"`
	FileID       string            `json:"file_id"`
	ObjectKey    string            `json:"object_key"`
	Deduplicated bool              `json:"deduplicated"`
	Mode         string            `json:"mode,omitempty"` // "single" | "multipart"
	UploadURL    string            `json:"upload_url,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	UploadID     string            `json:"upload_id,omitempty"`
	ChunkSize    int64             `json:"chunk_size,omitempty"`
	Parts        []PresignedPart   `json:"parts,omitempty"`
	ExpiresInSec int               `json:"expires_in_seconds"`
}

// CommitUploadRequest finalizes a direct OSS upload.
type CommitUploadRequest struct {
	FileID    string          `json:"file_id"`
	ETag      string          `json:"etag,omitempty"`
	SizeBytes int64           `json:"size_bytes,omitempty"`
	Parts     []CompletedPart `json:"parts,omitempty"`
}

// SharedFileChecker reports whether a non-owner user has ACL access to a file via a shared item/project.
type SharedFileChecker func(ctx context.Context, userID uuid.UUID, fileID string) (bool, error)

// Service orchestrates presigned OSS direct uploads, deduplication, and ACL-gated downloads.
type Service struct {
	pool        *pgxpool.Pool
	oss         ObjectStore
	prefix      string
	presignTTL  time.Duration
	sharedCheck SharedFileChecker
}

// NewService constructs a storage service.
func NewService(pool *pgxpool.Pool, oss ObjectStore, prefix string, presignTTL time.Duration) *Service {
	if presignTTL < time.Minute {
		presignTTL = 10 * time.Minute
	}
	return &Service{
		pool:       pool,
		oss:        oss,
		prefix:     strings.Trim(prefix, "/"),
		presignTTL: presignTTL,
	}
}

// SetSharedFileChecker registers the 2-level ACL check callback for shared item attachments.
func (s *Service) SetSharedFileChecker(fn SharedFileChecker) {
	s.sharedCheck = fn
}

// ObjectStore returns the underlying OSS client for internal workers.
func (s *Service) ObjectStore() ObjectStore {
	return s.oss
}

// BuildUserObjectKey constructs a strictly isolated server-controlled key under users/{userID}/...
func (s *Service) BuildUserObjectKey(userID uuid.UUID, category, filename, fileID string, now time.Time) string {
	ext := sanitizeExt(filepath.Ext(filename))
	key := fmt.Sprintf("users/%s/%s/%s/%s%s", userID.String(), category, now.UTC().Format("2006/01"), fileID, ext)
	if s.prefix != "" {
		key = s.prefix + "/" + key
	}
	return key
}

// PresignUpload validates the request, checks SHA-256 deduplication, and returns OSS presigned PUT URL(s).
func (s *Service) PresignUpload(ctx context.Context, userID uuid.UUID, req PresignUploadRequest) (*PresignUploadResponse, error) {
	cat, err := normalizeCategory(req.Category)
	if err != nil {
		return nil, err
	}
	if req.SizeBytes < 0 || req.SizeBytes > MaxUploadSizeBytes {
		return nil, fmt.Errorf("size_bytes out of bounds (0..%d)", MaxUploadSizeBytes)
	}
	sha := strings.ToLower(strings.TrimSpace(req.SHA256))
	if sha != "" {
		var existingID, existingKey string
		err := s.pool.QueryRow(ctx, `
			SELECT id, object_key FROM user_files
			WHERE user_id = $1 AND sha256 = $2 AND status = 'committed'
			LIMIT 1
		`, userID, sha).Scan(&existingID, &existingKey)
		if err == nil {
			return &PresignUploadResponse{
				OK:           true,
				FileID:       existingID,
				ObjectKey:    existingKey,
				Deduplicated: true,
				ExpiresInSec: int(s.presignTTL.Seconds()),
			}, nil
		}
	}

	if s.oss == nil || !s.oss.Configured() {
		return nil, errors.New("OSS storage is not configured on server")
	}

	fileID := httpx.NewULID()
	contentType := strings.TrimSpace(req.ContentType)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	objectKey := s.BuildUserObjectKey(userID, cat, req.Filename, fileID, time.Now().UTC())
	metaBytes, _ := json.Marshal(req.LocalMeta)
	if len(metaBytes) == 0 || string(metaBytes) == "null" {
		metaBytes = []byte("{}")
	}

	resp := &PresignUploadResponse{
		OK:           true,
		FileID:       fileID,
		ObjectKey:    objectKey,
		ExpiresInSec: int(s.presignTTL.Seconds()),
	}

	var uploadID string
	if req.SizeBytes > MaxSinglePartBytes {
		uid, err := s.oss.InitMultipart(ctx, objectKey, contentType)
		if err != nil {
			return nil, fmt.Errorf("init multipart upload: %w", err)
		}
		uploadID = uid
		resp.Mode = "multipart"
		resp.UploadID = uid
		resp.ChunkSize = MultipartChunkSize

		partNum := 1
		for offset := int64(0); offset < req.SizeBytes; offset += MultipartChunkSize {
			sz := int64(MultipartChunkSize)
			if offset+sz > req.SizeBytes {
				sz = req.SizeBytes - offset
			}
			partURL, err := s.oss.PresignUploadPart(objectKey, uid, partNum, s.presignTTL)
			if err != nil {
				return nil, fmt.Errorf("presign part %d: %w", partNum, err)
			}
			resp.Parts = append(resp.Parts, PresignedPart{
				PartNumber: partNum,
				UploadURL:  partURL,
				Offset:     offset,
				Size:       sz,
			})
			partNum++
		}
	} else {
		putURL, headers, err := s.oss.PresignPut(objectKey, contentType, s.presignTTL)
		if err != nil {
			return nil, fmt.Errorf("presign put: %w", err)
		}
		resp.Mode = "single"
		resp.UploadURL = putURL
		resp.Headers = headers
	}

	_, err = s.pool.Exec(ctx, `
		INSERT INTO user_files (id, user_id, category, object_key, filename, sha256, size_bytes, content_type, upload_id, local_meta, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending')
	`, fileID, userID, cat, objectKey, filepath.Base(strings.TrimSpace(req.Filename)), sha, req.SizeBytes, contentType, uploadID, metaBytes)
	if err != nil {
		return nil, fmt.Errorf("record pending file: %w", err)
	}
	return resp, nil
}

// CommitUpload finalizes a direct upload (including OSS CompleteMultipartUpload when multipart) and marks it committed.
func (s *Service) CommitUpload(ctx context.Context, userID uuid.UUID, req CommitUploadRequest) (*FileRecord, error) {
	if strings.TrimSpace(req.FileID) == "" {
		return nil, errors.New("file_id is required")
	}
	var rec FileRecord
	var uploadID string
	var metaBytes []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, category, object_key, filename, sha256, size_bytes, content_type, etag, upload_id, local_meta, status, created_at, committed_at
		FROM user_files WHERE id = $1 AND user_id = $2
	`, req.FileID, userID).Scan(
		&rec.ID, &rec.UserID, &rec.Category, &rec.ObjectKey, &rec.Filename, &rec.SHA256,
		&rec.SizeBytes, &rec.ContentType, &rec.ETag, &uploadID, &metaBytes, &rec.Status, &rec.CreatedAt, &rec.CommittedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrFileNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(metaBytes, &rec.LocalMeta)
	if rec.Status == "committed" {
		return &rec, nil
	}

	etag := strings.Trim(strings.TrimSpace(req.ETag), `"`)
	if uploadID != "" {
		if len(req.Parts) == 0 {
			return nil, errors.New("parts list is required to commit a multipart upload")
		}
		if s.oss == nil || !s.oss.Configured() {
			return nil, errors.New("OSS storage is not configured on server")
		}
		completedETag, err := s.oss.CompleteMultipart(ctx, rec.ObjectKey, uploadID, req.Parts)
		if err != nil {
			return nil, fmt.Errorf("complete multipart upload: %w", err)
		}
		etag = completedETag
	}

	size := rec.SizeBytes
	if req.SizeBytes > 0 {
		size = req.SizeBytes
	}

	var committedAt time.Time
	err = s.pool.QueryRow(ctx, `
		UPDATE user_files
		SET etag = $3, size_bytes = $4, status = 'committed', committed_at = now()
		WHERE id = $1 AND user_id = $2
		RETURNING committed_at
	`, rec.ID, userID, etag, size).Scan(&committedAt)
	if err != nil {
		return nil, err
	}
	rec.ETag = etag
	rec.SizeBytes = size
	rec.Status = "committed"
	rec.CommittedAt = &committedAt
	return &rec, nil
}

// DefaultPresignTTL returns the server's default presign duration.
func (s *Service) DefaultPresignTTL() time.Duration {
	return s.presignTTL
}

// VerifyDownloadAccess checks that fileID exists, is committed, and is accessible by userID
// (as owner or via shared item/project ACL) without issuing a presigned OSS URL.
func (s *Service) VerifyDownloadAccess(ctx context.Context, userID uuid.UUID, fileID string) (*FileRecord, error) {
	rec, err := s.GetFileByID(ctx, fileID)
	if err != nil {
		return nil, err
	}
	if rec.Status != "committed" {
		return nil, ErrFilePending
	}
	if rec.UserID != userID {
		allowed := false
		if s.sharedCheck != nil {
			allowed, err = s.sharedCheck(ctx, userID, fileID)
			if err != nil {
				return nil, err
			}
		}
		if !allowed {
			return nil, ErrFileForbidden
		}
	}
	return rec, nil
}

// PresignDownload checks file ownership or shared project/item ACL and issues a short-lived GET URL.
func (s *Service) PresignDownload(ctx context.Context, userID uuid.UUID, fileID string) (string, *FileRecord, error) {
	return s.PresignDownloadWithTTL(ctx, userID, fileID, s.presignTTL)
}

// PresignDownloadWithTTL checks file ownership or shared project/item ACL and issues a GET URL with a bounded TTL.
func (s *Service) PresignDownloadWithTTL(ctx context.Context, userID uuid.UUID, fileID string, ttl time.Duration) (string, *FileRecord, error) {
	rec, err := s.VerifyDownloadAccess(ctx, userID, fileID)
	if err != nil {
		return "", nil, err
	}
	if s.oss == nil || !s.oss.Configured() {
		return "", nil, errors.New("OSS storage is not configured on server")
	}
	if ttl <= 0 {
		ttl = s.presignTTL
	}
	if ttl < time.Minute {
		ttl = time.Minute
	}
	if ttl > 7*24*time.Hour {
		ttl = 7 * 24 * time.Hour
	}
	u, err := s.oss.PresignGet(rec.ObjectKey, ttl)
	if err != nil {
		return "", nil, err
	}
	return u, rec, nil
}

// PutEphemeralShare uploads a generated hand-off Markdown note under the caller's OSS prefix and returns a presigned GET URL.
func (s *Service) PutEphemeralShare(ctx context.Context, userID uuid.UUID, handoffID string, data []byte, ttl time.Duration) (string, string, error) {
	if s.oss == nil || !s.oss.Configured() {
		return "", "", errors.New("OSS storage is not configured on server")
	}
	if ttl <= 0 {
		ttl = s.presignTTL
	}
	if ttl < time.Minute {
		ttl = time.Minute
	}
	if ttl > 7*24*time.Hour {
		ttl = 7 * 24 * time.Hour
	}
	key := s.BuildUserObjectKey(userID, "handoff", handoffID+".md", handoffID, time.Now().UTC())
	if _, err := s.oss.PutObject(ctx, key, "text/markdown; charset=utf-8", data); err != nil {
		return "", "", fmt.Errorf("upload handoff note: %w", err)
	}
	u, err := s.oss.PresignGet(key, ttl)
	if err != nil {
		return "", "", fmt.Errorf("presign handoff note: %w", err)
	}
	return u, key, nil
}

// GetFileByID fetches one committed/pending file record.
func (s *Service) GetFileByID(ctx context.Context, fileID string) (*FileRecord, error) {
	var rec FileRecord
	var metaBytes []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, category, object_key, filename, sha256, size_bytes, content_type, etag, local_meta, status, created_at, committed_at
		FROM user_files WHERE id = $1
	`, fileID).Scan(
		&rec.ID, &rec.UserID, &rec.Category, &rec.ObjectKey, &rec.Filename, &rec.SHA256,
		&rec.SizeBytes, &rec.ContentType, &rec.ETag, &metaBytes, &rec.Status, &rec.CreatedAt, &rec.CommittedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrFileNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(metaBytes, &rec.LocalMeta)
	return &rec, nil
}

// ListFiles returns a user's committed cloud drive files, optionally filtered by category.
func (s *Service) ListFiles(ctx context.Context, userID uuid.UUID, category string, limit int) ([]FileRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var rows pgx.Rows
	var err error
	if category != "" {
		rows, err = s.pool.Query(ctx, `
			SELECT id, user_id, category, object_key, filename, sha256, size_bytes, content_type, etag, local_meta, status, created_at, committed_at
			FROM user_files WHERE user_id = $1 AND category = $2 AND status = 'committed'
			ORDER BY created_at DESC LIMIT $3
		`, userID, category, limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, user_id, category, object_key, filename, sha256, size_bytes, content_type, etag, local_meta, status, created_at, committed_at
			FROM user_files WHERE user_id = $1 AND status = 'committed'
			ORDER BY created_at DESC LIMIT $2
		`, userID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]FileRecord, 0)
	for rows.Next() {
		var rec FileRecord
		var metaBytes []byte
		if err := rows.Scan(
			&rec.ID, &rec.UserID, &rec.Category, &rec.ObjectKey, &rec.Filename, &rec.SHA256,
			&rec.SizeBytes, &rec.ContentType, &rec.ETag, &metaBytes, &rec.Status, &rec.CreatedAt, &rec.CommittedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(metaBytes, &rec.LocalMeta)
		out = append(out, rec)
	}
	return out, rows.Err()
}

func normalizeCategory(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "voice_memo", "screenshot", "recording", "item_media", "asr_audio":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", fmt.Errorf("unsupported storage category: %q", raw)
	}
}

func sanitizeExt(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if len(ext) > 12 || !strings.HasPrefix(ext, ".") {
		return ""
	}
	for i := 1; i < len(ext); i++ {
		c := ext[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return ""
		}
	}
	return ext
}

var (
	ErrFileNotFound  = errors.New("file not found")
	ErrFileForbidden = errors.New("no permission to access this file")
	ErrFilePending   = errors.New("file upload is not committed yet")
)

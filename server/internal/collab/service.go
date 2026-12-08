package collab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/projectevents"
	"github.com/blurt/team-server/internal/storage"
)

var (
	ErrNotFound            = errors.New("resource not found")
	ErrForbidden           = errors.New("permission denied")
	ErrVersionConflict     = errors.New("item version conflict")
	ErrInvalidInput        = errors.New("invalid input")
	ErrAttachmentsNotReady = errors.New("item attachments are not yet synced to cloud")

	keyRe  = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,4}$`)
	ulidRe = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
)

// ValidK3States lists Blurt's canonical K3 item states.
var ValidK3States = map[string]bool{
	"new":         true,
	"todo":        true,
	"handed_off":  true,
	"in_progress": true,
	"to_verify":   true,
	"done":        true,
	"wontfix":     true,
	"discarded":   true,
}

// ShareEntry represents one member share on a project or item.
type ShareEntry struct {
	TargetUserID uuid.UUID `json:"target_user_id"`
	Email        string    `json:"email"`
	DisplayName  string    `json:"display_name"`
	AvatarURL    string    `json:"avatar_url"`
	Permission   string    `json:"permission"` // "read" | "write"
	SharedBy     uuid.UUID `json:"shared_by"`
	CreatedAt    time.Time `json:"created_at"`
}

// Project represents a cloud lightweight project.
type Project struct {
	ID          string    `json:"id"`
	OwnerID     uuid.UUID `json:"owner_id"`
	OwnerName   string    `json:"owner_name,omitempty"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Visibility  string    `json:"visibility"` // "public" | "invite_only" | "private"
	Permission  string    `json:"permission"` // "owner" | "write" | "read"
	// DailyReportEnabled is the owner's switch for the project daily report.
	DailyReportEnabled bool `json:"daily_report_enabled"`
	// OverviewEnabled is the owner's switch for the project overview (mental model).
	OverviewEnabled bool      `json:"overview_enabled"`
	OpenItems       int       `json:"open_items"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// AttachmentRef links an OSS file_id (screenshot, frame, voice memo, attachment) to an item.
type AttachmentRef struct {
	FileID      string  `json:"file_id"`
	Kind        string  `json:"kind,omitempty"` // "frame" | "clip" | "voice" | "file"
	Filename    string  `json:"filename,omitempty"`
	Caption     string  `json:"caption,omitempty"`
	TimeSec     float64 `json:"t,omitempty"`
	Text        string  `json:"text,omitempty"`
	Note        string  `json:"note,omitempty"`
	VoiceFileID string  `json:"voice_file_id,omitempty"`
}

// Item represents a cloud collaborative Blurt item.
type Item struct {
	ID          string          `json:"id"`
	ProjectID   *string         `json:"project_id,omitempty"`
	ProjectName string          `json:"project_name,omitempty"`
	ProjectKey  string          `json:"project_key,omitempty"`
	OwnerID     uuid.UUID       `json:"owner_id"`
	OwnerName   string          `json:"owner_name,omitempty"`
	ItemCode    string          `json:"item_code"`
	Visibility  string          `json:"visibility"`
	Permission  string          `json:"permission"` // "owner" | "write" | "read"
	Kind        string          `json:"kind"`
	State       string          `json:"state"`
	Title       string          `json:"title"`
	BodyMD      string          `json:"body_md"`
	Quote       string          `json:"quote"`
	Severity    string          `json:"severity"`
	Attachments []AttachmentRef `json:"attachments"`
	WorkMeta    map[string]any  `json:"work_meta"`
	SourceMeta  map[string]any  `json:"source_meta"`
	Version     int             `json:"version"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// ItemChangeHook is notified asynchronously when an item is created, updated, deleted, or its shares change.
// The bank of a project the item left is cleared by the scheduler from the recorded events.
type ItemChangeHook func(itemID string, deleted bool)

// ProjectChangeHook is notified asynchronously when who can see a project changes (visibility or invitations).
type ProjectChangeHook func(projectID string)

// OverviewEnabledHook is called when a project's overview switch is turned on so
// its mental model can be created in the project's memory bank.
type OverviewEnabledHook func(ctx context.Context, projectID, projectName string)

// ProjectDeletedHook is called after a project's deletion commits, to purge its
// memory bank.
type ProjectDeletedHook func(projectID string)

// Service manages cloud projects, items, and two-level ACL sharing.
type Service struct {
	pool              *pgxpool.Pool
	storage           *storage.Service
	auth              *auth.Service
	publicBaseURL     string
	publicBaseURLFunc func() string
	handoffTokenTTL   time.Duration
	onItemChange      ItemChangeHook
	onProjectChange   ProjectChangeHook
	onOverviewEnabled OverviewEnabledHook
	onProjectDeleted  ProjectDeletedHook
	events            *projectevents.Recorder
}

// SetOverviewEnabledHook registers the hook called when overview_enabled turns on.
func (s *Service) SetOverviewEnabledHook(fn OverviewEnabledHook) {
	s.onOverviewEnabled = fn
}

// SetProjectDeletedHook registers the hook called after a project is deleted.
func (s *Service) SetProjectDeletedHook(fn ProjectDeletedHook) {
	s.onProjectDeleted = fn
}

// SetEventRecorder registers the recorder for item change, move and delete events.
func (s *Service) SetEventRecorder(rec *projectevents.Recorder) {
	s.events = rec
}

// NewService constructs a collaboration service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// SetStorage attaches the storage service for cloud hand-off note publishing and presigned attachment links.
func (s *Service) SetStorage(st *storage.Service) {
	s.storage = st
}

// SetHandoffConfig wires scoped temporary hand-off token issuance and public API base URL.
func (s *Service) SetHandoffConfig(authSvc *auth.Service, publicBaseURL string, tokenTTL time.Duration) {
	s.auth = authSvc
	s.publicBaseURL = strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
	s.handoffTokenTTL = tokenTTL
}

// SetPublicBaseURLFunc installs a dynamic public base URL getter (used when config updates after router wiring).
func (s *Service) SetPublicBaseURLFunc(fn func() string) {
	s.publicBaseURLFunc = fn
}

func (s *Service) effectivePublicBaseURL() string {
	if s.publicBaseURLFunc != nil {
		if u := strings.TrimRight(strings.TrimSpace(s.publicBaseURLFunc()), "/"); u != "" {
			return u
		}
	}
	return s.publicBaseURL
}

// SetMemoryHooks registers callbacks invoked when items or project shares mutate.
func (s *Service) SetMemoryHooks(onItem ItemChangeHook, onProject ProjectChangeHook) {
	s.onItemChange = onItem
	s.onProjectChange = onProject
}

func (s *Service) notifyItem(itemID string, deleted bool) {
	if s.onItemChange != nil && itemID != "" {
		s.onItemChange(itemID, deleted)
	}
}

func (s *Service) notifyProject(projectID string) {
	if s.onProjectChange != nil && projectID != "" {
		s.onProjectChange(projectID)
	}
}

// CreateProjectInput creates a cloud project; Visibility defaults to private.
type CreateProjectInput struct {
	Name               string `json:"name"`
	Key                string `json:"key"`
	Description        string `json:"description"`
	Visibility         string `json:"visibility,omitempty"` // "public" | "invite_only" | "private"
	DailyReportEnabled bool   `json:"daily_report_enabled,omitempty"`
	OverviewEnabled    bool   `json:"overview_enabled,omitempty"`
}

// CreateProject creates a new project owned by userID with the chosen visibility (private by default).
func (s *Service) CreateProject(ctx context.Context, userID uuid.UUID, in CreateProjectInput) (*Project, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	key := strings.ToUpper(strings.TrimSpace(in.Key))
	if key == "" {
		key = deriveProjectKey(name)
	}
	if !keyRe.MatchString(key) || key == "IN" {
		return nil, fmt.Errorf("%w: project key must match [A-Z][A-Z0-9]{1,4} and not be IN", ErrInvalidInput)
	}
	visibility := strings.TrimSpace(in.Visibility)
	if visibility == "" {
		visibility = string(VisibilityPrivate)
	}
	if !ValidVisibility(visibility) {
		return nil, fmt.Errorf("%w: visibility must be public, invite_only or private", ErrInvalidInput)
	}
	id := httpx.NewULID()
	var p Project
	err := s.pool.QueryRow(ctx, `
		INSERT INTO projects (id, owner_id, key, name, description, visibility, daily_report_enabled, overview_enabled)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, owner_id, key, name, description, visibility, daily_report_enabled, overview_enabled, created_at, updated_at
	`, id, userID, key, name, strings.TrimSpace(in.Description), visibility, in.DailyReportEnabled, in.OverviewEnabled).Scan(
		&p.ID, &p.OwnerID, &p.Key, &p.Name, &p.Description, &p.Visibility, &p.DailyReportEnabled, &p.OverviewEnabled, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	p.Permission = AccessOwner.String()
	if p.OverviewEnabled && s.onOverviewEnabled != nil {
		s.onOverviewEnabled(ctx, p.ID, p.Name)
	}
	return &p, nil
}

// ListProjects returns all projects userID can read: their own, every public project,
// and invite-only projects they were invited to.
func (s *Service) ListProjects(ctx context.Context, userID uuid.UUID) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, owner_id, owner_name, key, name, description, visibility, daily_report_enabled, overview_enabled, perm, open_items, created_at, updated_at
		FROM (
		  SELECT p.id, p.owner_id, u.display_name AS owner_name, p.key, p.name, p.description, p.visibility, p.daily_report_enabled, p.overview_enabled,
		         `+projectPermissionSQL("p", "$1")+` AS perm,
		         (SELECT count(*) FROM items i WHERE i.project_id = p.id AND i.deleted_at IS NULL AND i.state NOT IN ('done','wontfix','discarded')) AS open_items,
		         p.created_at, p.updated_at
		  FROM projects p
		  JOIN users u ON u.id = p.owner_id
		  WHERE p.deleted_at IS NULL
		) visible
		WHERE perm <> 'none'
		ORDER BY (owner_id = $1) DESC, updated_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Project, 0)
	for rows.Next() {
		var p Project
		if err := rows.Scan(
			&p.ID, &p.OwnerID, &p.OwnerName, &p.Key, &p.Name, &p.Description, &p.Visibility,
			&p.DailyReportEnabled, &p.OverviewEnabled, &p.Permission, &p.OpenItems, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListAllProjects returns every non-deleted project regardless of visibility for
// the admin console (/api/v1/admin/projects). Member routes must never call this.
func (s *Service) ListAllProjects(ctx context.Context) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.owner_id, COALESCE(NULLIF(u.display_name, ''), u.email, '') AS owner_name,
		       p.key, p.name, p.description, p.visibility, p.daily_report_enabled, p.overview_enabled,
		       (SELECT count(*) FROM items i WHERE i.project_id = p.id AND i.deleted_at IS NULL AND i.state NOT IN ('done','wontfix','discarded')) AS open_items,
		       p.created_at, p.updated_at
		FROM projects p
		JOIN users u ON u.id = p.owner_id
		WHERE p.deleted_at IS NULL
		ORDER BY p.updated_at DESC, p.created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Project, 0)
	for rows.Next() {
		var p Project
		if err := rows.Scan(
			&p.ID, &p.OwnerID, &p.OwnerName, &p.Key, &p.Name, &p.Description, &p.Visibility,
			&p.DailyReportEnabled, &p.OverviewEnabled, &p.OpenItems, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		p.Permission = "admin"
		out = append(out, p)
	}
	return out, rows.Err()
}

// ConfirmRequiredError is returned when a change would let more people see a
// project's existing content and the caller has not confirmed it yet.
type ConfirmRequiredError struct {
	Affected int // entries in the project that more people would see
}

func (e *ConfirmRequiredError) Error() string {
	return fmt.Sprintf("confirm required: %d existing entries will be visible to more people", e.Affected)
}

// UpdateProjectInput updates project settings (owner only). Widening the visibility
// needs Confirm; without it UpdateProject returns *ConfirmRequiredError and changes nothing.
type UpdateProjectInput struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	Visibility  *string `json:"visibility,omitempty"` // "public" | "invite_only" | "private"
	// DailyReportEnabled turns the project daily report on or off.
	DailyReportEnabled *bool `json:"daily_report_enabled,omitempty"`
	// OverviewEnabled turns the project overview (mental model) on or off.
	OverviewEnabled *bool `json:"overview_enabled,omitempty"`
	Confirm         bool  `json:"confirm,omitempty"`
}

// UpdateProject updates a project's name, description, visibility or feature switches (owner only).
func (s *Service) UpdateProject(ctx context.Context, userID uuid.UUID, projectID string, in UpdateProjectInput) (*Project, error) {
	acc, err := s.ResolveProjectAccess(ctx, userID, projectID)
	if err != nil {
		return nil, err
	}
	if !acc.IsOwner() {
		return nil, ErrForbidden
	}
	if in.Visibility != nil {
		v := strings.TrimSpace(*in.Visibility)
		if !ValidVisibility(v) {
			return nil, fmt.Errorf("%w: visibility must be public, invite_only or private", ErrInvalidInput)
		}
		in.Visibility = &v
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var current string
	var prevOverview bool
	if err := tx.QueryRow(ctx, `SELECT visibility, overview_enabled FROM projects WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, projectID).Scan(&current, &prevOverview); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	visibilityChanged := in.Visibility != nil && *in.Visibility != current
	if visibilityChanged && widensVisibility(Visibility(current), Visibility(*in.Visibility)) && !in.Confirm {
		n, err := countProjectContent(ctx, tx, projectID)
		if err != nil {
			return nil, err
		}
		return nil, &ConfirmRequiredError{Affected: n}
	}

	var p Project
	err = tx.QueryRow(ctx, `
		UPDATE projects
		SET name = COALESCE($2, name),
		    description = COALESCE($3, description),
		    visibility = COALESCE($4, visibility),
		    daily_report_enabled = COALESCE($5, daily_report_enabled),
		    overview_enabled = COALESCE($6, overview_enabled),
		    updated_at = now()
		WHERE id = $1 AND deleted_at IS NULL
		RETURNING id, owner_id, key, name, description, visibility, daily_report_enabled, overview_enabled, created_at, updated_at
	`, projectID, in.Name, in.Description, in.Visibility, in.DailyReportEnabled, in.OverviewEnabled).Scan(
		&p.ID, &p.OwnerID, &p.Key, &p.Name, &p.Description, &p.Visibility, &p.DailyReportEnabled, &p.OverviewEnabled, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	p.Permission = AccessOwner.String()
	if visibilityChanged {
		s.notifyProject(projectID)
	}
	if p.OverviewEnabled && !prevOverview && s.onOverviewEnabled != nil {
		s.onOverviewEnabled(ctx, p.ID, p.Name)
	}
	return &p, nil
}

// countProjectContent counts the entries a project holds that its readers can see:
// items, daily reports, project notes and dictations whose work content is (or will be) in the
// project. Dictations the work filter left out are not counted: readers never see
// them.
func countProjectContent(ctx context.Context, q pgx.Tx, projectID string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM items WHERE project_id = $1 AND deleted_at IS NULL)
		     + (SELECT count(*) FROM daily_reports WHERE project_id = $1)
		     + (SELECT count(*) FROM memory_notes WHERE project_id = $1 AND deleted_at IS NULL)
		     + (SELECT count(*) FROM voice_assets
		        WHERE project_id = $1 AND deleted_at IS NULL
		          AND project_memory_status IN ('pending', 'processing', 'included'))
	`, projectID).Scan(&n)
	return n, err
}

// DeleteProject soft-deletes a project (owner only). In one transaction:
//   - its dictations go back to their speakers' Unassigned, with the project memory
//     fields reset; text, audio and personal memory stay;
//   - its items go back to their owners' Unassigned (version + 1), keeping
//     attachments and direct shares;
//   - its notes are soft-deleted; its daily reports, report citations, events,
//     overview state, invitations and team vocabulary sources are deleted (soft
//     deletion doesn't fire the ON DELETE CASCADEs);
//   - both switches are turned off and the project is marked deleted.
//
// After commit, the moved items are re-synced (directly shared ones land in
// shared_items) and the project's memory bank is purged (overview cleared, bank
// deleted); a purge that fails is retried by the scheduler.
func (s *Service) DeleteProject(ctx context.Context, userID uuid.UUID, projectID string) error {
	acc, err := s.ResolveProjectAccess(ctx, userID, projectID)
	if err != nil {
		return err
	}
	if !acc.IsOwner() {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock the row so two deletes (or a delete and an edit) don't interleave.
	var live bool
	if err := tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM projects WHERE id = $1 FOR UPDATE`, projectID).Scan(&live); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if !live {
		return ErrNotFound
	}

	if _, err := tx.Exec(ctx, `
		UPDATE voice_assets
		SET project_id = NULL, project_memory_status = 'unassigned', project_summary = '', project_doc_id = '', updated_at = now()
		WHERE project_id = $1 AND deleted_at IS NULL
	`, projectID); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		UPDATE items SET project_id = NULL, version = version + 1, updated_at = now()
		WHERE project_id = $1 AND deleted_at IS NULL
		RETURNING id
	`, projectID)
	if err != nil {
		return err
	}
	var movedItems []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		movedItems = append(movedItems, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, q := range []string{
		`UPDATE memory_notes SET deleted_at = now(), updated_at = now() WHERE project_id = $1 AND deleted_at IS NULL`,
		`DELETE FROM daily_report_references WHERE project_id = $1`,
		`DELETE FROM daily_reports WHERE project_id = $1`,
		`DELETE FROM project_report_events WHERE project_id = $1`,
		`DELETE FROM mental_model_states WHERE project_id = $1`,
		`DELETE FROM project_shares WHERE project_id = $1`,
		`DELETE FROM vocab_term_sources WHERE project_id = $1`,
		`UPDATE projects SET daily_report_enabled = false, overview_enabled = false, deleted_at = now(), updated_at = now() WHERE id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, projectID); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	for _, id := range movedItems {
		s.notifyItem(id, false)
	}
	if s.onProjectDeleted != nil {
		s.onProjectDeleted(projectID)
	}
	return nil
}

// UpsertProjectShare invites a member to a project as a viewer (read) or editor (write), owner only.
// The invitation is kept whatever the visibility, but only takes effect while the project is invite_only.
func (s *Service) UpsertProjectShare(ctx context.Context, ownerID uuid.UUID, projectID string, targetUserID uuid.UUID, permission string) error {
	if permission != "read" && permission != "write" {
		return fmt.Errorf("%w: permission must be read or write", ErrInvalidInput)
	}
	if ownerID == targetUserID {
		return fmt.Errorf("%w: cannot share with yourself", ErrInvalidInput)
	}
	acc, err := s.ResolveProjectAccess(ctx, ownerID, projectID)
	if err != nil {
		return err
	}
	if !acc.IsOwner() {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var live int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, projectID).Scan(&live); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO project_shares (project_id, target_user_id, permission, shared_by)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (project_id, target_user_id) DO UPDATE SET permission = EXCLUDED.permission, shared_by = EXCLUDED.shared_by
	`, projectID, targetUserID, permission, ownerID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE projects SET updated_at = now() WHERE id = $1`, projectID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.notifyProject(projectID)
	return nil
}

// RemoveProjectShare revokes a member's invitation to a project. Visibility is left as the owner set it.
func (s *Service) RemoveProjectShare(ctx context.Context, ownerID uuid.UUID, projectID string, targetUserID uuid.UUID) error {
	acc, err := s.ResolveProjectAccess(ctx, ownerID, projectID)
	if err != nil {
		return err
	}
	if !acc.IsOwner() {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var live int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, projectID).Scan(&live); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	if _, err := tx.Exec(ctx, `DELETE FROM project_shares WHERE project_id = $1 AND target_user_id = $2`, projectID, targetUserID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE projects SET updated_at = now() WHERE id = $1`, projectID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.notifyProject(projectID)
	return nil
}

// ListProjectShares returns all shares on a project (owner or member with read access).
func (s *Service) ListProjectShares(ctx context.Context, userID uuid.UUID, projectID string) ([]ShareEntry, error) {
	acc, err := s.ResolveProjectAccess(ctx, userID, projectID)
	if err != nil {
		return nil, err
	}
	if !acc.CanRead() {
		return nil, ErrForbidden
	}
	rows, err := s.pool.Query(ctx, `
		SELECT ps.target_user_id, u.email, u.display_name, u.avatar_url, ps.permission, ps.shared_by, ps.created_at
		FROM project_shares ps JOIN users u ON u.id = ps.target_user_id
		WHERE ps.project_id = $1 ORDER BY ps.created_at ASC
	`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ShareEntry, 0)
	for rows.Next() {
		var e ShareEntry
		if err := rows.Scan(&e.TargetUserID, &e.Email, &e.DisplayName, &e.AvatarURL, &e.Permission, &e.SharedBy, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CreateItemInput creates a private item (in inbox or in a project where user has write/owner access).
type CreateItemInput struct {
	ID          string          `json:"id,omitempty"`
	ProjectID   *string         `json:"project_id,omitempty"`
	Kind        string          `json:"kind,omitempty"`
	State       string          `json:"state,omitempty"`
	Title       string          `json:"title"`
	BodyMD      string          `json:"body_md,omitempty"`
	Quote       string          `json:"quote,omitempty"`
	Severity    string          `json:"severity,omitempty"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
	SourceMeta  map[string]any  `json:"source_meta,omitempty"`
}

// CreateItem inserts a new private item into cloud DB.
func (s *Service) CreateItem(ctx context.Context, userID uuid.UUID, in CreateItemInput) (*Item, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, fmt.Errorf("%w: title is required", ErrInvalidInput)
	}
	id := strings.ToUpper(strings.TrimSpace(in.ID))
	if id != "" {
		if !ulidRe.MatchString(id) {
			return nil, fmt.Errorf("%w: invalid item id format", ErrInvalidInput)
		}
		var existingOwner uuid.UUID
		var deletedAt *time.Time
		err := s.pool.QueryRow(ctx, `SELECT owner_id, deleted_at FROM items WHERE id = $1`, id).Scan(&existingOwner, &deletedAt)
		if err == nil {
			if existingOwner == userID && deletedAt == nil {
				return s.GetItem(ctx, userID, id)
			}
			return nil, ErrForbidden
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	} else {
		id = httpx.NewULID()
	}

	var projID *string
	itemPrefix := "IN"
	if in.ProjectID != nil && strings.TrimSpace(*in.ProjectID) != "" && *in.ProjectID != "inbox" {
		pid := strings.TrimSpace(*in.ProjectID)
		acc, err := s.ResolveProjectAccess(ctx, userID, pid)
		if err != nil {
			return nil, err
		}
		if !acc.CanWrite() {
			return nil, ErrForbidden
		}
		projID = &pid
	}

	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = "note"
	}
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = "new"
	}
	if !ValidK3States[state] {
		return nil, fmt.Errorf("%w: invalid state %q", ErrInvalidInput, state)
	}

	atts := normalizeAttachments(in.Attachments)
	if err := s.validateAttachmentOwnership(ctx, userID, atts, nil); err != nil {
		return nil, err
	}

	attBytes, _ := json.Marshal(atts)
	srcBytes, _ := json.Marshal(nonNilMap(in.SourceMeta))

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if projID != nil {
		if err := tx.QueryRow(ctx, `SELECT key FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *projID).Scan(&itemPrefix); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, err
		}
	}
	itemCode := fmt.Sprintf("%s-%s", itemPrefix, id[len(id)-5:])
	if _, err := tx.Exec(ctx, `
		INSERT INTO items (id, project_id, owner_id, item_code, visibility, kind, state, title, body_md, quote, severity, attachments, source_meta)
		VALUES ($1, $2, $3, $4, 'private', $5, $6, $7, $8, $9, $10, $11, $12)
	`, id, projID, userID, itemCode, kind, state, title, in.BodyMD, in.Quote, in.Severity, attBytes, srcBytes); err != nil {
		return nil, err
	}
	if projID != nil {
		if err := s.events.Record(ctx, tx, itemEvent(*projID, id, projectevents.Change, time.Now())); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.notifyItem(id, false)
	return s.GetItem(ctx, userID, id)
}

// ListItemsQuery filters visible items for a user.
type ListItemsQuery struct {
	Scope            string   // "mine" | "shared" | "all"
	ProjectID        string   // "" | "inbox" | "<ulid>"
	States           []string // optional state filter
	Kinds            []string // optional kind filter
	Query            string   // optional text search
	IncludeDiscarded bool     // when true and States is empty, include discarded items
	Limit            int
}

// ListItems lists all items visible to userID across personal and shared projects/items.
func (s *Service) ListItems(ctx context.Context, userID uuid.UUID, q ListItemsQuery) ([]Item, error) {
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 200
	}
	args := []any{userID}
	conds := []string{`i.deleted_at IS NULL`}

	switch strings.ToLower(strings.TrimSpace(q.Scope)) {
	case "mine":
		conds = append(conds, `i.owner_id = $1`)
	case "shared":
		conds = append(conds, `i.owner_id <> $1 AND (ish.target_user_id = $1 OR pa.perm <> 'none')`)
	default:
		conds = append(conds, `(i.owner_id = $1 OR ish.target_user_id = $1 OR pa.perm <> 'none')`)
	}

	if q.ProjectID == "inbox" {
		conds = append(conds, `i.project_id IS NULL`)
	} else if q.ProjectID != "" {
		args = append(args, q.ProjectID)
		conds = append(conds, fmt.Sprintf(`i.project_id = $%d`, len(args)))
	}
	if len(q.States) > 0 {
		args = append(args, q.States)
		conds = append(conds, fmt.Sprintf(`i.state = ANY($%d)`, len(args)))
	} else if !q.IncludeDiscarded {
		conds = append(conds, `i.state <> 'discarded'`)
	}
	if len(q.Kinds) > 0 {
		args = append(args, q.Kinds)
		conds = append(conds, fmt.Sprintf(`i.kind = ANY($%d)`, len(args)))
	}
	if s := strings.TrimSpace(q.Query); s != "" {
		args = append(args, "%"+escapeLikePattern(s)+"%")
		n := len(args)
		conds = append(conds, fmt.Sprintf(`(i.title ILIKE $%d ESCAPE '\' OR i.body_md ILIKE $%d ESCAPE '\' OR i.quote ILIKE $%d ESCAPE '\' OR i.item_code ILIKE $%d ESCAPE '\')`, n, n, n, n))
	}
	args = append(args, q.Limit)

	sqlQuery := fmt.Sprintf(`
		SELECT i.id, i.project_id, COALESCE(p.name, ''), COALESCE(p.key, 'IN'),
		       i.owner_id, u.display_name, i.item_code, i.visibility,
		       CASE
		         WHEN i.owner_id = $1 THEN 'owner'
		         WHEN ish.permission = 'write' OR pa.perm IN ('write', 'owner') THEN 'write'
		         WHEN ish.permission = 'read' OR pa.perm = 'read' THEN 'read'
		         ELSE 'none'
		       END AS perm,
		       i.kind, i.state, i.title, i.body_md, i.quote, i.severity,
		       i.attachments, i.work_meta, i.source_meta, i.version, i.created_at, i.updated_at
		FROM items i
		JOIN users u ON u.id = i.owner_id
		LEFT JOIN projects p ON p.id = i.project_id AND p.deleted_at IS NULL
		LEFT JOIN LATERAL (SELECT %s AS perm) pa ON true
		LEFT JOIN item_shares ish ON ish.item_id = i.id AND ish.target_user_id = $1
		WHERE %s
		ORDER BY i.updated_at DESC
		LIMIT $%d
	`, projectPermissionSQL("p", "$1"), strings.Join(conds, " AND "), len(args))

	rows, err := s.pool.Query(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Item, 0)
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		sanitizeItemForViewer(it)
		out = append(out, *it)
	}
	return out, rows.Err()
}

// sanitizeItemForViewer strips owner-only session media pointers when the viewer is not the item owner.
func sanitizeItemForViewer(it *Item) {
	if it == nil || it.Permission == "owner" || len(it.SourceMeta) == 0 {
		return
	}
	delete(it.SourceMeta, "source_video_file_id")
}

// GetItem fetches one item if userID has read access.
func (s *Service) GetItem(ctx context.Context, userID uuid.UUID, itemID string) (*Item, error) {
	acc, err := s.ResolveItemAccess(ctx, userID, itemID)
	if err != nil {
		return nil, err
	}
	if !acc.CanRead() {
		return nil, ErrForbidden
	}
	row := s.pool.QueryRow(ctx, `
		SELECT i.id, i.project_id, COALESCE(p.name, ''), COALESCE(p.key, 'IN'),
		       i.owner_id, u.display_name, i.item_code, i.visibility, $2::text AS perm,
		       i.kind, i.state, i.title, i.body_md, i.quote, i.severity,
		       i.attachments, i.work_meta, i.source_meta, i.version, i.created_at, i.updated_at
		FROM items i
		JOIN users u ON u.id = i.owner_id
		LEFT JOIN projects p ON p.id = i.project_id AND p.deleted_at IS NULL
		WHERE i.id = $1 AND i.deleted_at IS NULL
	`, itemID, acc.String())
	it, err := scanItem(row)
	if err != nil {
		return nil, err
	}
	sanitizeItemForViewer(it)
	return it, nil
}

// UpdateItemInput patches an item with optional optimistic concurrency check.
type UpdateItemInput struct {
	ExpectedVersion *int             `json:"expected_version,omitempty"`
	ProjectID       *string          `json:"project_id,omitempty"` // "" or "inbox" moves to inbox (owner only)
	Kind            *string          `json:"kind,omitempty"`
	State           *string          `json:"state,omitempty"`
	Title           *string          `json:"title,omitempty"`
	BodyMD          *string          `json:"body_md,omitempty"`
	Quote           *string          `json:"quote,omitempty"`
	Severity        *string          `json:"severity,omitempty"`
	Attachments     *[]AttachmentRef `json:"attachments,omitempty"`
	WorkMeta        map[string]any   `json:"work_meta,omitempty"`
	SourceMeta      map[string]any   `json:"source_meta,omitempty"`
}

// itemEvent is a project event about item itemID.
func itemEvent(projectID, itemID, eventType string, at time.Time) projectevents.Event {
	return projectevents.Event{
		ProjectID: projectID, SubjectType: projectevents.SubjectItem, SubjectID: itemID,
		EventType: eventType, DocID: "item_" + itemID, AffectedAt: at,
	}
}

// canMoveItem reports whether userID may move the item: its owner, or the owner
// of the project it is in. Other writers only edit content and state.
func (s *Service) canMoveItem(ctx context.Context, userID uuid.UUID, acc AccessLevel, it *Item) (bool, error) {
	if acc.IsOwner() {
		return true, nil
	}
	if it.ProjectID == nil {
		return false, nil
	}
	pAcc, err := s.ResolveProjectAccess(ctx, userID, *it.ProjectID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return pAcc.IsOwner(), err
}

// UpdateItem edits an item (requires write or owner access). Moving it to another
// project or Unassigned requires being the item's owner or its project's owner,
// plus write access to the target project. Changes inside a project are recorded
// as change events; a move as move_out / move_in.
func (s *Service) UpdateItem(ctx context.Context, userID uuid.UUID, itemID string, in UpdateItemInput) (*Item, error) {
	acc, err := s.ResolveItemAccess(ctx, userID, itemID)
	if err != nil {
		return nil, err
	}
	if !acc.CanWrite() {
		return nil, ErrForbidden
	}
	cur, err := s.GetItem(ctx, userID, itemID)
	if err != nil {
		return nil, err
	}
	if in.ExpectedVersion != nil && *in.ExpectedVersion != cur.Version {
		return nil, ErrVersionConflict
	}

	projID := cur.ProjectID
	if in.ProjectID != nil {
		target := strings.TrimSpace(*in.ProjectID)
		if target == "inbox" {
			target = ""
		}
		curID := ""
		if cur.ProjectID != nil {
			curID = *cur.ProjectID
		}
		if target != curID {
			ok, err := s.canMoveItem(ctx, userID, acc, cur)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, ErrForbidden
			}
		}
		if target == "" {
			projID = nil
		} else if target != curID {
			pAcc, err := s.ResolveProjectAccess(ctx, userID, target)
			if err != nil {
				return nil, err
			}
			if !pAcc.CanWrite() {
				return nil, ErrForbidden
			}
			projID = &target
		}
	}

	kind := cur.Kind
	if in.Kind != nil && strings.TrimSpace(*in.Kind) != "" {
		kind = strings.TrimSpace(*in.Kind)
	}
	state := cur.State
	if in.State != nil && strings.TrimSpace(*in.State) != "" {
		st := strings.TrimSpace(*in.State)
		if !ValidK3States[st] {
			return nil, fmt.Errorf("%w: invalid state %q", ErrInvalidInput, st)
		}
		state = st
	}
	title := cur.Title
	if in.Title != nil && strings.TrimSpace(*in.Title) != "" {
		title = strings.TrimSpace(*in.Title)
	}
	bodyMD := cur.BodyMD
	if in.BodyMD != nil {
		bodyMD = *in.BodyMD
	}
	quote := cur.Quote
	if in.Quote != nil {
		quote = *in.Quote
	}
	severity := cur.Severity
	if in.Severity != nil {
		severity = *in.Severity
	}
	atts := cur.Attachments
	if in.Attachments != nil {
		atts = normalizeAttachments(*in.Attachments)
		if err := s.validateAttachmentOwnership(ctx, userID, atts, cur.Attachments); err != nil {
			return nil, err
		}
	}
	workMeta := cur.WorkMeta
	if workMeta == nil {
		workMeta = map[string]any{}
	}
	for k, v := range in.WorkMeta {
		workMeta[k] = v
	}
	sourceMeta := cur.SourceMeta
	if sourceMeta == nil {
		sourceMeta = map[string]any{}
	}
	for k, v := range in.SourceMeta {
		sourceMeta[k] = v
	}

	attBytes, _ := json.Marshal(nonNilAttachments(atts))
	workBytes, _ := json.Marshal(workMeta)
	srcBytes, _ := json.Marshal(sourceMeta)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if projID != nil {
		var live int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *projID).Scan(&live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, err
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE items
		SET project_id = $2, kind = $3, state = $4, title = $5, body_md = $6, quote = $7,
		    severity = $8, attachments = $9, work_meta = $10, source_meta = $11, version = version + 1, updated_at = now()
		WHERE id = $1 AND version = $12 AND deleted_at IS NULL
	`, itemID, projID, kind, state, title, bodyMD, quote, severity, attBytes, workBytes, srcBytes, cur.Version)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrVersionConflict
	}
	now := time.Now()
	var events []projectevents.Event
	moved := (cur.ProjectID == nil) != (projID == nil) || (cur.ProjectID != nil && projID != nil && *cur.ProjectID != *projID)
	if moved {
		// The old project's report showed the item on the day it last changed there.
		if cur.ProjectID != nil {
			var prevLive int
			if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *cur.ProjectID).Scan(&prevLive); err == nil {
				events = append(events, itemEvent(*cur.ProjectID, itemID, projectevents.MoveOut, cur.UpdatedAt))
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
		}
		if projID != nil {
			events = append(events, itemEvent(*projID, itemID, projectevents.MoveIn, now))
		}
	} else if projID != nil {
		ev := itemEvent(*projID, itemID, projectevents.Change, now)
		ev.ContentLeft = state == "discarded" && cur.State != "discarded"
		events = append(events, ev)
	}
	if err := s.events.Record(ctx, tx, events...); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.notifyItem(itemID, state == "discarded")
	return s.GetItem(ctx, userID, itemID)
}

// DeleteItem soft-deletes an item (owner only).
func (s *Service) DeleteItem(ctx context.Context, userID uuid.UUID, itemID string) error {
	acc, err := s.ResolveItemAccess(ctx, userID, itemID)
	if err != nil {
		return err
	}
	if !acc.IsOwner() {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var projectID *string
	var lastChange time.Time
	err = tx.QueryRow(ctx, `
		UPDATE items i SET deleted_at = now(), updated_at = now()
		FROM (SELECT id, updated_at FROM items WHERE id = $1 FOR UPDATE) prev
		WHERE i.id = prev.id AND i.deleted_at IS NULL
		RETURNING i.project_id, prev.updated_at
	`, itemID).Scan(&projectID, &lastChange)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // already deleted
	}
	if err != nil {
		return err
	}
	if projectID != nil {
		var live int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, *projectID).Scan(&live); err == nil {
			if err := s.events.Record(ctx, tx, itemEvent(*projectID, itemID, projectevents.Delete, lastChange)); err != nil {
				return err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.notifyItem(itemID, true)
	return nil
}

// UpsertItemShare grants or updates a member's read/write share on an item (owner only).
func (s *Service) UpsertItemShare(ctx context.Context, ownerID uuid.UUID, itemID string, targetUserID uuid.UUID, permission string) error {
	if permission != "read" && permission != "write" {
		return fmt.Errorf("%w: permission must be read or write", ErrInvalidInput)
	}
	if ownerID == targetUserID {
		return fmt.Errorf("%w: cannot share with yourself", ErrInvalidInput)
	}
	acc, err := s.ResolveItemAccess(ctx, ownerID, itemID)
	if err != nil {
		return err
	}
	if !acc.IsOwner() {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO item_shares (item_id, target_user_id, permission, shared_by)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (item_id, target_user_id) DO UPDATE SET permission = EXCLUDED.permission, shared_by = EXCLUDED.shared_by
	`, itemID, targetUserID, permission, ownerID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE items SET visibility = 'shared', updated_at = now() WHERE id = $1`, itemID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.notifyItem(itemID, false)
	return nil
}

// RemoveItemShare revokes a member's share on an item.
func (s *Service) RemoveItemShare(ctx context.Context, ownerID uuid.UUID, itemID string, targetUserID uuid.UUID) error {
	acc, err := s.ResolveItemAccess(ctx, ownerID, itemID)
	if err != nil {
		return err
	}
	if !acc.IsOwner() {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM item_shares WHERE item_id = $1 AND target_user_id = $2`, itemID, targetUserID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE items SET visibility = CASE WHEN EXISTS(SELECT 1 FROM item_shares WHERE item_id = $1) THEN 'shared' ELSE 'private' END,
		       updated_at = now()
		WHERE id = $1
	`, itemID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.notifyItem(itemID, false)
	return nil
}

// ListItemShares returns all direct shares on an item.
func (s *Service) ListItemShares(ctx context.Context, userID uuid.UUID, itemID string) ([]ShareEntry, error) {
	acc, err := s.ResolveItemAccess(ctx, userID, itemID)
	if err != nil {
		return nil, err
	}
	if !acc.CanRead() {
		return nil, ErrForbidden
	}
	rows, err := s.pool.Query(ctx, `
		SELECT s.target_user_id, u.email, u.display_name, u.avatar_url, s.permission, s.shared_by, s.created_at
		FROM item_shares s JOIN users u ON u.id = s.target_user_id
		WHERE s.item_id = $1 ORDER BY s.created_at ASC
	`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ShareEntry, 0)
	for rows.Next() {
		var e ShareEntry
		if err := rows.Scan(&e.TargetUserID, &e.Email, &e.DisplayName, &e.AvatarURL, &e.Permission, &e.SharedBy, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanItem(r rowScanner) (*Item, error) {
	var it Item
	var attBytes, workBytes, srcBytes []byte
	err := r.Scan(
		&it.ID, &it.ProjectID, &it.ProjectName, &it.ProjectKey,
		&it.OwnerID, &it.OwnerName, &it.ItemCode, &it.Visibility, &it.Permission,
		&it.Kind, &it.State, &it.Title, &it.BodyMD, &it.Quote, &it.Severity,
		&attBytes, &workBytes, &srcBytes, &it.Version, &it.CreatedAt, &it.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	it.Attachments = []AttachmentRef{}
	_ = json.Unmarshal(attBytes, &it.Attachments)
	it.WorkMeta = map[string]any{}
	_ = json.Unmarshal(workBytes, &it.WorkMeta)
	it.SourceMeta = map[string]any{}
	_ = json.Unmarshal(srcBytes, &it.SourceMeta)
	return &it, nil
}

func deriveProjectKey(name string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(name) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			if b.Len() == 0 && r >= '0' && r <= '9' {
				continue
			}
			b.WriteRune(r)
			if b.Len() >= 4 {
				break
			}
		}
	}
	out := b.String()
	if len(out) < 2 || out == "IN" {
		return "PRJ"
	}
	return out
}

func nonNilAttachments(a []AttachmentRef) []AttachmentRef {
	if a == nil {
		return []AttachmentRef{}
	}
	return a
}

func normalizeAttachments(a []AttachmentRef) []AttachmentRef {
	if len(a) == 0 {
		return []AttachmentRef{}
	}
	out := make([]AttachmentRef, len(a))
	for i, att := range a {
		att.FileID = strings.TrimSpace(att.FileID)
		att.VoiceFileID = strings.TrimSpace(att.VoiceFileID)
		out[i] = att
	}
	return out
}

func collectAttachmentFileIDs(atts []AttachmentRef) []string {
	seen := make(map[string]struct{}, len(atts)*2)
	out := make([]string, 0, len(atts))
	add := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, a := range atts {
		add(a.FileID)
		add(a.VoiceFileID)
	}
	return out
}

// validateAttachmentOwnership ensures every newly referenced file_id or
// voice_file_id in atts belongs to userID in user_files (unless that exact
// file ID was already present on the item prior to an update).
func (s *Service) validateAttachmentOwnership(ctx context.Context, userID uuid.UUID, atts []AttachmentRef, existing []AttachmentRef) error {
	allowedExisting := make(map[string]struct{}, len(existing)*2)
	for _, id := range collectAttachmentFileIDs(existing) {
		allowedExisting[id] = struct{}{}
	}
	var toCheck []string
	for _, id := range collectAttachmentFileIDs(atts) {
		if _, ok := allowedExisting[id]; ok {
			continue
		}
		toCheck = append(toCheck, id)
	}
	if len(toCheck) == 0 {
		return nil
	}
	var ownedCount int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(DISTINCT id) FROM user_files
		WHERE id = ANY($1) AND user_id = $2
	`, toCheck, userID).Scan(&ownedCount); err != nil {
		return err
	}
	if ownedCount != len(toCheck) {
		return fmt.Errorf("%w: attachment file is not owned by caller", ErrForbidden)
	}
	return nil
}

func escapeLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

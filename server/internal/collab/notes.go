package collab

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/blurt/team-server/internal/auth"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/projectevents"
)

// ProjectNote is a curated note saved into a project by an agent via MCP.
type ProjectNote struct {
	ID             string     `json:"id"`
	ProjectID      string     `json:"project_id"`
	AuthorID       *uuid.UUID `json:"author_id,omitempty"`
	AuthorName     string     `json:"author_name"`
	Title          string     `json:"title"`
	Content        string     `json:"content"`
	HindsightDocID string     `json:"hindsight_doc_id"`
	CanDelete      bool       `json:"can_delete"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// ListProjectNotes returns active notes in projectID for a caller with read access.
// Uses member-side project access only (no admin bypass).
func (s *Service) ListProjectNotes(ctx context.Context, userID uuid.UUID, projectID string) ([]ProjectNote, error) {
	acc, err := s.ResolveProjectAccess(ctx, userID, projectID)
	if err != nil {
		return nil, err
	}
	if !acc.CanRead() {
		return nil, ErrForbidden
	}
	rows, err := s.pool.Query(ctx, `
		SELECT n.id, n.project_id, n.author_id,
		       COALESCE(NULLIF(u.display_name, ''), u.email, '') AS author_name,
		       n.title, n.content, n.hindsight_doc_id, n.created_at, n.updated_at
		FROM memory_notes n
		LEFT JOIN users u ON u.id = n.author_id
		WHERE n.project_id = $1 AND n.deleted_at IS NULL
		ORDER BY n.updated_at DESC, n.id DESC
	`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ProjectNote, 0)
	for rows.Next() {
		var n ProjectNote
		if err := rows.Scan(
			&n.ID, &n.ProjectID, &n.AuthorID, &n.AuthorName,
			&n.Title, &n.Content, &n.HindsightDocID, &n.CreatedAt, &n.UpdatedAt,
		); err != nil {
			return nil, err
		}
		n.CanDelete = acc.IsOwner() || (n.AuthorID != nil && *n.AuthorID == userID)
		out = append(out, n)
	}
	return out, rows.Err()
}

// ListProjectNotesAdmin returns active notes in projectID regardless of project
// visibility for the admin console (GET /api/v1/admin/projects/{id}/notes).
// Admin notes view is read-only (CanDelete is always false).
func (s *Service) ListProjectNotesAdmin(ctx context.Context, projectID string) ([]ProjectNote, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL)
	`, projectID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `
		SELECT n.id, n.project_id, n.author_id,
		       COALESCE(NULLIF(u.display_name, ''), u.email, '') AS author_name,
		       n.title, n.content, n.hindsight_doc_id, n.created_at, n.updated_at
		FROM memory_notes n
		LEFT JOIN users u ON u.id = n.author_id
		WHERE n.project_id = $1 AND n.deleted_at IS NULL
		ORDER BY n.updated_at DESC, n.id DESC
	`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ProjectNote, 0)
	for rows.Next() {
		var n ProjectNote
		if err := rows.Scan(
			&n.ID, &n.ProjectID, &n.AuthorID, &n.AuthorName,
			&n.Title, &n.Content, &n.HindsightDocID, &n.CreatedAt, &n.UpdatedAt,
		); err != nil {
			return nil, err
		}
		n.CanDelete = false
		out = append(out, n)
	}
	return out, rows.Err()
}

// DeleteProjectNote soft-deletes a project note and records a note delete event
// in the same transaction so the next scheduler round removes it from the project
// bank and flags the project overview for a full rebuild. Only the note's author
// or the project owner may delete it (no admin bypass).
func (s *Service) DeleteProjectNote(ctx context.Context, userID uuid.UUID, projectID, noteID string) error {
	acc, err := s.ResolveProjectAccess(ctx, userID, projectID)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var liveProject int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, projectID).Scan(&liveProject); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	var (
		authorID  *uuid.UUID
		docID     string
		updatedAt time.Time
		deletedAt *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT author_id, hindsight_doc_id, updated_at, deleted_at
		FROM memory_notes
		WHERE id = $1 AND project_id = $2
		FOR UPDATE
	`, noteID, projectID).Scan(&authorID, &docID, &updatedAt, &deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		if !acc.CanRead() {
			return ErrForbidden
		}
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	isAuthor := authorID != nil && *authorID == userID
	if !acc.IsOwner() && !isAuthor {
		return ErrForbidden
	}
	if deletedAt != nil {
		return ErrNotFound
	}

	if _, err := tx.Exec(ctx, `
		UPDATE memory_notes
		SET deleted_at = now(), updated_at = now()
		WHERE id = $1 AND project_id = $2 AND deleted_at IS NULL
	`, noteID, projectID); err != nil {
		return err
	}
	if err := s.events.Record(ctx, tx, projectevents.Event{
		ProjectID:   projectID,
		SubjectType: projectevents.SubjectNote,
		SubjectID:   noteID,
		EventType:   projectevents.Delete,
		DocID:       docID,
		AffectedAt:  updatedAt,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) handleListProjectNotes(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	notes, err := s.ListProjectNotes(r.Context(), u.UserID, chi.URLParam(r, "id"))
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "notes": notes})
}

func (s *Service) handleDeleteProjectNote(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.FromContext(r.Context())
	if err := s.DeleteProjectNote(r.Context(), u.UserID, chi.URLParam(r, "id"), chi.URLParam(r, "note_id")); err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleAdminListProjectNotes(w http.ResponseWriter, r *http.Request) {
	notes, err := s.ListProjectNotesAdmin(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeCollabErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "notes": notes})
}

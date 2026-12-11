package collab

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AccessLevel defines effective permission on a project or item.
type AccessLevel int

const (
	AccessNone AccessLevel = iota
	AccessRead
	AccessWrite
	AccessOwner
)

func (a AccessLevel) String() string {
	switch a {
	case AccessOwner:
		return "owner"
	case AccessWrite:
		return "write"
	case AccessRead:
		return "read"
	default:
		return "none"
	}
}

// CanRead reports whether access allows viewing content and attachments.
func (a AccessLevel) CanRead() bool { return a >= AccessRead }

// CanWrite reports whether access allows editing content, state, and attachments.
func (a AccessLevel) CanWrite() bool { return a >= AccessWrite }

// IsOwner reports whether access allows deletion and share/ACL management.
func (a AccessLevel) IsOwner() bool { return a >= AccessOwner }

func parseSharePermission(perm string) AccessLevel {
	switch perm {
	case "write":
		return AccessWrite
	case "read":
		return AccessRead
	default:
		return AccessNone
	}
}

// MaxAccess returns the higher of two AccessLevels.
func MaxAccess(a, b AccessLevel) AccessLevel {
	if a >= b {
		return a
	}
	return b
}

// Visibility controls who can read and write a project.
type Visibility string

const (
	VisibilityPublic     Visibility = "public"      // every member reads and writes
	VisibilityInviteOnly Visibility = "invite_only" // owner + project_shares (read / write)
	VisibilityPrivate    Visibility = "private"     // owner only
)

// AllVisibilities enumerates every valid project visibility.
var AllVisibilities = []Visibility{
	VisibilityPublic,
	VisibilityInviteOnly,
	VisibilityPrivate,
}

// ValidVisibility reports whether v is one of the project visibilities.
func ValidVisibility(v string) bool {
	vis := Visibility(v)
	for _, allowed := range AllVisibilities {
		if vis == allowed {
			return true
		}
	}
	return false
}

// visibilityRank orders visibilities from narrowest to widest.
func visibilityRank(v Visibility) int {
	switch v {
	case VisibilityPublic:
		return 2
	case VisibilityInviteOnly:
		return 1
	default:
		return 0
	}
}

// widensVisibility reports whether moving from one visibility to another lets more people see the project.
func widensVisibility(from, to Visibility) bool {
	return visibilityRank(to) > visibilityRank(from)
}

// projectPermissionSQL is the member-side project access rule as a SQL expression
// yielding 'owner' | 'write' | 'read' | 'none' for project alias p and user parameter
// userParam (e.g. "$1"). It never looks at the user's team role: admins see everything
// only through the admin console. When p is NULL (an item in Unassigned) it yields 'none'.
// Parity with resolveProjectPermission is verified by TestProjectPermissionSQLParity.
func projectPermissionSQL(p, userParam string) string {
	return fmt.Sprintf(`(CASE
		WHEN %[1]s.owner_id = %[2]s THEN 'owner'
		WHEN %[1]s.visibility = 'public' THEN 'write'
		WHEN %[1]s.visibility = 'invite_only' THEN COALESCE(
			(SELECT psx.permission FROM project_shares psx WHERE psx.project_id = %[1]s.id AND psx.target_user_id = %[2]s), 'none')
		ELSE 'none'
	END)`, p, userParam)
}

// resolveProjectPermission is the member-side project access rule:
// owner → owner; public → write; invite_only → the invitation; private → none.
func resolveProjectPermission(isOwner bool, visibility Visibility, invitation string) AccessLevel {
	switch {
	case isOwner:
		return AccessOwner
	case visibility == VisibilityPublic:
		return AccessWrite
	case visibility == VisibilityInviteOnly:
		return parseSharePermission(invitation)
	default:
		return AccessNone
	}
}

// ResolveProjectAccess determines userID's effective permission on projectID.
func (s *Service) ResolveProjectAccess(ctx context.Context, userID uuid.UUID, projectID string) (AccessLevel, error) {
	var ownerID uuid.UUID
	var visibility, invitation string
	err := s.pool.QueryRow(ctx, `
		SELECT p.owner_id, p.visibility, COALESCE(ps.permission, '')
		FROM projects p
		LEFT JOIN project_shares ps ON ps.project_id = p.id AND ps.target_user_id = $2
		WHERE p.id = $1 AND p.deleted_at IS NULL
	`, projectID, userID).Scan(&ownerID, &visibility, &invitation)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessNone, ErrNotFound
	}
	if err != nil {
		return AccessNone, err
	}
	return resolveProjectPermission(ownerID == userID, Visibility(visibility), invitation), nil
}

// ResolveItemAccess determines userID's effective permission on itemID using 2-level ACL:
// max(item_owner, item_share, project_shared ? project_access : none).
// Items in a project stay private to their owner (plus direct item_shares) until project_shared is true.
func (s *Service) ResolveItemAccess(ctx context.Context, userID uuid.UUID, itemID string) (AccessLevel, error) {
	var itemOwner uuid.UUID
	var projectID *string
	var projectShared bool
	err := s.pool.QueryRow(ctx, `SELECT owner_id, project_id, project_shared FROM items WHERE id = $1 AND deleted_at IS NULL`, itemID).Scan(&itemOwner, &projectID, &projectShared)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessNone, ErrNotFound
	}
	if err != nil {
		return AccessNone, err
	}
	if itemOwner == userID {
		return AccessOwner, nil
	}

	best := AccessNone
	var itemPerm string
	if err := s.pool.QueryRow(ctx, `SELECT permission FROM item_shares WHERE item_id = $1 AND target_user_id = $2`, itemID, userID).Scan(&itemPerm); err == nil {
		best = MaxAccess(best, parseSharePermission(itemPerm))
	}
	if projectShared && projectID != nil && *projectID != "" {
		projAccess, err := s.ResolveProjectAccess(ctx, userID, *projectID)
		if err == nil {
			if projAccess == AccessOwner {
				// Project owner can write shared items in their project; item owner retains owner status on the item itself.
				best = MaxAccess(best, AccessWrite)
			} else {
				best = MaxAccess(best, projAccess)
			}
		}
	}
	return best, nil
}

// CanUserAccessSharedFile reports whether userID has read access to any item referencing fileID in its attachments JSONB.
func (s *Service) CanUserAccessSharedFile(ctx context.Context, userID uuid.UUID, fileID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM items i
			LEFT JOIN projects p ON p.id = i.project_id AND p.deleted_at IS NULL
			WHERE i.deleted_at IS NULL
			  AND (
			    i.attachments @> jsonb_build_array(jsonb_build_object('file_id', $2::text))
			    OR i.attachments @> jsonb_build_array(jsonb_build_object('voice_file_id', $2::text))
			  )
			  AND (
			    i.owner_id = $1
			    OR EXISTS (
			      SELECT 1 FROM item_shares ish
			      WHERE ish.item_id = i.id AND ish.target_user_id = $1
			    )
			    OR (i.project_shared AND p.id IS NOT NULL AND `+projectPermissionSQL("p", "$1")+` <> 'none')
			  )
		)
	`, userID, fileID).Scan(&ok)
	return ok, err
}

// ListAccessibleProjectIDs returns all non-deleted project IDs userID can read.
func (s *Service) ListAccessibleProjectIDs(ctx context.Context, userID uuid.UUID) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id
		FROM projects p
		WHERE p.deleted_at IS NULL
		  AND `+projectPermissionSQL("p", "$1")+` <> 'none'
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListDirectlySharedItemIDs returns non-deleted item IDs directly shared with userID via item_shares.
func (s *Service) ListDirectlySharedItemIDs(ctx context.Context, userID uuid.UUID) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT i.id
		FROM items i
		JOIN item_shares s ON s.item_id = i.id
		WHERE i.deleted_at IS NULL AND s.target_user_id = $1
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

package collab

import (
	"context"
	"errors"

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

// ResolveProjectAccess determines userID's effective permission on projectID.
func (s *Service) ResolveProjectAccess(ctx context.Context, userID uuid.UUID, projectID string) (AccessLevel, error) {
	var ownerID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT owner_id FROM projects WHERE id = $1 AND deleted_at IS NULL`, projectID).Scan(&ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessNone, ErrNotFound
	}
	if err != nil {
		return AccessNone, err
	}
	if ownerID == userID {
		return AccessOwner, nil
	}
	var perm string
	err = s.pool.QueryRow(ctx, `SELECT permission FROM project_shares WHERE project_id = $1 AND target_user_id = $2`, projectID, userID).Scan(&perm)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessNone, nil
	}
	if err != nil {
		return AccessNone, err
	}
	return parseSharePermission(perm), nil
}

// ResolveItemAccess determines userID's effective permission on itemID using 2-level ACL:
// max(item_owner, project_owner, project_share, item_share).
func (s *Service) ResolveItemAccess(ctx context.Context, userID uuid.UUID, itemID string) (AccessLevel, error) {
	var itemOwner uuid.UUID
	var projectID *string
	err := s.pool.QueryRow(ctx, `SELECT owner_id, project_id FROM items WHERE id = $1 AND deleted_at IS NULL`, itemID).Scan(&itemOwner, &projectID)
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
	if projectID != nil && *projectID != "" {
		projAccess, err := s.ResolveProjectAccess(ctx, userID, *projectID)
		if err == nil {
			if projAccess == AccessOwner {
				// Project owner can write items in their project; item owner retains owner status on the item itself.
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
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM items
		WHERE deleted_at IS NULL
		  AND (
		    attachments @> jsonb_build_array(jsonb_build_object('file_id', $1::text))
		    OR attachments @> jsonb_build_array(jsonb_build_object('voice_file_id', $1::text))
		  )
		LIMIT 20
	`, fileID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var itemID string
		if err := rows.Scan(&itemID); err != nil {
			return false, err
		}
		acc, err := s.ResolveItemAccess(ctx, userID, itemID)
		if err == nil && acc.CanRead() {
			return true, nil
		}
	}
	return false, rows.Err()
}

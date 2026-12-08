package collab

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blurt/team-server/internal/db"
)

func openIsolatedCollabTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL is unset; set it to a throwaway database")
	}

	ctx := context.Background()
	const schema = "collab_acl_parity_test"

	adminPool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Skipf("PostgreSQL not reachable at %s (%v)", dbURL, err)
	}
	if _, err := adminPool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE; CREATE SCHEMA %s;`, schema, schema)); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE;`, schema))
		adminPool.Close()
	})

	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("parse database url: %v", err)
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect isolated schema pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate isolated schema: %v", err)
	}
	return pool
}

func TestProjectPermissionSQLParity(t *testing.T) {
	pool := openIsolatedCollabTestDB(t)
	ctx := context.Background()
	svc := NewService(pool)

	memberOwnerID := uuid.New()
	adminOwnerID := uuid.New()
	memberActorID := uuid.New()
	adminActorID := uuid.New()

	seedUser := func(id uuid.UUID, sub, role string) {
		t.Helper()
		_, err := pool.Exec(ctx, `
			INSERT INTO users (id, oidc_issuer, oidc_sub, email, display_name, role)
			VALUES ($1, 'test://acl', $2, $3, $2, $4)
		`, id, sub, sub+"@example.com", role)
		if err != nil {
			t.Fatalf("seed user %s (%s): %v", sub, role, err)
		}
	}
	seedUser(memberOwnerID, "owner-member", "member")
	seedUser(adminOwnerID, "owner-admin", "admin")
	seedUser(memberActorID, "other-member", "member")
	seedUser(adminActorID, "other-admin", "admin")

	type actorCase struct {
		label   string
		ownerID uuid.UUID
		actorID uuid.UUID
		isOwner bool
	}
	actors := []actorCase{
		{label: "owner(member)", ownerID: memberOwnerID, actorID: memberOwnerID, isOwner: true},
		{label: "owner(admin)", ownerID: adminOwnerID, actorID: adminOwnerID, isOwner: true},
		{label: "member", ownerID: memberOwnerID, actorID: memberActorID, isOwner: false},
		{label: "admin", ownerID: memberOwnerID, actorID: adminActorID, isOwner: false},
	}
	shares := []string{"", "read", "write"}

	query := `SELECT ` + projectPermissionSQL("p", "$1") + ` FROM projects p WHERE p.id = $2`

	caseIdx := 0
	for _, vis := range AllVisibilities {
		for _, actor := range actors {
			for _, share := range shares {
				caseIdx++
				projID := fmt.Sprintf("proj-%02d", caseIdx)
				projKey := fmt.Sprintf("P%02d", caseIdx)
				if _, err := pool.Exec(ctx, `
					INSERT INTO projects (id, owner_id, key, name, visibility)
					VALUES ($1, $2, $3, $4, $5)
				`, projID, actor.ownerID, projKey, projID, string(vis)); err != nil {
					t.Fatalf("insert project (%q, %s, %q): %v", vis, actor.label, share, err)
				}
				if share != "" {
					if _, err := pool.Exec(ctx, `
						INSERT INTO project_shares (project_id, target_user_id, permission, shared_by)
						VALUES ($1, $2, $3, $4)
					`, projID, actor.actorID, share, actor.ownerID); err != nil {
						t.Fatalf("insert share (%q, %s, %q): %v", vis, actor.label, share, err)
					}
				}

				goPerm := resolveProjectPermission(actor.isOwner, vis, share)

				var sqlPerm string
				if err := pool.QueryRow(ctx, query, actor.actorID, projID).Scan(&sqlPerm); err != nil {
					t.Fatalf("query projectPermissionSQL (visibility=%q, role=%s, share=%q): %v", vis, actor.label, share, err)
				}
				if sqlPerm != goPerm.String() {
					t.Errorf("ACL parity mismatch for (visibility=%q, role=%s, share=%q): projectPermissionSQL=%q, resolveProjectPermission=%q",
						vis, actor.label, share, sqlPerm, goPerm.String())
				}

				resolvedPerm, err := svc.ResolveProjectAccess(ctx, actor.actorID, projID)
				if err != nil {
					t.Fatalf("ResolveProjectAccess (visibility=%q, role=%s, share=%q): %v", vis, actor.label, share, err)
				}
				if resolvedPerm != goPerm {
					t.Errorf("ResolveProjectAccess mismatch for (visibility=%q, role=%s, share=%q): ResolveProjectAccess=%q, resolveProjectPermission=%q",
						vis, actor.label, share, resolvedPerm.String(), goPerm.String())
				}
			}
		}
	}

	// Verify p IS NULL (Unassigned item LEFT JOIN) yields 'none'.
	var nullPerm string
	if err := pool.QueryRow(ctx, `
		SELECT `+projectPermissionSQL("p", "$1")+`
		FROM (SELECT NULL::text AS project_id) i
		LEFT JOIN projects p ON p.id = i.project_id
	`, memberActorID).Scan(&nullPerm); err != nil {
		t.Fatalf("query projectPermissionSQL with NULL project: %v", err)
	}
	if nullPerm != AccessNone.String() {
		t.Errorf("NULL project mismatch: projectPermissionSQL=%q, want %q", nullPerm, AccessNone.String())
	}

	// Verify DB CHECK constraint rejects values outside AllVisibilities.
	if _, err := pool.Exec(ctx, `
		INSERT INTO projects (id, owner_id, key, name, visibility)
		VALUES ('proj-invalid', $1, 'INV', 'Invalid', 'unknown_visibility')
	`, memberOwnerID); err == nil {
		t.Errorf("expected projects.visibility CHECK constraint to reject 'unknown_visibility'")
	}
}

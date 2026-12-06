// Package projectevents records what happened to a project's content (a take or an
// item moved in or out, changed, deleted) so the scheduler can bring the project's
// memory and reports up to date later, outside the request (design §3.3).
//
// Writers (assets, collab, memory notes) record events in the same transaction as
// the change; reports consumes them. This package depends on neither side.
package projectevents

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/blurt/team-server/internal/httpx"
)

// Subject types.
const (
	SubjectVoice = "voice"
	SubjectItem  = "item"
	SubjectNote  = "note"
)

// Event types.
const (
	MoveIn  = "move_in"
	MoveOut = "move_out"
	Change  = "change"
	Delete  = "delete"
)

// Event is one change to a project's content.
type Event struct {
	ProjectID   string
	SubjectType string
	SubjectID   string
	EventType   string
	// DocID is the subject's document in the project bank at the time of the
	// event ("" when it had none yet).
	DocID string
	// AffectedAt is when the content belongs in the project's timeline (a take's
	// timestamp, an item's last change); its date in the team timezone is the
	// daily report it touches.
	AffectedAt time.Time
	// ContentLeft marks a change that took content out of the project without
	// moving or deleting it (an item discarded).
	ContentLeft bool
}

// RequiresOverviewRebuild reports whether content left the project, which a delta
// overview refresh cannot take back.
func (e Event) RequiresOverviewRebuild() bool {
	return e.ContentLeft || e.EventType == MoveOut || e.EventType == Delete
}

// Execer is a pool or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Recorder writes events, dating them in the team timezone.
// The zero value dates them in UTC.
type Recorder struct {
	loc *time.Location
}

// NewRecorder returns a recorder dating events in loc.
func NewRecorder(loc *time.Location) *Recorder {
	return &Recorder{loc: loc}
}

// Date returns the team-timezone date (YYYY-MM-DD) of t.
func (r *Recorder) Date(t time.Time) string {
	loc := time.UTC
	if r != nil && r.loc != nil {
		loc = r.loc
	}
	return t.In(loc).Format("2006-01-02")
}

// Record writes the events through q; events without a project are skipped.
func (r *Recorder) Record(ctx context.Context, q Execer, events ...Event) error {
	for _, ev := range events {
		if ev.ProjectID == "" {
			continue
		}
		at := ev.AffectedAt
		if at.IsZero() {
			at = time.Now()
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO project_report_events
				(id, project_id, affected_date, subject_type, subject_id, event_type, doc_id, requires_overview_rebuild)
			VALUES ($1, $2, $3::date, $4, $5, $6, $7, $8)
		`, httpx.NewULID(), ev.ProjectID, r.Date(at), ev.SubjectType, ev.SubjectID, ev.EventType, ev.DocID, ev.RequiresOverviewRebuild()); err != nil {
			return err
		}
	}
	return nil
}

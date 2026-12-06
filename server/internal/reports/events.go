package reports

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/blurt/team-server/internal/memory"
	"github.com/blurt/team-server/internal/projectevents"
)

// ProjectEventResult is what one project's consumed events touched: the daily
// report dates to recompute (ascending) and whether the overview needs a full
// rebuild because content left the project.
type ProjectEventResult struct {
	ProjectID       string
	Dates           []string
	RebuildOverview bool
	Events          int
}

// Location is the team timezone; project events are dated in it.
func (s *Service) Location() *time.Location { return s.loc }

// eventsMu serializes event consumption (scheduler rounds and manual refreshes).
var eventsMu sync.Mutex

// maxEventsPerRound bounds one consumption pass; the rest waits for the next round.
const maxEventsPerRound = 5000

type pendingEvent struct {
	id, projectID, date, subjectType, subjectID, eventType, docID string
	rebuild                                                       bool
}

// ProcessPendingEvents consumes pending project_report_events (only projectID's
// when it is not empty), per project in affected_date order, and brings each
// project's bank in line with where its content is now:
//   - a take that moved out or was deleted: its episode document in the old
//     project's bank is rebuilt from the takes still in it, or deleted; the
//     speaker's personal episode is re-tagged with the take's new project;
//   - an item that is no longer in the project (moved, deleted, discarded):
//     item_<id> leaves the project's bank;
//   - a deleted note: its document leaves the project's bank.
//
// Takes moving in reach the new project through the episode filter and items
// through their own sync, so move_in and change events only mark dates.
//
// Then, when the project's daily report is on, the reports of the touched dates
// are regenerated at now (final ones included) and the change cascades to the
// later reports citing them (regenerateAndCascade).
//
// A project whose bank or reports could not be updated keeps its events for the
// next round.
func (s *Service) ProcessPendingEvents(ctx context.Context, projectID string, now time.Time) ([]ProjectEventResult, error) {
	eventsMu.Lock()
	defer eventsMu.Unlock()

	rows, err := s.pool.Query(ctx, `
		SELECT id, project_id, to_char(affected_date, 'YYYY-MM-DD'), subject_type, subject_id, event_type, doc_id, requires_overview_rebuild
		FROM project_report_events
		WHERE status = 'pending' AND ($1 = '' OR project_id = $1)
		ORDER BY project_id, affected_date ASC, created_at ASC, id ASC
		LIMIT $2
	`, projectID, maxEventsPerRound)
	if err != nil {
		return nil, err
	}
	var events []pendingEvent
	for rows.Next() {
		var ev pendingEvent
		if err := rows.Scan(&ev.id, &ev.projectID, &ev.date, &ev.subjectType, &ev.subjectID, &ev.eventType, &ev.docID, &ev.rebuild); err != nil {
			rows.Close()
			return nil, err
		}
		events = append(events, ev)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var results []ProjectEventResult
	var errs []error
	for start := 0; start < len(events); {
		end := start
		for end < len(events) && events[end].projectID == events[start].projectID {
			end++
		}
		batch := events[start:end]
		start = end

		pid := batch[0].projectID
		if err := s.applyProjectEvents(ctx, pid, batch); err != nil {
			s.logger.Warn("consume project events failed; retrying next round", "project_id", pid, "err", err)
			errs = append(errs, fmt.Errorf("project %s: %w", pid, err))
			continue
		}
		ids := make([]string, len(batch))
		res := ProjectEventResult{ProjectID: pid, Events: len(batch)}
		var rebuildDates []string
		for i, ev := range batch {
			ids[i] = ev.id
			if !slices.Contains(res.Dates, ev.date) {
				res.Dates = append(res.Dates, ev.date)
			}
			if ev.rebuild {
				res.RebuildOverview = true
				if !slices.Contains(rebuildDates, ev.date) {
					rebuildDates = append(rebuildDates, ev.date)
				}
			}
		}
		if err := s.regenerateEventDates(ctx, pid, res.Dates, now); err != nil {
			s.logger.Warn("regenerate reports after project events failed; retrying next round", "project_id", pid, "err", err)
			errs = append(errs, fmt.Errorf("project %s: reports: %w", pid, err))
			continue
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("project %s: begin tx: %w", pid, err))
			continue
		}
		if res.RebuildOverview {
			if err := markOverviewNeedsRebuildTx(ctx, tx, pid, rebuildDates); err != nil {
				_ = tx.Rollback(ctx)
				errs = append(errs, fmt.Errorf("project %s: mark overview rebuild: %w", pid, err))
				continue
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE project_report_events SET status = 'processed', processed_at = now()
			WHERE id = ANY($1)
		`, ids); err != nil {
			_ = tx.Rollback(ctx)
			errs = append(errs, fmt.Errorf("project %s: mark processed: %w", pid, err))
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			errs = append(errs, fmt.Errorf("project %s: commit processed: %w", pid, err))
			continue
		}
		results = append(results, res)
	}
	return results, errors.Join(errs...)
}

// regenerateEventDates regenerates projectID's reports for the dates its events
// touched and cascades, when its daily report is on.
func (s *Service) regenerateEventDates(ctx context.Context, projectID string, dates []string, now time.Time) error {
	p, err := s.reportProjectFor(ctx, projectID)
	if err != nil || p == nil {
		return err
	}
	return s.regenerateAndCascade(ctx, *p, dates, now)
}

// applyProjectEvents reconciles one project's bank with its events (deduplicated).
func (s *Service) applyProjectEvents(ctx context.Context, projectID string, batch []pendingEvent) error {
	if s.memory == nil || !s.memory.Enabled() {
		return nil
	}
	bank := memory.ProjectBankID(projectID)
	type key struct{ subjectType, subjectID, docID string }
	seen := map[key]bool{}
	var errs []error
	for _, ev := range batch {
		k := key{ev.subjectType, ev.subjectID, ev.docID}
		if ev.subjectType == projectevents.SubjectVoice {
			// The doc is per take for personal re-tagging, per episode for the project bank.
			k.subjectID = ""
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		switch ev.subjectType {
		case projectevents.SubjectVoice:
			if ev.eventType == projectevents.MoveOut || ev.eventType == projectevents.Delete {
				if err := s.memory.ReindexDoc(ctx, bank, ev.docID); err != nil {
					errs = append(errs, err)
				}
			}
		case projectevents.SubjectItem:
			if err := s.reconcileItem(ctx, projectID, ev.subjectID); err != nil {
				errs = append(errs, err)
			}
		case projectevents.SubjectNote:
			if ev.eventType == projectevents.Delete && ev.docID != "" {
				if err := s.memory.Client().DeleteDocument(ctx, bank, ev.docID); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	if err := s.retagMovedTakes(ctx, batch); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// reconcileItem removes item_<id> from projectID's bank unless the item is still
// a live, undiscarded item of that project (its own sync keeps that copy fresh).
func (s *Service) reconcileItem(ctx context.Context, projectID, itemID string) error {
	var stillHere bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM items
			WHERE id = $1 AND project_id = $2 AND deleted_at IS NULL AND state <> 'discarded'
		)
	`, itemID, projectID).Scan(&stillHere)
	if err != nil || stillHere {
		return err
	}
	return s.memory.Client().DeleteDocument(ctx, memory.ProjectBankID(projectID), "item_"+itemID)
}

// retagMovedTakes rebuilds the personal episodes of moved takes so their
// project:<pid> tags follow the takes.
func (s *Service) retagMovedTakes(ctx context.Context, batch []pendingEvent) error {
	var takes []string
	for _, ev := range batch {
		if ev.subjectType == projectevents.SubjectVoice && (ev.eventType == projectevents.MoveOut || ev.eventType == projectevents.MoveIn) && !slices.Contains(takes, ev.subjectID) {
			takes = append(takes, ev.subjectID)
		}
	}
	if len(takes) == 0 {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT user_id, personal_doc_id FROM voice_assets
		WHERE take_id = ANY($1) AND deleted_at IS NULL AND personal_doc_id <> ''
	`, takes)
	if err != nil {
		return err
	}
	type doc struct {
		user uuid.UUID
		id   string
	}
	var docs []doc
	for rows.Next() {
		var d doc
		if err := rows.Scan(&d.user, &d.id); err == nil {
			docs = append(docs, d)
		}
	}
	rows.Close()
	var errs []error
	for _, d := range docs {
		if err := s.memory.ReindexDoc(ctx, memory.UserBankID(d.user), d.id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

package reports

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/blurt/team-server/internal/httpx"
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

// HasPendingEventsBefore lets a restarting worker catch up without running a
// full scheduler round on every deploy.
func (s *Service) HasPendingEventsBefore(ctx context.Context, cutoff time.Time) (bool, error) {
	var pending bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM project_report_events
			WHERE status = 'pending' AND created_at < $1)
	`, cutoff).Scan(&pending)
	return pending, err
}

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

	today := s.DateOf(now)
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
		res, err := s.processProjectEventBatch(ctx, pid, batch, today, now)
		if err != nil {
			s.logger.Warn("consume project events failed; retrying remaining next round", "project_id", pid, "err", err)
			errs = append(errs, fmt.Errorf("project %s: %w", pid, err))
		}
		if res.Events > 0 || len(res.Dates) > 0 {
			results = append(results, res)
		}
	}
	return results, errors.Join(errs...)
}

// processProjectEventBatch processes one project's pending events date by date
// in ascending order, checkpointing each date (marking its events processed and
// persisting any newly discovered downstream cascade dates) as it goes. Work is
// bounded by cascadeBudget() per round so long cascades resume cleanly across
// rounds without redoing earlier dates from scratch.
func (s *Service) processProjectEventBatch(ctx context.Context, pid string, batch []pendingEvent, today string, now time.Time) (ProjectEventResult, error) {
	evsByDate := make(map[string][]pendingEvent)
	pendingDates := make(map[string]bool)
	for _, ev := range batch {
		evsByDate[ev.date] = append(evsByDate[ev.date], ev)
		pendingDates[ev.date] = true
	}

	rp, err := s.reportProjectFor(ctx, pid)
	if err != nil {
		return ProjectEventResult{ProjectID: pid}, err
	}

	res := ProjectEventResult{ProjectID: pid}
	budget := s.cascadeBudget()
	for len(pendingDates) > 0 {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		var d string
		for k := range pendingDates {
			if d == "" || k < d {
				d = k
			}
		}
		needsReport := rp != nil && d <= today
		if needsReport && budget <= 0 {
			// Remaining dates are already pending in project_report_events for the next round.
			break
		}
		delete(pendingDates, d)
		evs := evsByDate[d]

		if len(evs) > 0 {
			if err := s.applyProjectEvents(ctx, pid, evs); err != nil {
				return res, err
			}
		}

		var newDown []string
		if needsReport {
			budget--
			changed, genErr := s.generate(ctx, *rp, d, s.closedAt(d, now), true)
			if genErr != nil {
				if changed {
					// Report was saved with new content before failing (e.g., Hindsight write);
					// persist downstream citing dates so retry doesn't lose cascade.
					persistCtx := ctx
					var cancel context.CancelFunc
					if persistCtx.Err() != nil {
						persistCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
					}
					if down, cerr := s.citingDates(persistCtx, pid, d); cerr == nil {
						var laterToQueue []string
						for _, later := range down {
							if later <= today && len(evsByDate[later]) == 0 {
								laterToQueue = append(laterToQueue, later)
							}
						}
						_ = s.enqueueCascadeDates(persistCtx, pid, laterToQueue)
					}
					if cancel != nil {
						cancel()
					}
				}
				return res, fmt.Errorf("reports %s: %w", d, genErr)
			}
			if changed {
				down, err := s.citingDates(ctx, pid, d)
				if err != nil {
					return res, fmt.Errorf("reports citing %s: %w", d, err)
				}
				for _, later := range down {
					if later <= today {
						newDown = append(newDown, later)
					}
				}
			}
		}

		ids := make([]string, 0, len(evs))
		needsRebuild := false
		for _, ev := range evs {
			ids = append(ids, ev.id)
			if ev.rebuild {
				needsRebuild = true
			}
		}

		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return res, fmt.Errorf("begin tx %s: %w", d, err)
		}
		var projectLive int
		liveErr := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, pid).Scan(&projectLive)
		isLive := liveErr == nil
		if liveErr != nil && !errors.Is(liveErr, pgx.ErrNoRows) {
			_ = tx.Rollback(ctx)
			return res, fmt.Errorf("lock project %s: %w", d, liveErr)
		}
		if isLive && needsRebuild {
			if err := markOverviewNeedsRebuildTx(ctx, tx, pid, []string{d}); err != nil {
				_ = tx.Rollback(ctx)
				return res, fmt.Errorf("mark overview rebuild %s: %w", d, err)
			}
		}
		if len(ids) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE project_report_events SET status = 'processed', processed_at = now()
				WHERE id = ANY($1)
			`, ids); err != nil {
				_ = tx.Rollback(ctx)
				return res, fmt.Errorf("mark processed %s: %w", d, err)
			}
		}
		addedSynth := make(map[string]pendingEvent)
		if isLive && len(newDown) > 0 {
			for _, later := range newDown {
				if len(evsByDate[later]) > 0 {
					continue
				}
				evID, inserted, err := insertCascadeEventTx(ctx, tx, pid, later)
				if err != nil {
					_ = tx.Rollback(ctx)
					return res, fmt.Errorf("enqueue cascade %s: %w", later, err)
				}
				if inserted {
					addedSynth[later] = pendingEvent{
						id:          evID,
						projectID:   pid,
						date:        later,
						subjectType: projectevents.SubjectNote,
						subjectID:   "cascade:" + later,
						eventType:   projectevents.Change,
					}
				}
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return res, fmt.Errorf("commit processed %s: %w", d, err)
		}

		delete(evsByDate, d)
		if !slices.Contains(res.Dates, d) {
			res.Dates = append(res.Dates, d)
		}
		res.Events += len(evs)
		if needsRebuild {
			res.RebuildOverview = true
		}
		if isLive {
			for _, later := range newDown {
				if sEv, ok := addedSynth[later]; ok {
					evsByDate[later] = append(evsByDate[later], sEv)
				}
				pendingDates[later] = true
			}
		}
	}
	return res, nil
}

// enqueueCascadeDates persists pending cascade report-regeneration events for
// dates that do not already have a pending event for projectID.
func (s *Service) enqueueCascadeDates(ctx context.Context, projectID string, dates []string) error {
	if len(dates) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var live int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, projectID).Scan(&live); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	for _, d := range dates {
		if _, _, err := insertCascadeEventTx(ctx, tx, projectID, d); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func insertCascadeEventTx(ctx context.Context, tx pgx.Tx, projectID, dateStr string) (string, bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM project_report_events
			WHERE project_id = $1 AND affected_date = $2::date AND status = 'pending'
		)
	`, projectID, dateStr).Scan(&exists); err != nil {
		return "", false, err
	}
	if exists {
		return "", false, nil
	}
	id := httpx.NewULID()
	_, err := tx.Exec(ctx, `
		INSERT INTO project_report_events
			(id, project_id, affected_date, subject_type, subject_id, event_type, doc_id, requires_overview_rebuild)
		VALUES ($1, $2, $3::date, $4, $5, $6, '', false)
	`, id, projectID, dateStr, projectevents.SubjectNote, "cascade:"+dateStr, projectevents.Change)
	if err != nil {
		return "", false, err
	}
	return id, true, nil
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
			if (ev.eventType == projectevents.MoveOut || ev.eventType == projectevents.Delete || ev.eventType == projectevents.Change) && ev.docID != "" {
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
			WHERE id = $1 AND project_id = $2 AND deleted_at IS NULL AND state <> 'discarded' AND project_shared = true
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

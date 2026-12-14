// Package scheduler runs the server's timed jobs (daily reports today; event
// consumption, overview refresh and nightly team vocabulary later) in rounds.
//
// A round is always run for an explicit "now": production passes the wall clock
// every 30 minutes, tests pass whatever time they want to simulate (a 10:30 round,
// the 02:00 finalize, a week later) without waiting.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/blurt/team-server/internal/reports"
)

// Interval is how often the production loop runs a round.
const Interval = 30 * time.Minute

// Default per-step timeouts so a slow or failing step (such as a long event
// cascade) never starves subsequent steps in the same round.
const (
	defaultEventsTimeout   = 5 * time.Minute
	defaultUpdateTimeout   = 5 * time.Minute
	defaultFinalizeTimeout = 5 * time.Minute
	defaultOverviewTimeout = 5 * time.Minute
	defaultVocabTimeout    = 5 * time.Minute
	defaultPurgeTimeout    = 2 * time.Minute
)

// StepTimeouts configures independent timeouts for each scheduler step.
// Zero values fall back to the defaults above.
type StepTimeouts struct {
	Events   time.Duration
	Update   time.Duration
	Finalize time.Duration
	Overview time.Duration
	Vocab    time.Duration
	Purge    time.Duration
}

func defaultStepTimeouts() StepTimeouts {
	return StepTimeouts{
		Events:   defaultEventsTimeout,
		Update:   defaultUpdateTimeout,
		Finalize: defaultFinalizeTimeout,
		Overview: defaultOverviewTimeout,
		Vocab:    defaultVocabTimeout,
		Purge:    defaultPurgeTimeout,
	}
}

func stepContext(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return parent, func() {}
	}
	return context.WithTimeout(parent, d)
}

// TeamVocab is the nightly team vocabulary pass (vocab.Service).
type TeamVocab interface {
	RecomputeTeamVocab(ctx context.Context) (int64, error)
}

// ProjectPurger removes deleted projects' memory banks (memory.Service).
type ProjectPurger interface {
	PurgeDeletedProjects(ctx context.Context) error
}

// Scheduler runs timed jobs one round at a time.
type Scheduler struct {
	reports *reports.Service
	logger  *slog.Logger

	// teamVocab, when set, runs once a night (see recomputeTeamVocab).
	teamVocab         TeamVocab
	purger            ProjectPurger
	timeouts          StepTimeouts
	lastTeamVocabDate string
	lastOverviewDate  string

	// mu serializes rounds.
	mu sync.Mutex

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	wg        sync.WaitGroup
}

// New constructs a scheduler. Call Start to run rounds on the wall clock.
func New(reportSvc *reports.Service, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{
		reports:  reportSvc,
		logger:   logger,
		timeouts: defaultStepTimeouts(),
		stopCh:   make(chan struct{}),
	}
}

// SetStepTimeouts overrides per-step timeouts (non-positive fields keep defaults).
func (s *Scheduler) SetStepTimeouts(t StepTimeouts) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := defaultStepTimeouts()
	if t.Events > 0 {
		d.Events = t.Events
	}
	if t.Update > 0 {
		d.Update = t.Update
	}
	if t.Finalize > 0 {
		d.Finalize = t.Finalize
	}
	if t.Overview > 0 {
		d.Overview = t.Overview
	}
	if t.Vocab > 0 {
		d.Vocab = t.Vocab
	}
	if t.Purge > 0 {
		d.Purge = t.Purge
	}
	s.timeouts = d
}

// SetTeamVocab attaches the nightly team vocabulary pass.
func (s *Scheduler) SetTeamVocab(v TeamVocab) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.teamVocab = v
}

// SetProjectPurger attaches the deleted-project memory purge retried every round.
func (s *Scheduler) SetProjectPurger(p ProjectPurger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purger = p
}

// Tick runs one round as if the current time were now:
//  1. consume pending move / delete / change events and regenerate the reports
//     of the dates they touched, cascading to later reports citing them (see
//     consumeProjectEvents);
//  2. update today's project daily reports (only projects with something new);
//  3. once now is at or past the finalize hour in the team timezone, finalize
//     yesterday's reports. Whether a report is already final is read from the
//     reports themselves, so a date is finalized once even across restarts;
//  4. right after finalization, refresh project overviews (once per date, skipping
//     unchanged projects, clearing empty ones, and running full or delta rebuilds);
//  5. at the same point, the nightly team vocabulary pass, once per date;
//  6. every round, purge the memory bank of deleted projects whose purge right
//     after the delete failed (Hindsight down).
//
// A failing or timed-out step is logged and returned; later steps still run
// with their own independent timeout budgets.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var errs []error

	eventsCtx, cancelEvents := stepContext(ctx, s.timeouts.Events)
	if err := s.consumeProjectEvents(eventsCtx, now); err != nil {
		errs = append(errs, err)
	}
	cancelEvents()

	today := s.reports.DateOf(now)
	updateCtx, cancelUpdate := stepContext(ctx, s.timeouts.Update)
	if err := s.reports.UpdateReports(updateCtx, today, now); err != nil {
		s.logger.Warn("intraday daily report update failed", "date", today, "err", err)
		errs = append(errs, fmt.Errorf("update %s: %w", today, err))
	}
	cancelUpdate()

	if s.reports.PastFinalizeHour(now) {
		yesterday := s.reports.DateOf(now.AddDate(0, 0, -1))
		finCtx, cancelFin := stepContext(ctx, s.timeouts.Finalize)
		failedFinalize, finErr := s.reports.FinalizeReportsWithFailed(finCtx, yesterday, now)
		cancelFin()
		if finErr != nil {
			s.logger.Warn("finalize yesterday's daily reports failed", "date", yesterday, "err", finErr)
			errs = append(errs, fmt.Errorf("finalize %s: %w", yesterday, finErr))
		}
		// Only run daily overview refresh if we know which projects finalized;
		// skip any project whose finalization failed so its overview is never
		// marked refreshed for the day without yesterday's finalized report.
		if finErr == nil || failedFinalize != nil {
			ovCtx, cancelOv := stepContext(ctx, s.timeouts.Overview)
			if err := s.refreshDailyOverviews(ovCtx, now, failedFinalize); err != nil {
				errs = append(errs, err)
			}
			cancelOv()
		}
	}

	vocabCtx, cancelVocab := stepContext(ctx, s.timeouts.Vocab)
	if err := s.recomputeTeamVocab(vocabCtx, now); err != nil {
		errs = append(errs, err)
	}
	cancelVocab()

	if s.purger != nil {
		purgeCtx, cancelPurge := stepContext(ctx, s.timeouts.Purge)
		if err := s.purger.PurgeDeletedProjects(purgeCtx); err != nil {
			s.logger.Warn("purge deleted projects' memory failed", "err", err)
			errs = append(errs, fmt.Errorf("purge deleted projects: %w", err))
		}
		cancelPurge()
	}
	return errors.Join(errs...)
}

// refreshDailyOverviews runs the daily project overview refresh once per date
// after the finalize hour. Projects in skipProjects are deferred until their
// daily report finalizes; lastOverviewDate only advances once none are skipped.
// Callers hold s.mu.
func (s *Scheduler) refreshDailyOverviews(ctx context.Context, now time.Time, skipProjects map[string]bool) error {
	if !s.reports.PastFinalizeHour(now) {
		return nil
	}
	today := s.reports.DateOf(now)
	if s.lastOverviewDate == today {
		return nil
	}
	if err := s.reports.RefreshDailyOverviewsSkipping(ctx, now, skipProjects); err != nil {
		s.logger.Warn("daily project overview refresh failed", "date", today, "err", err)
		return fmt.Errorf("overview %s: %w", today, err)
	}
	if len(skipProjects) == 0 {
		s.lastOverviewDate = today
	}
	return nil
}

// recomputeTeamVocab is the nightly team vocabulary step: once now is at or past
// the finalize hour in the team timezone, drop learned team terms whose source
// projects are no longer public, once per date. Callers hold s.mu.
func (s *Scheduler) recomputeTeamVocab(ctx context.Context, now time.Time) error {
	if s.teamVocab == nil || !s.reports.PastFinalizeHour(now) {
		return nil
	}
	today := s.reports.DateOf(now)
	if s.lastTeamVocabDate == today {
		return nil
	}
	removed, err := s.teamVocab.RecomputeTeamVocab(ctx)
	if err != nil {
		s.logger.Warn("nightly team vocab recompute failed", "date", today, "err", err)
		return fmt.Errorf("team vocab %s: %w", today, err)
	}
	s.lastTeamVocabDate = today
	if removed > 0 {
		s.logger.Info("nightly team vocab recompute", "date", today, "removed", removed)
	}
	return nil
}

// Start runs a round every Interval, with one earlier check for overdue events.
func (s *Scheduler) Start() {
	s.startOnce.Do(func() {
		s.wg.Add(1)
		go s.loop()
	})
}

// Stop ends the production loop and waits for a running round to finish.
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

func (s *Scheduler) loop() {
	defer s.wg.Done()
	ticker := time.NewTicker(Interval)
	defer ticker.Stop()
	// Give the memory sidecar time to start. Use the normal serialized round
	// so catch-up respects event ordering, finalization and overview gates.
	startup := time.NewTimer(time.Minute)
	defer startup.Stop()
	for {
		select {
		case now := <-startup.C:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			overdue, err := s.reports.HasPendingEventsBefore(ctx, now.Add(-Interval))
			cancel()
			if err != nil {
				s.logger.Warn("check overdue project events failed", "err", err)
			} else if overdue {
				_ = s.Tick(context.Background(), now)
			}
		case <-ticker.C:
			_ = s.Tick(context.Background(), time.Now())
		case <-s.stopCh:
			return
		}
	}
}

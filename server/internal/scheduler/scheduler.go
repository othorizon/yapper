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

// roundTimeout bounds one production round.
const roundTimeout = 3 * time.Minute

// Scheduler runs timed jobs one round at a time.
type Scheduler struct {
	reports *reports.Service
	logger  *slog.Logger

	// mu serializes rounds and guards lastFinalizedDate.
	mu                sync.Mutex
	lastFinalizedDate string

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
		reports: reportSvc,
		logger:  logger,
		stopCh:  make(chan struct{}),
	}
}

// Tick runs one round as if the current time were now:
//  1. consume pending move / delete / change events (project banks let go of
//     content that left them);
//  2. refresh today's daily reports (not finalized);
//  3. once now is at or past the finalize hour in the team timezone, finalize
//     yesterday's reports, once per date.
//
// A failing step is logged and returned; later steps still run.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var errs []error
	if _, err := s.reports.ProcessPendingEvents(ctx, ""); err != nil {
		s.logger.Warn("consume project events failed", "err", err)
		errs = append(errs, fmt.Errorf("project events: %w", err))
	}
	today := s.reports.DateOf(now)
	if err := s.reports.GenerateDailyReport(ctx, today, false); err != nil {
		s.logger.Warn("intraday daily report refresh failed", "date", today, "err", err)
		errs = append(errs, fmt.Errorf("refresh %s: %w", today, err))
	}
	if s.reports.PastFinalizeHour(now) {
		yesterday := s.reports.DateOf(now.AddDate(0, 0, -1))
		if s.lastFinalizedDate != yesterday {
			if err := s.reports.GenerateDailyReport(ctx, yesterday, true); err != nil {
				s.logger.Warn("finalize yesterday report failed", "date", yesterday, "err", err)
				errs = append(errs, fmt.Errorf("finalize %s: %w", yesterday, err))
			} else {
				s.lastFinalizedDate = yesterday
			}
		}
	}
	return errors.Join(errs...)
}

// Start runs a round on the wall clock every Interval until Stop. The first
// round runs one Interval after Start, as before.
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
	for {
		select {
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), roundTimeout)
			_ = s.Tick(ctx, time.Now())
			cancel()
		case <-s.stopCh:
			return
		}
	}
}

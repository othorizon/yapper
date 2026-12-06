package scheduler

import (
	"context"
	"fmt"
	"time"
)

// consumeProjectEvents is the first step of a round: it consumes the move /
// delete / change events requests recorded (reports.ProcessPendingEvents), so
// project banks let go of content that left them, and the reports of the dates
// they touched (and the later reports citing those) are regenerated, before
// today's reports are refreshed. Callers hold s.mu.
func (s *Scheduler) consumeProjectEvents(ctx context.Context, now time.Time) error {
	results, err := s.reports.ProcessPendingEvents(ctx, "", now)
	if err != nil {
		s.logger.Warn("consume project events failed", "err", err)
		err = fmt.Errorf("project events: %w", err)
	}
	if n := len(results); n > 0 {
		s.logger.Info("consumed project events", "projects", n)
	}
	return err
}

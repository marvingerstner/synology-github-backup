// Package scheduler triggers the automatic backup run.
package scheduler

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
)

// tick is how often the schedule is evaluated. A minute is fine for a setting
// with minute resolution and costs nothing.
const tick = 30 * time.Second

// Scheduler watches the clock and starts the run at the configured time.
type Scheduler struct {
	cfg    *config.Store
	state  *backup.StateStore
	runner *backup.Runner
	log    *logging.Logger
}

// New wires a scheduler.
func New(cfg *config.Store, state *backup.StateStore, runner *backup.Runner, log *logging.Logger) *Scheduler {
	return &Scheduler{cfg: cfg, state: state, runner: runner, log: log}
}

// Run blocks until ctx is cancelled, starting backups as they come due.
func (s *Scheduler) Run(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()

	s.seed(time.Now())
	s.log.Infof("scheduler started, next run %s", describe(s.Next(time.Now())))
	for {
		select {
		case <-ctx.Done():
			s.log.Infof("scheduler stopped")
			return
		case now := <-t.C:
			s.evaluate(ctx, now)
		}
	}
}

// seed suppresses a catch-up run on a brand-new installation. Without it, a
// package installed in the afternoon would start a full backup within seconds
// of the first repository being selected, because today's slot has "passed".
// A genuine catch-up still works: after the first real run there is a date on
// file, and a NAS that was off overnight sees yesterday's date and fires.
func (s *Scheduler) seed(now time.Time) {
	if s.state.LastRunDate() != "" {
		return
	}
	cfg := s.cfg.Get()
	now = now.In(cfg.Schedule.Location())
	due, err := dueAt(cfg.Schedule.Time, now)
	if err != nil || now.Before(due) {
		return
	}
	if err := s.state.MarkScheduledDay(now); err != nil {
		s.log.Warnf("could not record the initial schedule date: %v", err)
		return
	}
	s.log.Infof("today's slot (%s) has already passed on this first start - the first automatic run is tomorrow",
		cfg.Schedule.Time)
}

func (s *Scheduler) evaluate(ctx context.Context, now time.Time) {
	cfg := s.cfg.Get()
	if !cfg.Schedule.Enabled {
		return
	}

	now = now.In(cfg.Schedule.Location())
	due, err := dueAt(cfg.Schedule.Time, now)
	if err != nil {
		s.log.Errorf("invalid schedule time %q: %v", cfg.Schedule.Time, err)
		return
	}
	// Not yet time today.
	if now.Before(due) {
		return
	}
	// Already handled today. This also covers the catch-up case: if the NAS was
	// off at 03:00 and boots at 09:00, the run fires immediately because the
	// slot has passed and today is not marked done yet.
	if s.state.LastRunDate() == now.Format("2006-01-02") {
		return
	}

	// With automatic inclusion on, the run goes ahead even with nothing
	// selected: listing the account is how the first repositories arrive.
	if len(cfg.GitHub.Selected) == 0 && !cfg.GitHub.AutoInclude {
		s.log.Warnf("scheduled run skipped: no repositories selected")
		if err := s.state.MarkScheduledDay(now); err != nil {
			s.log.Errorf("could not record the skipped run: %v", err)
		}
		return
	}

	if _, err := s.runner.Run(ctx, backup.TriggerSchedule); err != nil {
		if errors.Is(err, backup.ErrAlreadyRunning) {
			// A manual run is in progress; the slot is picked up on the next
			// tick once it finishes.
			return
		}
		s.log.Errorf("scheduled run failed to start: %v", err)
	}
}

// Next returns the time of the next scheduled run, or the zero time when the
// schedule is disabled.
func (s *Scheduler) Next(now time.Time) time.Time {
	cfg := s.cfg.Get()
	if !cfg.Schedule.Enabled {
		return time.Time{}
	}
	now = now.In(cfg.Schedule.Location())
	due, err := dueAt(cfg.Schedule.Time, now)
	if err != nil {
		return time.Time{}
	}
	// Today's slot still counts if it has not run yet.
	if now.Before(due) || s.state.LastRunDate() != now.Format("2006-01-02") {
		return due
	}
	return due.AddDate(0, 0, 1)
}

// dueAt returns today's occurrence of the "HH:MM" schedule, in local time.
func dueAt(hhmm string, now time.Time) (time.Time, error) {
	h, m, err := parseHHMM(hhmm)
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location()), nil
}

func parseHHMM(s string) (hour, minute int, err error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, 0, errors.New("expected the format HH:MM")
	}
	if hour, err = strconv.Atoi(parts[0]); err != nil || hour < 0 || hour > 23 {
		return 0, 0, errors.New("hour must be between 00 and 23")
	}
	if minute, err = strconv.Atoi(parts[1]); err != nil || minute < 0 || minute > 59 {
		return 0, 0, errors.New("minute must be between 00 and 59")
	}
	return hour, minute, nil
}

func describe(t time.Time) string {
	if t.IsZero() {
		return "(schedule disabled)"
	}
	return t.Format("2006-01-02 15:04 MST (Z07:00)")
}

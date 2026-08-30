package scheduler

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
)

func newTestScheduler(t *testing.T, scheduleTime string) (*Scheduler, *config.Store, *backup.StateStore) {
	t.Helper()
	dir := t.TempDir()

	cfgStore, err := config.NewStore(filepath.Join(dir, "config.json"), filepath.Join(dir, ".key"))
	if err != nil {
		t.Fatalf("config store: %v", err)
	}
	if _, err := cfgStore.Update(func(c *config.Config) { c.Schedule.Time = scheduleTime }); err != nil {
		t.Fatalf("set schedule: %v", err)
	}

	stateStore, err := backup.NewStateStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("state store: %v", err)
	}

	log := logging.Discard()
	runner := backup.NewRunner(cfgStore, stateStore, log)
	return New(cfgStore, stateStore, runner, log), cfgStore, stateStore
}

func at(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.ParseInLocation("2006-01-02 15:04", value, time.Local)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return parsed
}

func TestNextRunBeforeAndAfterTheSlot(t *testing.T) {
	s, _, state := newTestScheduler(t, "03:00")

	morning := at(t, "2026-08-30 01:30")
	if got := s.Next(morning); !got.Equal(at(t, "2026-08-30 03:00")) {
		t.Errorf("before the slot: got %v, want today at 03:00", got)
	}

	// The slot has passed but today has not run: a catch-up is pending.
	afternoon := at(t, "2026-08-30 17:00")
	if got := s.Next(afternoon); !got.Equal(at(t, "2026-08-30 03:00")) {
		t.Errorf("catch-up pending: got %v, want today at 03:00", got)
	}

	// Once today is marked done, the next run moves to tomorrow.
	if err := state.MarkScheduledDay(afternoon); err != nil {
		t.Fatal(err)
	}
	if got := s.Next(afternoon); !got.Equal(at(t, "2026-08-31 03:00")) {
		t.Errorf("after today's run: got %v, want tomorrow at 03:00", got)
	}
}

func TestNextIsZeroWhenScheduleIsDisabled(t *testing.T) {
	s, cfgStore, _ := newTestScheduler(t, "03:00")
	if _, err := cfgStore.Update(func(c *config.Config) { c.Schedule.Enabled = false }); err != nil {
		t.Fatal(err)
	}
	if got := s.Next(time.Now()); !got.IsZero() {
		t.Errorf("got %v, want the zero time when the schedule is off", got)
	}
}

// A fresh install in the afternoon must not immediately start a full backup
// just because today's 03:00 slot is technically in the past.
func TestSeedSuppressesCatchUpOnFirstStart(t *testing.T) {
	s, _, state := newTestScheduler(t, "03:00")

	afternoon := at(t, "2026-08-30 17:00")
	s.seed(afternoon)

	if got := state.LastRunDate(); got != "2026-08-30" {
		t.Fatalf("seed recorded %q, want today's date", got)
	}
	if got := s.Next(afternoon); !got.Equal(at(t, "2026-08-31 03:00")) {
		t.Errorf("after seeding: got %v, want tomorrow at 03:00", got)
	}
}

func TestSeedDoesNothingBeforeTheSlot(t *testing.T) {
	s, _, state := newTestScheduler(t, "03:00")

	s.seed(at(t, "2026-08-30 01:00"))
	if got := state.LastRunDate(); got != "" {
		t.Errorf("seed recorded %q before the slot; it should have done nothing", got)
	}
}

// A NAS that was switched off overnight must still run its missed backup.
func TestSeedLeavesAGenuineCatchUpIntact(t *testing.T) {
	s, _, state := newTestScheduler(t, "03:00")

	// Yesterday ran; the machine was then off through this morning's slot.
	if err := state.MarkScheduledDay(at(t, "2026-08-29 03:00")); err != nil {
		t.Fatal(err)
	}

	boot := at(t, "2026-08-30 09:00")
	s.seed(boot)

	if got := state.LastRunDate(); got != "2026-08-29" {
		t.Errorf("seed overwrote the stored date with %q", got)
	}
	if got := s.Next(boot); !got.Equal(at(t, "2026-08-30 03:00")) {
		t.Errorf("got %v, want the missed slot to still be due", got)
	}
}

func TestParseHHMM(t *testing.T) {
	valid := map[string][2]int{
		"00:00": {0, 0},
		"03:00": {3, 0},
		"23:59": {23, 59},
		" 7:05": {7, 5},
	}
	for in, want := range valid {
		h, m, err := parseHHMM(in)
		if err != nil || h != want[0] || m != want[1] {
			t.Errorf("parseHHMM(%q) = %d,%d,%v; want %d,%d,nil", in, h, m, err, want[0], want[1])
		}
	}

	for _, in := range []string{"", "0300", "24:00", "12:60", "ab:cd", "1:2:3"} {
		if _, _, err := parseHHMM(in); err == nil {
			t.Errorf("parseHHMM(%q) should have failed", in)
		}
	}
}

// The schedule must follow the configured zone, not whatever zone the NAS or
// the test machine happens to be in.
func TestScheduleUsesTheConfiguredTimezone(t *testing.T) {
	s, cfgStore, _ := newTestScheduler(t, "03:00")
	if _, err := cfgStore.Update(func(c *config.Config) { c.Schedule.Timezone = "Pacific/Auckland" }); err != nil {
		t.Fatal(err)
	}

	next := s.Next(time.Now())
	if next.IsZero() {
		t.Fatal("no next run was scheduled")
	}
	if got := next.Location().String(); got != "Pacific/Auckland" {
		t.Errorf("next run is in zone %q, want Pacific/Auckland", got)
	}
	if h, m := next.Hour(), next.Minute(); h != 3 || m != 0 {
		t.Errorf("next run is at %02d:%02d local to the configured zone, want 03:00", h, m)
	}
}

func TestDefaultTimezoneIsBerlin(t *testing.T) {
	s, _, _ := newTestScheduler(t, "03:00")

	next := s.Next(time.Now())
	if got := next.Location().String(); got != "Europe/Berlin" {
		t.Errorf("default zone is %q, want Europe/Berlin", got)
	}
}

// Europe/Berlin switches to summer time on the last Sunday in March. The run
// must stay at 03:00 wall-clock on both sides of the switch rather than
// drifting by an hour.
func TestScheduleHoldsWallClockTimeAcrossTheDSTSwitch(t *testing.T) {
	s, _, state := newTestScheduler(t, "03:00")
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("load Europe/Berlin: %v", err)
	}

	// 2026-03-28 is the Saturday before the switch; 03:00 CET.
	before := time.Date(2026, 3, 28, 12, 0, 0, 0, berlin)
	if err := state.MarkScheduledDay(before); err != nil {
		t.Fatal(err)
	}
	next := s.Next(before)
	if next.Hour() != 3 || next.Day() != 29 {
		t.Errorf("got %v, want 2026-03-29 03:00", next)
	}
	if zone, _ := next.Zone(); zone != "CEST" {
		t.Errorf("the run after the switch is in %q, want CEST", zone)
	}

	// And the day before the switch it is still CET.
	if zone, _ := time.Date(2026, 3, 28, 3, 0, 0, 0, berlin).Zone(); zone != "CET" {
		t.Errorf("the day before the switch should be CET, got %q", zone)
	}
}

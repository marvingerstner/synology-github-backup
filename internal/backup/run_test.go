package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/github"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
)

// captureNotifier records what the report would have been sent for.
type captureNotifier struct {
	calls   int
	results []Result
}

func (c *captureNotifier) Notify(_ config.Config, r Result) {
	c.calls++
	c.results = append(c.results, r)
}

// runnerFixture wires a Runner against a local source repository so a complete
// run - list, clone, archive, retention, report - executes without network
// access or a token.
type runnerFixture struct {
	runner   *Runner
	cfgStore *config.Store
	state    *StateStore
	backups  string
	notifier *captureNotifier
}

func newRunnerFixture(t *testing.T, repoNames ...string) *runnerFixture {
	t.Helper()
	source := makeSourceRepo(t)

	stateDir := t.TempDir()
	backups := filepath.Join(t.TempDir(), "GitHub")

	cfgStore, err := config.NewStore(
		filepath.Join(stateDir, "config.json"), filepath.Join(stateDir, ".key"))
	if err != nil {
		t.Fatalf("config store: %v", err)
	}
	if _, err := cfgStore.Update(func(c *config.Config) {
		c.GitHub.Token = "ghp_notarealtokenbutlongenough123456"
		c.GitHub.Selected = repoNames
		c.Backup.Directory = backups
		c.Backup.RetentionDays = 7
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}

	stateStore, err := NewStateStore(filepath.Join(stateDir, "state.json"))
	if err != nil {
		t.Fatalf("state store: %v", err)
	}

	log := logging.Discard()
	runner := NewRunner(cfgStore, stateStore, log)
	runner.cloner.remoteURL = func(string) string { return source }
	runner.listRepos = func(context.Context, string) ([]github.Repository, github.RateLimit, error) {
		repos := make([]github.Repository, 0, len(repoNames))
		for _, name := range repoNames {
			repos = append(repos, github.Repository{
				FullName: name, DefaultBranch: "main",
				HTMLURL: "https://github.com/" + name,
			})
		}
		return repos, github.RateLimit{Remaining: 4999, Limit: 5000}, nil
	}

	notifier := &captureNotifier{}
	runner.SetNotifier(notifier)

	return &runnerFixture{runner: runner, cfgStore: cfgStore, state: stateStore,
		backups: backups, notifier: notifier}
}

func TestFullRunProducesDatedArchivesPerRepository(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world", "acme/tooling")

	result, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Error != "" {
		t.Fatalf("run reported a fatal error: %s", result.Error)
	}
	if result.Succeeded != 2 || result.Failed != 0 {
		t.Fatalf("succeeded=%d failed=%d, want 2 and 0", result.Succeeded, result.Failed)
	}
	if result.TotalBytes <= 0 {
		t.Error("the run reported no data written")
	}

	for _, want := range []string{"octocat__hello-world", "acme__tooling"} {
		dir := filepath.Join(f.backups, want)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("expected a folder %s: %v", want, err)
		}
		if len(entries) != 1 {
			t.Fatalf("%s holds %d files, want 1", want, len(entries))
		}

		name := entries[0].Name()
		if !strings.HasPrefix(name, want+"_") || !strings.HasSuffix(name, ".zip") {
			t.Errorf("archive is named %q, want %s_<date>_<time>.zip", name, want)
		}
		// The name must carry a usable date and time, which is what makes the
		// archives sortable and the retention sweep possible.
		if got := timestampOf(name, time.Time{}, time.Local); got.IsZero() {
			t.Errorf("no timestamp could be read back from %q", name)
		}
	}

	// The working directory must not survive the run.
	if entries, err := os.ReadDir(filepath.Join(f.backups, ".tmp")); err == nil && len(entries) > 0 {
		t.Errorf(".tmp still holds %d entries after the run", len(entries))
	}
}

func TestRunRecordsHistoryAndNotifies(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world")

	if _, err := f.runner.Run(context.Background(), TriggerSchedule); err != nil {
		t.Fatalf("Run: %v", err)
	}

	history := f.state.Get().History
	if len(history) != 1 {
		t.Fatalf("history holds %d runs, want 1", len(history))
	}
	if f.notifier.calls != 1 {
		t.Errorf("the notifier was called %d times, want 1", f.notifier.calls)
	}

	// A scheduled run marks the day so it does not repeat.
	if f.state.LastRunDate() == "" {
		t.Error("a scheduled run did not record the date")
	}

	// A manual run must not claim the day's scheduled slot.
	manualDay := f.state.LastRunDate()
	if _, err := f.runner.Run(context.Background(), TriggerManual); err != nil {
		t.Fatalf("manual Run: %v", err)
	}
	if f.state.LastRunDate() != manualDay {
		t.Error("a manual run overwrote the scheduled run date")
	}
}

func TestRetentionRunsAfterASuccessfulBackup(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world")

	repoDir := filepath.Join(f.backups, "octocat__hello-world")
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatal(err)
	}
	stale := writeArchive(t, repoDir, time.Now().AddDate(0, 0, -30), 128)

	result, err := f.runner.Run(context.Background(), TriggerManual)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Removed != 1 {
		t.Errorf("removed %d archives, want the one stale archive", result.Removed)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("the stale archive survived the run")
	}
}

// A repository that cannot be cloned must not take the rest of the run down,
// and must not trigger a retention sweep that could delete its last good copy.
func TestOneFailingRepositoryDoesNotStopTheRun(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world", "ghost/missing")

	source := f.runner.cloner.remoteURL("")
	f.runner.cloner.remoteURL = func(name string) string {
		if name == "ghost/missing" {
			return filepath.Join(t.TempDir(), "does-not-exist")
		}
		return source
	}

	// Give the failing repository an old archive that must be left alone.
	ghostDir := filepath.Join(f.backups, "ghost__missing")
	if err := os.MkdirAll(ghostDir, 0o750); err != nil {
		t.Fatal(err)
	}
	writeArchive(t, ghostDir, time.Now().AddDate(0, 0, -60), 64)
	survivor := writeArchive(t, ghostDir, time.Now().AddDate(0, 0, -50), 64)

	result, err := f.runner.Run(context.Background(), TriggerManual)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Succeeded != 1 || result.Failed != 1 {
		t.Fatalf("succeeded=%d failed=%d, want 1 and 1", result.Succeeded, result.Failed)
	}

	var failure RepoResult
	for _, r := range result.Repos {
		if r.FullName == "ghost/missing" {
			failure = r
		}
	}
	if failure.OK || failure.Error == "" {
		t.Error("the failing repository was not reported as a failure with a reason")
	}

	// The good repository still produced an archive.
	if entries, err := os.ReadDir(filepath.Join(f.backups, "octocat__hello-world")); err != nil || len(entries) != 1 {
		t.Errorf("the healthy repository produced %v (err %v), want one archive", entries, err)
	}
	// And the failing one kept its history untouched.
	if _, err := os.Stat(survivor); err != nil {
		t.Error("retention deleted archives of a repository whose backup had just failed")
	}
}

func TestRunAbortsWithAClearReasonWhenUnconfigured(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world")

	cases := map[string]func(*config.Config){
		"no token":       func(c *config.Config) { c.GitHub.Token = "" },
		"no directory":   func(c *config.Config) { c.Backup.Directory = "" },
		"nothing chosen": func(c *config.Config) { c.GitHub.Selected = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := f
			if _, err := f.cfgStore.Update(func(c *config.Config) {
				c.GitHub.Token = "ghp_notarealtokenbutlongenough123456"
				c.Backup.Directory = f.backups
				c.GitHub.Selected = []string{"octocat/hello-world"}
				mutate(c)
			}); err != nil {
				t.Fatal(err)
			}

			result, err := f.runner.Run(context.Background(), TriggerManual)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if result.Error == "" {
				t.Fatal("the run reported success despite an incomplete configuration")
			}
			if result.Succeeded != 0 {
				t.Errorf("succeeded=%d, want 0", result.Succeeded)
			}
		})
	}
}

func TestArchiveNamesDoNotCollideAcrossOwners(t *testing.T) {
	// Two different owners with the same repository name must not share a
	// folder, or one would silently overwrite the other's retention window.
	f := newRunnerFixture(t, "alice/tools", "bob/tools")

	if _, err := f.runner.Run(context.Background(), TriggerManual); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, want := range []string{"alice__tools", "bob__tools"} {
		if _, err := os.Stat(filepath.Join(f.backups, want)); err != nil {
			t.Errorf("expected a separate folder %s: %v", want, err)
		}
	}
}

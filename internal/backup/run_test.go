package backup

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"os/exec"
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

// fakeListing stands in for the GitHub account listing, so a test can let a
// repository appear between two runs.
func fakeListing(names ...string) func(context.Context, string) ([]github.Repository, github.RateLimit, error) {
	return func(context.Context, string) ([]github.Repository, github.RateLimit, error) {
		repos := make([]github.Repository, 0, len(names))
		for _, name := range names {
			repos = append(repos, github.Repository{
				FullName: name, DefaultBranch: "main",
				HTMLURL: "https://github.com/" + name,
			})
		}
		return repos, github.RateLimit{Remaining: 4999, Limit: 5000}, nil
	}
}

func TestAutomaticInclusionBacksUpARepositoryThatAppearsLater(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world")
	if _, err := f.cfgStore.Update(func(c *config.Config) { c.GitHub.AutoInclude = true }); err != nil {
		t.Fatalf("enable automatic inclusion: %v", err)
	}

	// The first run only records what the account holds.
	first, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if len(first.AutoAdded) != 0 {
		t.Fatalf("the first run adopted %v, want nothing", first.AutoAdded)
	}

	f.runner.listRepos = fakeListing("octocat/hello-world", "acme/tooling")

	second, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(second.AutoAdded) != 1 || second.AutoAdded[0] != "acme/tooling" {
		t.Fatalf("adopted %v, want acme/tooling", second.AutoAdded)
	}
	if second.Succeeded != 2 {
		t.Errorf("succeeded=%d, want both repositories backed up", second.Succeeded)
	}
	if _, err := os.Stat(filepath.Join(f.backups, "acme__tooling")); err != nil {
		t.Errorf("the adopted repository produced no archive folder: %v", err)
	}

	// The selection itself is updated, so the interface shows the repository as
	// chosen and a later run keeps backing it up.
	var found bool
	for _, name := range f.cfgStore.Get().GitHub.Selected {
		if name == "acme/tooling" {
			found = true
		}
	}
	if !found {
		t.Error("the adopted repository was not written to the stored selection")
	}
}

func TestAutomaticInclusionLeavesADeselectedRepositoryAlone(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world", "acme/tooling")
	if _, err := f.cfgStore.Update(func(c *config.Config) { c.GitHub.AutoInclude = true }); err != nil {
		t.Fatalf("enable automatic inclusion: %v", err)
	}
	if _, err := f.runner.Run(context.Background(), TriggerSchedule); err != nil {
		t.Fatalf("first run: %v", err)
	}

	// The user drops one repository from the selection. Automatic inclusion
	// must not undo that on the next run.
	if _, err := f.cfgStore.Update(func(c *config.Config) {
		c.GitHub.Selected = []string{"octocat/hello-world"}
	}); err != nil {
		t.Fatalf("deselect: %v", err)
	}

	second, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(second.AutoAdded) != 0 {
		t.Fatalf("a deselected repository was adopted again: %v", second.AutoAdded)
	}
	if second.Succeeded != 1 {
		t.Errorf("succeeded=%d, want only the one still selected", second.Succeeded)
	}
}

func TestRunWithAutomaticInclusionStillReportsAnEmptyAccount(t *testing.T) {
	// Nothing selected and nothing to adopt is the end of the run, not a
	// silent success.
	f := newRunnerFixture(t, "octocat/hello-world")
	if _, err := f.cfgStore.Update(func(c *config.Config) {
		c.GitHub.AutoInclude = true
		c.GitHub.Selected = nil
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	f.runner.listRepos = fakeListing()

	result, err := f.runner.Run(context.Background(), TriggerManual)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.ErrorCode != CodeNoSelection {
		t.Errorf("error code %q, want %q", result.ErrorCode, CodeNoSelection)
	}
}

func TestAutomaticModeDropsARepositoryThatNoLongerExists(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world", "acme/tooling")
	if _, err := f.cfgStore.Update(func(c *config.Config) { c.GitHub.AutoInclude = true }); err != nil {
		t.Fatalf("enable automatic inclusion: %v", err)
	}
	if _, err := f.runner.Run(context.Background(), TriggerSchedule); err != nil {
		t.Fatalf("first run: %v", err)
	}
	survivor := filepath.Join(f.backups, "acme__tooling")
	if _, err := os.Stat(survivor); err != nil {
		t.Fatalf("the first run wrote no archive for acme/tooling: %v", err)
	}

	// The repository is deleted on GitHub.
	f.runner.listRepos = fakeListing("octocat/hello-world")

	second, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(second.Vanished) != 1 || second.Vanished[0] != "acme/tooling" {
		t.Fatalf("vanished=%v, want acme/tooling", second.Vanished)
	}
	// It is reported, not counted as a failed backup.
	if second.Failed != 0 || second.Succeeded != 1 {
		t.Errorf("succeeded=%d failed=%d, want 1 and 0", second.Succeeded, second.Failed)
	}
	// But the run is not silent: "only on failures" must still send this.
	if second.OK() {
		t.Error("a run that lost a repository reported itself as unremarkable")
	}
	// The archives already written are never touched.
	if _, err := os.Stat(survivor); err != nil {
		t.Errorf("the archives of the deleted repository were removed: %v", err)
	}

	for _, name := range f.cfgStore.Get().GitHub.Selected {
		if name == "acme/tooling" {
			t.Fatal("the deleted repository is still selected and would be retried every run")
		}
	}

	// A third run has nothing left to say about it.
	third, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("third run: %v", err)
	}
	if len(third.Vanished) != 0 {
		t.Errorf("the next run reported %v again", third.Vanished)
	}
	if !third.OK() {
		t.Error("the next run was still marked as needing attention")
	}
}

func TestARepositoryThatComesBackIsPickedUpAgain(t *testing.T) {
	f := newRunnerFixture(t, "octocat/hello-world", "acme/tooling")
	if _, err := f.cfgStore.Update(func(c *config.Config) { c.GitHub.AutoInclude = true }); err != nil {
		t.Fatalf("enable automatic inclusion: %v", err)
	}
	if _, err := f.runner.Run(context.Background(), TriggerSchedule); err != nil {
		t.Fatalf("first run: %v", err)
	}

	f.runner.listRepos = fakeListing("octocat/hello-world")
	if _, err := f.runner.Run(context.Background(), TriggerSchedule); err != nil {
		t.Fatalf("second run: %v", err)
	}

	// Whatever made it disappear is over - a token that lost an organisation,
	// a repository restored from the trash. It counts as new and is adopted.
	f.runner.listRepos = fakeListing("octocat/hello-world", "acme/tooling")
	third, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("third run: %v", err)
	}
	if len(third.AutoAdded) != 1 || third.AutoAdded[0] != "acme/tooling" {
		t.Fatalf("auto added %v, want acme/tooling back", third.AutoAdded)
	}
	if third.Succeeded != 2 {
		t.Errorf("succeeded=%d, want both repositories again", third.Succeeded)
	}
}

func TestWithoutAutomaticModeAMissingRepositoryStaysSelected(t *testing.T) {
	// The selection is the user's own; nothing removes an entry behind their
	// back. The run reports the repository as a failure, as it always has.
	f := newRunnerFixture(t, "octocat/hello-world", "acme/tooling")
	f.runner.listRepos = fakeListing("octocat/hello-world")

	result, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.Vanished) != 0 {
		t.Errorf("vanished=%v, want nothing dropped", result.Vanished)
	}
	if result.Failed != 1 {
		t.Errorf("failed=%d, want the missing repository reported as a failure", result.Failed)
	}
	if len(f.cfgStore.Get().GitHub.Selected) != 2 {
		t.Error("the selection was changed although automatic mode is off")
	}
}

func TestAnEmptyAccountDoesNotWipeTheSelection(t *testing.T) {
	// A token that lost its permissions lists nothing. Taking that as "every
	// repository was deleted" would throw the whole selection away in one go.
	f := newRunnerFixture(t, "octocat/hello-world", "acme/tooling")
	if _, err := f.cfgStore.Update(func(c *config.Config) { c.GitHub.AutoInclude = true }); err != nil {
		t.Fatalf("enable automatic inclusion: %v", err)
	}
	f.runner.listRepos = fakeListing()

	result, err := f.runner.Run(context.Background(), TriggerSchedule)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.Vanished) != 0 {
		t.Errorf("vanished=%v, want nothing dropped", result.Vanished)
	}
	if len(f.cfgStore.Get().GitHub.Selected) != 2 {
		t.Fatalf("the selection is now %v, want both repositories kept",
			f.cfgStore.Get().GitHub.Selected)
	}
	// They are still reported, so the problem does not pass unnoticed.
	if result.Failed != 2 {
		t.Errorf("failed=%d, want both reported", result.Failed)
	}
}

// makeEmptySourceRepo is a repository that exists but holds no commit, which
// is what a repository created on GitHub a minute ago looks like.
func makeEmptySourceRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := filepath.Join(t.TempDir(), "empty.git")
	cmd := exec.Command("git", "init", "--bare", "--quiet", "--initial-branch=main", dir)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	return dir
}

// A repository with no commits has to be backed up, not reported as broken -
// and it has to work the same whether the NAS has a git binary or falls back
// to the built-in implementation, which is the case the package is built for.
func TestAnEmptyRepositoryIsBackedUpAndMarkedAsEmpty(t *testing.T) {
	for _, backend := range []string{"git binary", "built-in"} {
		t.Run(backend, func(t *testing.T) {
			f := newRunnerFixture(t, "octocat/fresh-repo")
			source := makeEmptySourceRepo(t)
			f.runner.cloner.remoteURL = func(string) string { return source }
			if backend == "built-in" {
				f.runner.cloner.GitBinary = ""
			}

			result, err := f.runner.Run(context.Background(), TriggerManual)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if result.Succeeded != 1 || result.Failed != 0 {
				t.Fatalf("succeeded=%d failed=%d, want the empty repository backed up: %+v",
					result.Succeeded, result.Failed, result.Repos)
			}

			rr := result.Repos[0]
			if !rr.Empty {
				t.Error("the repository was not marked as empty, so nothing tells the owner about it")
			}
			if rr.Branches != 0 || rr.Tags != 0 {
				t.Errorf("branches=%d tags=%d, want none", rr.Branches, rr.Tags)
			}
			if rr.Bytes <= 0 {
				t.Error("no archive was written for the empty repository")
			}

			// An archive really exists on disk, so a later restore has
			// something to look at.
			entries, err := os.ReadDir(filepath.Join(f.backups, "octocat__fresh-repo"))
			if err != nil || len(entries) != 1 {
				t.Fatalf("entries=%v err=%v, want one archive", entries, err)
			}

			// And it says so in a way a person can read.
			zipPath := filepath.Join(f.backups, "octocat__fresh-repo", entries[0].Name())
			note := readArchiveFile(t, zipPath, "BACKUP_INFO.txt")
			if !strings.Contains(note, "leer") {
				t.Errorf("the note in the archive does not mention that it is empty:\n%s", note)
			}
		})
	}
}

// A repository that is empty must not be mistaken for one whose backup went
// wrong: the run stays successful and keeps quiet for an "on failures only"
// recipient.
func TestAnEmptyRepositoryIsNotAFailure(t *testing.T) {
	f := newRunnerFixture(t, "octocat/fresh-repo")
	source := makeEmptySourceRepo(t)
	f.runner.cloner.remoteURL = func(string) string { return source }

	result, err := f.runner.Run(context.Background(), TriggerManual)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !result.OK() {
		t.Error("a run that backed up an empty repository reported itself as needing attention")
	}
}

// readArchiveFile returns one file out of a ZIP, for checking what the archive
// actually tells a person who opens it.
func readArchiveFile(t *testing.T, archivePath, name string) string {
	t.Helper()
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		defer rc.Close()
		body, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(body)
	}
	t.Fatalf("%s is not in the archive", name)
	return ""
}

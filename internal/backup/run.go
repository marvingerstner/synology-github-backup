// Package backup mirrors GitHub repositories into dated ZIP archives and
// enforces the retention policy.
package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/github"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
)

// Trigger records what started a run.
const (
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"
)

// ErrAlreadyRunning is returned when a run is requested while one is active.
var ErrAlreadyRunning = errors.New("a backup is already running")

// RepoResult is the outcome for a single repository.
type RepoResult struct {
	FullName  string `json:"full_name"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	Bytes     int64  `json:"bytes"`
	Seconds   int    `json:"seconds"`
	Branches  int    `json:"branches"`
	Tags      int    `json:"tags"`
	Archive   string `json:"archive,omitempty"`
	// Empty marks a repository that exists but holds no commits yet. It is
	// backed up like any other - the archive documents it as empty - and the
	// report says so, because an archive with nothing in it is otherwise
	// indistinguishable from a backup that went wrong.
	Empty bool `json:"empty,omitempty"`
}

// Result is the outcome of a whole run.
type Result struct {
	Trigger    string       `json:"trigger"`
	StartedAt  time.Time    `json:"started_at"`
	FinishedAt time.Time    `json:"finished_at"`
	Repos      []RepoResult `json:"repos"`
	Succeeded  int          `json:"succeeded"`
	Failed     int          `json:"failed"`
	TotalBytes int64        `json:"total_bytes"`
	Removed    int          `json:"removed"`
	FreedBytes int64        `json:"freed_bytes"`
	// AutoAdded names the repositories this run picked up on its own because
	// automatic inclusion is switched on. The report mentions them, since a
	// repository joining the backup set is worth knowing about.
	AutoAdded []string `json:"auto_added,omitempty"`
	// Vanished names repositories that were selected but no longer exist on
	// GitHub. They were dropped from the selection, so no later run tries to
	// clone them again; their archives are left untouched.
	Vanished []string `json:"vanished,omitempty"`
	// Error holds a failure that stopped the run before any repository was
	// processed, such as an unreachable backup directory. ErrorCode names it
	// in a form the interface can translate.
	Error     string `json:"error,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
}

// OK reports whether the run finished with nothing to report. A repository
// that disappeared is not a failure of the run, but it is something the owner
// has to hear about, so it keeps a report set to "only on failures" coming.
func (r Result) OK() bool { return r.Error == "" && r.Failed == 0 && len(r.Vanished) == 0 }

// Duration is how long the run took.
func (r Result) Duration() time.Duration { return r.FinishedAt.Sub(r.StartedAt) }

// Progress is the live view of the running backup, polled by the UI.
type Progress struct {
	Running   bool      `json:"running"`
	Trigger   string    `json:"trigger,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
	Current   string    `json:"current,omitempty"`
	Done      int       `json:"done"`
	Total     int       `json:"total"`
}

// Notifier is told about a finished run so a report can be sent.
type Notifier interface {
	Notify(cfg config.Config, r Result)
}

// Runner executes backup runs. Only one runs at a time.
type Runner struct {
	cfg    *config.Store
	state  *StateStore
	cloner *Cloner
	log    *logging.Logger

	notifier Notifier

	// listRepos fetches the account's repositories. It is a field so tests can
	// exercise a full run without reaching GitHub.
	listRepos func(ctx context.Context, token string) ([]github.Repository, github.RateLimit, error)

	// running guards the whole run; TryLock gives callers ErrAlreadyRunning
	// instead of queueing behind a multi-hour job.
	running sync.Mutex

	progressMu sync.RWMutex
	progress   Progress

	cancelMu sync.Mutex
	cancel   context.CancelFunc
}

// NewRunner wires a runner to its configuration and state.
func NewRunner(cfg *config.Store, state *StateStore, log *logging.Logger) *Runner {
	return &Runner{
		cfg: cfg, state: state, cloner: NewCloner(log), log: log,
		listRepos: func(ctx context.Context, token string) ([]github.Repository, github.RateLimit, error) {
			return github.New(token).ListRepositories(ctx)
		},
	}
}

// SetNotifier installs the component that sends the report mail.
func (r *Runner) SetNotifier(n Notifier) { r.notifier = n }

// Strategy names the clone backend in use.
func (r *Runner) Strategy() string { return r.cloner.Strategy() }

// Progress returns the live state of the current run.
func (r *Runner) Progress() Progress {
	r.progressMu.RLock()
	defer r.progressMu.RUnlock()
	return r.progress
}

// Cancel stops a running backup after the current repository finishes its
// current operation.
func (r *Runner) Cancel() {
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	if r.cancel != nil {
		r.cancel()
	}
}

// Run performs a backup of every selected repository.
func (r *Runner) Run(ctx context.Context, trigger string) (Result, error) {
	if !r.running.TryLock() {
		return Result{}, ErrAlreadyRunning
	}
	defer r.running.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	r.cancelMu.Lock()
	r.cancel = cancel
	r.cancelMu.Unlock()
	defer func() {
		cancel()
		r.cancelMu.Lock()
		r.cancel = nil
		r.cancelMu.Unlock()
	}()

	cfg := r.cfg.Get()
	loc := cfg.Schedule.Location()
	result := Result{Trigger: trigger, StartedAt: time.Now().In(loc)}

	r.setProgress(Progress{Running: true, Trigger: trigger, StartedAt: result.StartedAt, Total: len(cfg.GitHub.Selected)})
	defer r.setProgress(Progress{})

	r.log.Infof("backup started (%s), %d repositories selected", trigger, len(cfg.GitHub.Selected))

	if err := r.precheck(cfg); err != nil {
		result.Error, result.ErrorCode = err.Error(), CodeOf(err)
		result.FinishedAt = time.Now().In(loc)
		r.log.Errorf("backup aborted: %v", err)
		r.finish(cfg, result)
		return result, nil
	}

	sel, err := r.resolve(ctx, cfg)
	if err != nil {
		result.Error, result.ErrorCode = err.Error(), CodeOf(err)
		result.FinishedAt = time.Now().In(loc)
		r.log.Errorf("backup aborted: %v", err)
		r.finish(cfg, result)
		return result, nil
	}
	result.AutoAdded, result.Vanished = sel.added, sel.vanished
	repos := sel.repos
	if len(repos) == 0 {
		result.Error, result.ErrorCode = "no repositories selected", CodeNoSelection
		result.FinishedAt = time.Now().In(loc)
		r.log.Errorf("backup aborted: %s", result.Error)
		r.finish(cfg, result)
		return result, nil
	}
	r.setProgress(Progress{Running: true, Trigger: trigger, StartedAt: result.StartedAt, Total: len(repos)})

	tmpRoot := filepath.Join(cfg.Backup.Directory, ".tmp")
	if err := os.MkdirAll(tmpRoot, 0o750); err != nil {
		result.Error = fmt.Sprintf("cannot create working directory %s: %v", tmpRoot, err)
		result.ErrorCode = CodeDirNotWritable
		result.FinishedAt = time.Now().In(loc)
		r.finish(cfg, result)
		return result, nil
	}
	// Clear leftovers from a previous crash before starting.
	r.cleanupStale(tmpRoot)

	for i, repo := range repos {
		if ctx.Err() != nil {
			r.log.Warnf("backup cancelled after %d of %d repositories", i, len(repos))
			break
		}
		r.setProgress(Progress{
			Running: true, Trigger: trigger, StartedAt: result.StartedAt,
			Current: repo.FullName, Done: i, Total: len(repos),
		})

		rr := r.backupOne(ctx, cfg, repo, tmpRoot, loc)
		result.Repos = append(result.Repos, rr)
		if rr.OK {
			result.Succeeded++
			result.TotalBytes += rr.Bytes
		} else {
			result.Failed++
		}
	}

	removed, freed := r.applyRetention(cfg, result.Repos, loc)
	result.Removed, result.FreedBytes = removed, freed

	result.FinishedAt = time.Now().In(loc)
	r.log.Infof("backup finished in %s: %d ok, %d failed, %s written, %d old archive(s) removed",
		result.Duration().Round(time.Second), result.Succeeded, result.Failed,
		HumanBytes(result.TotalBytes), result.Removed)

	r.finish(cfg, result)
	return result, nil
}

// precheck validates everything that would otherwise only surface halfway
// through a run.
func (r *Runner) precheck(cfg config.Config) error {
	if cfg.GitHub.Token == "" {
		return codef(CodeNoToken, "no GitHub token configured")
	}
	if cfg.Backup.Directory == "" {
		return codef(CodeNoDirectory, "no backup directory configured")
	}
	if err := CheckDirectory(cfg.Backup.Directory); err != nil {
		return withCode(CodeDirNotWritable, err)
	}
	// With automatic inclusion on, an empty selection is not yet a reason to
	// stop: listing the account may fill it. The check is repeated after
	// discovery, where an empty result really is the end of the run.
	if len(cfg.GitHub.Selected) == 0 && !cfg.GitHub.AutoInclude {
		return codef(CodeNoSelection, "no repositories selected")
	}
	return nil
}

// resolve fetches current metadata for the selected repositories. Selections
// that no longer exist are reported as failures rather than silently dropped,
// because a repository vanishing is exactly what a backup should tell you about.
// selection is what resolving the account produced: the repositories to back
// up this run, and the changes the run made to the stored selection.
type selection struct {
	repos    []github.Repository
	added    []string
	vanished []string
}

func (r *Runner) resolve(ctx context.Context, cfg config.Config) (selection, error) {
	var sel selection
	all, rate, err := r.listRepos(ctx, cfg.GitHub.Token)
	if err != nil {
		return sel, err
	}
	if rate.Limit > 0 {
		r.log.Infof("GitHub API budget: %d of %d remaining", rate.Remaining, rate.Limit)
	}

	byName := make(map[string]github.Repository, len(all))
	names := make([]string, 0, len(all))
	for _, repo := range all {
		byName[repo.FullName] = repo
		names = append(names, repo.FullName)
	}

	// Recording what the account holds is what lets the next run tell a new
	// repository from one that was deliberately left out.
	selected := cfg.GitHub.Selected
	sel.added, err = r.cfg.Discover(names)
	if err != nil {
		r.log.Warnf("could not record the repositories found in the account: %v", err)
	} else if len(sel.added) > 0 {
		r.log.Infof("%d new repository(s) added to the backup automatically: %s",
			len(sel.added), strings.Join(sel.added, ", "))
		selected = r.cfg.Get().GitHub.Selected
	}

	// An account that lists nothing at all while repositories are selected is
	// far more likely a token that lost its permissions than every repository
	// being deleted at once - so nothing is dropped on the strength of it.
	tidy := cfg.GitHub.AutoInclude && len(all) > 0
	if cfg.GitHub.AutoInclude && len(all) == 0 && len(selected) > 0 {
		r.log.Warnf("the account lists no repositories at all - the selection is left untouched")
	}

	out := make([]github.Repository, 0, len(selected))
	for _, name := range selected {
		repo, ok := byName[name]
		if !ok {
			// In automatic mode the selection is the app's to keep tidy: a
			// repository the account no longer holds is dropped and named in
			// the report, rather than failing every run from now on.
			if tidy {
				sel.vanished = append(sel.vanished, name)
				continue
			}
			r.log.Warnf("%s is selected but not visible to this token - skipping", name)
			// Synthesise an entry so the run reports it as a failure.
			repo = github.Repository{FullName: name}
		}
		out = append(out, repo)
	}

	if len(sel.vanished) > 0 {
		r.log.Warnf("%d repository(s) no longer exist in the account and were removed from the selection: %s",
			len(sel.vanished), strings.Join(sel.vanished, ", "))
		if err := r.cfg.Forget(sel.vanished); err != nil {
			r.log.Errorf("could not update the selection: %v", err)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].FullName < out[j].FullName })
	sel.repos = out
	return sel, nil
}

func (r *Runner) backupOne(ctx context.Context, cfg config.Config, repo github.Repository, tmpRoot string, loc *time.Location) RepoResult {
	started := time.Now().In(loc)
	res := RepoResult{FullName: repo.FullName}

	if repo.HTMLURL == "" {
		res.Error = fmt.Sprintf("%s is selected but not visible to this token", repo.FullName)
		res.ErrorCode = CodeRepoNotVisible
		res.Seconds = int(time.Since(started).Seconds())
		r.log.Errorf("%s", res.Error)
		return res
	}

	base := archiveBase(repo.FullName)
	repoDir := filepath.Join(cfg.Backup.Directory, base)
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		res.Error, res.ErrorCode = fmt.Sprintf("cannot create %s: %v", repoDir, err), CodeDirNotWritable
		res.Seconds = int(time.Since(started).Seconds())
		return res
	}

	work, err := os.MkdirTemp(tmpRoot, base+"-")
	if err != nil {
		res.Error, res.ErrorCode = fmt.Sprintf("cannot create working directory: %v", err), CodeDirNotWritable
		res.Seconds = int(time.Since(started).Seconds())
		return res
	}
	defer os.RemoveAll(work)

	bare := filepath.Join(work, shortName(repo.FullName)+".git")
	r.log.Infof("cloning %s", repo.FullName)
	if err := r.cloner.Mirror(ctx, repo.FullName, cfg.GitHub.Token, bare); err != nil {
		res.Error, res.ErrorCode = logging.Redact(err.Error()), CodeCloneFailed
		if ctx.Err() != nil {
			res.ErrorCode = CodeCancelled
		}
		res.Seconds = int(time.Since(started).Seconds())
		r.log.Errorf("%s: %s", repo.FullName, res.Error)
		return res
	}

	stats, err := inspect(bare)
	if err != nil {
		// Not fatal: the clone is on disk and worth archiving even if the ref
		// summary could not be read.
		r.log.Warnf("%s: could not read ref summary: %v", repo.FullName, err)
	} else if stats.Branches == 0 && stats.Tags == 0 && stats.Head == "" {
		// Only trust this when the refs were actually readable; a failed
		// inspection leaves the same zeroes behind.
		res.Empty = true
		r.log.Infof("%s has no commits yet - the archive documents it as empty", repo.FullName)
	}
	res.Branches, res.Tags = stats.Branches, stats.Tags

	name := fmt.Sprintf("%s_%s.zip", base, started.Format(stampLayout))
	dest := filepath.Join(repoDir, name)

	warn := func(format string, args ...any) {
		r.log.Warnf("%s: "+format, append([]any{repo.FullName}, args...)...)
	}
	size, err := archive(bare, dest, manifest{
		FullName:  repo.FullName,
		HTMLURL:   repo.HTMLURL,
		Branch:    repo.DefaultBranch,
		CreatedAt: started,
		Stats:     stats,
		Language:  cfg.Language,
	}, warn)
	if err != nil {
		res.Error, res.ErrorCode = err.Error(), CodeArchiveFailed
		res.Seconds = int(time.Since(started).Seconds())
		r.log.Errorf("%s: %s", repo.FullName, res.Error)
		return res
	}

	res.OK = true
	res.Bytes = size
	res.Archive = name
	res.Seconds = int(time.Since(started).Seconds())
	r.log.Infof("%s: %s, %d branches, %d tags, %s",
		repo.FullName, name, res.Branches, res.Tags, HumanBytes(size))
	return res
}

// applyRetention sweeps only the repositories that were backed up successfully
// this run. Sweeping a repository whose clone just failed could delete its last
// good archive.
func (r *Runner) applyRetention(cfg config.Config, results []RepoResult, loc *time.Location) (removed int, freed int64) {
	now := time.Now().In(loc)
	for _, rr := range results {
		if !rr.OK {
			continue
		}
		dir := filepath.Join(cfg.Backup.Directory, archiveBase(rr.FullName))
		n, bytes, err := purge(dir, cfg.Backup.RetentionDays, now, loc)
		if err != nil {
			r.log.Warnf("retention for %s: %v", rr.FullName, err)
		}
		removed += n
		freed += bytes
	}
	if removed > 0 {
		r.log.Infof("retention removed %d archive(s), freeing %s", removed, HumanBytes(freed))
	}
	return removed, freed
}

func (r *Runner) finish(cfg config.Config, res Result) {
	if err := r.state.Record(res); err != nil {
		r.log.Errorf("could not save run history: %v", err)
	}
	if r.notifier != nil {
		r.notifier.Notify(cfg, res)
	}
}

// cleanupStale removes working directories left behind by a killed process.
func (r *Runner) cleanupStale(tmpRoot string) {
	entries, err := os.ReadDir(tmpRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		p := filepath.Join(tmpRoot, e.Name())
		if err := os.RemoveAll(p); err != nil {
			r.log.Warnf("could not clean up %s: %v", p, err)
			continue
		}
		r.log.Infof("removed leftover working directory %s", e.Name())
	}
}

func (r *Runner) setProgress(p Progress) {
	r.progressMu.Lock()
	r.progress = p
	r.progressMu.Unlock()
}

// CheckDirectory verifies that dir exists (creating it if possible) and that
// this process can actually write into it. On DSM the second part is the one
// that usually fails, because the package service account has no permission on
// the shared folder.
func CheckDirectory(dir string) error {
	if dir == "" {
		return errors.New("no directory given")
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%s is not an absolute path", dir)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("cannot create %s: %w", dir, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("cannot access %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s exists but is not a directory", dir)
	}

	probe := filepath.Join(dir, ".githubbackup-write-test")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return fmt.Errorf("no write permission in %s: %w", dir, err)
	}
	f.Close()
	os.Remove(probe)
	return nil
}

// HumanBytes formats a byte count for display.
func HumanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 3; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

func shortName(fullName string) string {
	if i := filepath.Base(fullName); i != "" {
		return sanitise(i)
	}
	return "repository"
}

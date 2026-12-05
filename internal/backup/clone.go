package backup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"

	"github.com/marvingerstner/synology-github-backup/internal/logging"
)

// gitCandidates are the places a git binary shows up on DSM: the standard
// path, the Git Server package, and Entware.
var gitCandidates = []string{
	"/usr/bin/git",
	"/usr/local/bin/git",
	"/volume1/@appstore/Git/bin/git",
	"/opt/bin/git",
}

// cloneTimeout bounds a single repository clone so one wedged transfer cannot
// stall the whole run.
const cloneTimeout = 2 * time.Hour

// Cloner produces a bare mirror clone of a repository.
type Cloner struct {
	// GitBinary is the resolved path to git, or "" to use the pure-Go
	// implementation.
	GitBinary string
	log       *logging.Logger

	// remoteURL maps a repository name to its clone URL. Tests point it at a
	// local repository so the clone paths can be exercised without network
	// access or a token.
	remoteURL func(fullName string) string
}

// NewCloner picks the fastest available clone strategy: the system git binary
// if one exists, otherwise the bundled pure-Go implementation.
func NewCloner(log *logging.Logger) *Cloner {
	c := &Cloner{log: log, remoteURL: githubURL}
	if path, ok := findGit(); ok {
		c.GitBinary = path
		log.Infof("using system git at %s", path)
	} else {
		log.Infof("no system git found, using the built-in Go implementation")
	}
	return c
}

// Strategy names the clone backend, for display in the UI.
func (c *Cloner) Strategy() string {
	if c.GitBinary != "" {
		return "git (" + c.GitBinary + ")"
	}
	return "go-git (built-in)"
}

// Mirror clones fullName into dst as a bare mirror: every branch, tag and note,
// with the full history. token is used for authentication and is kept out of
// argv by passing it through the URL only for go-git, and through a credential
// helper-free askpass-less environment for the binary.
func (c *Cloner) Mirror(ctx context.Context, fullName, token, dst string) error {
	ctx, cancel := context.WithTimeout(ctx, cloneTimeout)
	defer cancel()

	if c.GitBinary != "" {
		return c.mirrorWithBinary(ctx, fullName, token, dst)
	}
	return c.mirrorWithGoGit(ctx, fullName, token, dst)
}

func (c *Cloner) mirrorWithBinary(ctx context.Context, fullName, token, dst string) error {
	cmd := exec.CommandContext(ctx, c.GitBinary, "clone", "--mirror", "--quiet", c.remoteURL(fullName), dst)
	cmd.Env = append(os.Environ(),
		// Never let git block on an interactive prompt when auth fails.
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GCM_INTERACTIVE=never",
		// Supply the token out of band so it never appears in the process
		// list, where any user on the NAS could read it.
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basicAuth("x-access-token", token),
	)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = nil

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("clone timed out after %s", cloneTimeout)
		}
		if msg == "" {
			return fmt.Errorf("git clone failed: %w", err)
		}
		return fmt.Errorf("git clone failed: %s", logging.Redact(msg))
	}
	return nil
}

func (c *Cloner) mirrorWithGoGit(ctx context.Context, fullName, token, dst string) error {
	opts := &gogit.CloneOptions{URL: c.remoteURL(fullName), Mirror: true}
	// go-git rejects HTTP auth on a local path, so only attach it for remotes.
	if strings.HasPrefix(opts.URL, "http://") || strings.HasPrefix(opts.URL, "https://") {
		opts.Auth = &githttp.BasicAuth{Username: "x-access-token", Password: token}
	}
	_, err := gogit.PlainCloneContext(ctx, dst, true, opts)
	switch {
	case err == nil:
		return nil
	case ctx.Err() == context.DeadlineExceeded:
		return fmt.Errorf("clone timed out after %s", cloneTimeout)
	case err == transport.ErrEmptyRemoteRepository:
		// A repository with no commits yet is a valid state, not a failure.
		// go-git deletes the destination again when it finds the remote
		// empty, so the bare repository the archive step expects has to be
		// created here; the archive then documents the repository as empty
		// rather than the run reporting it as broken.
		c.log.Infof("%s has no commits yet, archiving it as an empty repository", fullName)
		if err := os.RemoveAll(dst); err != nil {
			return fmt.Errorf("clean up after empty clone: %w", err)
		}
		if _, err := gogit.PlainInit(dst, true); err != nil {
			return fmt.Errorf("prepare empty repository: %w", err)
		}
		return nil
	case err == transport.ErrAuthenticationRequired || err == transport.ErrAuthorizationFailed:
		return fmt.Errorf("GitHub rejected the token for %s - check that it grants access to this repository", fullName)
	default:
		return fmt.Errorf("clone failed: %s", logging.Redact(err.Error()))
	}
}

// githubURL is the production mapping from repository name to clone URL.
func githubURL(fullName string) string {
	return fmt.Sprintf("https://github.com/%s.git", fullName)
}

// findGit returns the first usable git binary from gitCandidates, falling back
// to whatever is on PATH.
func findGit() (string, bool) {
	for _, candidate := range gitCandidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, true
		}
	}
	if path, err := exec.LookPath("git"); err == nil {
		return path, true
	}
	return "", false
}

func basicAuth(user, pass string) string {
	return base64Std(user + ":" + pass)
}

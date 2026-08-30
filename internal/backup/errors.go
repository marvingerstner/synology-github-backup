package backup

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/marvingerstner/synology-github-backup/internal/github"
)

// Error codes are stable identifiers for the failures a user can actually act
// on. The interface and the report translate them; the accompanying English
// message carries the technical detail and is shown as-is when no translation
// exists.
const (
	CodeNoToken           = "no_token"
	CodeNoDirectory       = "no_directory"
	CodeNoSelection       = "no_selection"
	CodeDirNotWritable    = "dir_not_writable"
	CodeGitHubAuth        = "github_auth"
	CodeGitHubForbidden   = "github_forbidden"
	CodeGitHubNotFound    = "github_not_found"
	CodeGitHubUnreachable = "github_unreachable"
	CodeRepoNotVisible    = "repo_not_visible"
	CodeCloneFailed       = "clone_failed"
	CodeArchiveFailed     = "archive_failed"
	CodeCancelled         = "cancelled"
)

// coded pairs a machine-readable code with a human-readable message.
type coded struct {
	code string
	err  error
}

func (c coded) Error() string { return c.err.Error() }
func (c coded) Unwrap() error { return c.err }

// withCode tags err so the interface can translate it.
func withCode(code string, err error) error {
	if err == nil {
		return nil
	}
	return coded{code: code, err: err}
}

// codef builds a tagged error from a format string.
func codef(code, format string, args ...any) error {
	return coded{code: code, err: fmt.Errorf(format, args...)}
}

// CodeOf returns the code attached to err, or "" when it carries none.
func CodeOf(err error) string {
	var c coded
	if errors.As(err, &c) {
		return c.code
	}
	// GitHub errors arrive untagged from the client package; map them here so
	// the client stays free of presentation concerns.
	var ghErr *github.Error
	if errors.As(err, &ghErr) {
		switch ghErr.StatusCode {
		case http.StatusUnauthorized:
			return CodeGitHubAuth
		case http.StatusForbidden:
			return CodeGitHubForbidden
		case http.StatusNotFound:
			return CodeGitHubNotFound
		}
	}
	return ""
}

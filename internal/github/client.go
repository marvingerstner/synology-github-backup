// Package github is a small, dependency-free client for the parts of the
// GitHub REST API this application needs: identifying the token owner and
// listing the repositories it can reach.
package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	apiBase   = "https://api.github.com"
	apiAccept = "application/vnd.github+json"
	apiVer    = "2022-11-28"
	// maxPages caps pagination so a broken Link header cannot spin forever.
	maxPages = 100
)

// Client talks to the GitHub REST API with a personal access token.
type Client struct {
	token string
	http  *http.Client
}

// New returns a client using token for authentication.
func New(token string) *Client {
	return &Client{
		token: token,
		http:  &http.Client{Timeout: 60 * time.Second},
	}
}

// User is the account a token belongs to.
type User struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

// Repository is the subset of repository metadata the UI and backup need.
type Repository struct {
	FullName      string    `json:"full_name"`
	Name          string    `json:"name"`
	Private       bool      `json:"private"`
	Fork          bool      `json:"fork"`
	Archived      bool      `json:"archived"`
	SizeKB        int64     `json:"size"`
	DefaultBranch string    `json:"default_branch"`
	HTMLURL       string    `json:"html_url"`
	CloneURL      string    `json:"clone_url"`
	PushedAt      time.Time `json:"pushed_at"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
}

// RateLimit reports how much API budget is left after a call.
type RateLimit struct {
	Remaining int
	Limit     int
	Reset     time.Time
}

// Whoami verifies the token and returns the account it belongs to.
func (c *Client) Whoami(ctx context.Context) (User, error) {
	var u User
	if _, err := c.get(ctx, apiBase+"/user", &u); err != nil {
		return User{}, err
	}
	return u, nil
}

// ListRepositories returns every repository the token can read, across the
// user's own account and any organisation they belong to.
func (c *Client) ListRepositories(ctx context.Context) ([]Repository, RateLimit, error) {
	next := apiBase + "/user/repos?" + url.Values{
		"per_page":    {"100"},
		"affiliation": {"owner,collaborator,organization_member"},
		"sort":        {"full_name"},
	}.Encode()

	var (
		all  []Repository
		rate RateLimit
	)
	for page := 0; next != "" && page < maxPages; page++ {
		var batch []Repository
		resp, err := c.get(ctx, next, &batch)
		if err != nil {
			return nil, rate, err
		}
		all = append(all, batch...)
		rate = parseRate(resp.Header)
		next = nextLink(resp.Header.Get("Link"))
	}

	sort.Slice(all, func(i, j int) bool {
		return strings.ToLower(all[i].FullName) < strings.ToLower(all[j].FullName)
	})
	return all, rate, nil
}

// CloneURLWithToken builds an authenticated HTTPS clone URL. The token is
// placed in the userinfo section, which git never writes to disk for a
// one-shot clone.
func CloneURLWithToken(fullName, token string) string {
	return fmt.Sprintf("https://x-access-token:%s@github.com/%s.git",
		url.QueryEscape(token), fullName)
}

func (c *Client) get(ctx context.Context, rawURL string, into any) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", apiAccept)
	req.Header.Set("X-GitHub-Api-Version", apiVer)
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", "GitHubBackup-Synology")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call GitHub: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return resp, apiError(resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return resp, fmt.Errorf("decode GitHub response: %w", err)
	}
	return resp, nil
}

// Error describes a non-200 response in terms the UI can show directly.
type Error struct {
	StatusCode int
	Message    string
}

func (e *Error) Error() string {
	switch e.StatusCode {
	case http.StatusUnauthorized:
		return "GitHub rejected the token (401) - it is invalid or has been revoked"
	case http.StatusForbidden:
		return "GitHub denied the request (403) - missing scope or rate limit exceeded: " + e.Message
	case http.StatusNotFound:
		return "GitHub returned 404 - the resource does not exist or the token cannot see it"
	default:
		return fmt.Sprintf("GitHub returned %d: %s", e.StatusCode, e.Message)
	}
}

func apiError(resp *http.Response) error {
	var body struct {
		Message string `json:"message"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return &Error{StatusCode: resp.StatusCode, Message: body.Message}
}

func parseRate(h http.Header) RateLimit {
	var r RateLimit
	r.Remaining, _ = strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	r.Limit, _ = strconv.Atoi(h.Get("X-RateLimit-Limit"))
	if sec, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && sec > 0 {
		r.Reset = time.Unix(sec, 0)
	}
	return r
}

var linkRel = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="([^"]+)"`)

// nextLink extracts the rel="next" URL from a Link header.
func nextLink(header string) string {
	for _, m := range linkRel.FindAllStringSubmatch(header, -1) {
		if m[2] == "next" {
			return m[1]
		}
	}
	return ""
}

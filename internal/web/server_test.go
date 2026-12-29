package web

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
	"github.com/marvingerstner/synology-github-backup/internal/scheduler"
)

type harness struct {
	t      *testing.T
	server *httptest.Server
	client *http.Client
	cfg    *config.Store
	csrf   string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()

	cfgStore, err := config.NewStore(filepath.Join(dir, "config.json"), filepath.Join(dir, ".key"))
	if err != nil {
		t.Fatalf("config store: %v", err)
	}
	stateStore, err := backup.NewStateStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("state store: %v", err)
	}

	log := logging.Discard()
	runner := backup.NewRunner(cfgStore, stateStore, log)
	sched := scheduler.New(cfgStore, stateStore, runner, log)

	srv, err := New(cfgStore, stateStore, runner, sched, log, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	jar := &cookieJar{}
	return &harness{t: t, server: ts, client: &http.Client{Jar: jar}, cfg: cfgStore}
}

func (h *harness) do(method, path, body string) (*http.Response, string) {
	h.t.Helper()
	req, err := http.NewRequest(method, h.server.URL+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatalf("build request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.csrf != "" {
		req.Header.Set(csrfHeader, h.csrf)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read body: %v", err)
	}
	return resp, string(raw)
}

// setUp completes the first-run flow and keeps the resulting CSRF token.
func (h *harness) setUp(password string) {
	h.t.Helper()
	resp, body := h.do(http.MethodPost, "/api/session/setup",
		`{"password":"`+password+`","language":"de"}`)
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("setup returned %d: %s", resp.StatusCode, body)
	}

	var out struct {
		CSRF string `json:"csrf"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		h.t.Fatalf("decode setup response: %v", err)
	}
	h.csrf = out.CSRF
}

func TestProtectedEndpointsRejectAnonymousCallers(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	// Drop the session, keeping the harness otherwise identical.
	h.client.Jar = &cookieJar{}
	h.csrf = ""

	for _, path := range []string{"/api/config", "/api/status", "/api/repositories", "/api/history", "/api/log"} {
		resp, _ := h.do(http.MethodGet, path, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s returned %d, want 401", path, resp.StatusCode)
		}
	}

	resp, _ := h.do(http.MethodPost, "/api/run", "{}")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST /api/run returned %d, want 401", resp.StatusCode)
	}
}

func TestWritesRequireTheCSRFToken(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	good := h.csrf
	h.csrf = "wrong-token"
	resp, _ := h.do(http.MethodPut, "/api/config", `{"language":"en"}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("with a wrong CSRF token: got %d, want 403", resp.StatusCode)
	}

	h.csrf = good
	resp, body := h.do(http.MethodPut, "/api/config", `{"language":"en"}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("with the correct token: got %d: %s", resp.StatusCode, body)
	}

	// Reads stay available without the header.
	h.csrf = ""
	if resp, _ := h.do(http.MethodGet, "/api/config", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("GET with no CSRF header returned %d, want 200", resp.StatusCode)
	}
}

func TestConfigEndpointNeverReturnsSecrets(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	const token = "ghp_averyrealisticlookingtoken123456789"
	resp, body := h.do(http.MethodPut, "/api/config",
		`{"token":"`+token+`","smtp_host":"smtp.example.com","smtp_from":"a@b.c",`+
			`"smtp_to":"d@e.f","smtp_password":"mailpassword"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/config returned %d: %s", resp.StatusCode, body)
	}

	_, body = h.do(http.MethodGet, "/api/config", "")
	for _, secret := range []string{token, "mailpassword"} {
		if strings.Contains(body, secret) {
			t.Errorf("GET /api/config leaked %q:\n%s", secret, body)
		}
	}

	var view configView
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if !view.TokenSet || !view.SMTPPasswordSet {
		t.Error("the view does not report that secrets are stored")
	}

	// The password hash must not be exposed either.
	if strings.Contains(body, "password_hash") {
		t.Error("GET /api/config exposed the password hash field")
	}
}

func TestOmittedSecretsAreKeptOnUpdate(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	const token = "ghp_averyrealisticlookingtoken123456789"
	h.do(http.MethodPut, "/api/config", `{"token":"`+token+`"}`)

	// A later save that does not mention the token must not wipe it.
	h.do(http.MethodPut, "/api/config", `{"retention_days":14}`)

	cfg := h.cfg.Get()
	if cfg.GitHub.Token != token {
		t.Errorf("token after an unrelated save: %q, want it unchanged", cfg.GitHub.Token)
	}
	if cfg.Backup.RetentionDays != 14 {
		t.Errorf("retention was not applied: %d", cfg.Backup.RetentionDays)
	}
}

func TestSetupCannotRunTwice(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	resp, _ := h.do(http.MethodPost, "/api/session/setup", `{"password":"anotherpassword"}`)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("second setup returned %d, want 409", resp.StatusCode)
	}
}

func TestSetupRejectsAShortPassword(t *testing.T) {
	h := newHarness(t)
	resp, _ := h.do(http.MethodPost, "/api/session/setup", `{"password":"short"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("got %d, want 400", resp.StatusCode)
	}
	if h.cfg.Get().IsSetUp() {
		t.Error("a too-short password was stored anyway")
	}
}

func TestLoginRejectsTheWrongPassword(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")
	h.client.Jar = &cookieJar{}
	h.csrf = ""

	resp, _ := h.do(http.MethodPost, "/api/session/login", `{"password":"not-it"}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password returned %d, want 401", resp.StatusCode)
	}

	resp, body := h.do(http.MethodPost, "/api/session/login", `{"password":"testpassword"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("correct password returned %d: %s", resp.StatusCode, body)
	}
}

func TestChangingThePasswordInvalidatesSessions(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	resp, body := h.do(http.MethodPost, "/api/config/password",
		`{"current":"testpassword","new":"a-brand-new-password"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("password change returned %d: %s", resp.StatusCode, body)
	}

	if resp, _ := h.do(http.MethodGet, "/api/config", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the old session still works after a password change: %d", resp.StatusCode)
	}
}

func TestInvalidSettingsAreRejected(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	for _, body := range []string{
		`{"schedule_time":"25:00"}`,
		`{"retention_days":0}`,
		`{"directory":"relative/path"}`,
		`{"language":"xx"}`,
	} {
		resp, _ := h.do(http.MethodPut, "/api/config", body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("PUT %s returned %d, want 400", body, resp.StatusCode)
		}
	}
}

func TestIndexIsServedWithSecurityHeaders(t *testing.T) {
	h := newHarness(t)
	resp, body := h.do(http.MethodGet, "/", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / returned %d", resp.StatusCode)
	}
	if !strings.Contains(body, "GitHub Backup") {
		t.Error("the served page does not look like the application")
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("missing or weak CSP: %q", csp)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("missing X-Content-Type-Options")
	}
}

func TestAssetsAreEmbedded(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{"/app.js", "/style.css", "/icon.svg", "/i18n/de.json", "/i18n/en.json"} {
		resp, body := h.do(http.MethodGet, path, "")
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s returned %d", path, resp.StatusCode)
		}
		if len(body) == 0 {
			t.Errorf("GET %s returned an empty body", path)
		}
	}
}

// cookieJar is a minimal jar; net/http/cookiejar needs a public suffix list
// that httptest's 127.0.0.1 host does not exercise usefully.
type cookieJar struct {
	cookies []*http.Cookie
}

func (j *cookieJar) SetCookies(_ *url.URL, cookies []*http.Cookie) {
	for _, c := range cookies {
		j.remove(c.Name)
		if c.MaxAge >= 0 && c.Value != "" {
			j.cookies = append(j.cookies, c)
		}
	}
}

func (j *cookieJar) Cookies(_ *url.URL) []*http.Cookie { return j.cookies }

func (j *cookieJar) remove(name string) {
	kept := j.cookies[:0]
	for _, c := range j.cookies {
		if c.Name != name {
			kept = append(kept, c)
		}
	}
	j.cookies = kept
}

func TestTimezoneRoundTripAndValidation(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	// The default the package ships with.
	_, body := h.do(http.MethodGet, "/api/config", "")
	var view configView
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if view.Timezone != "Europe/Berlin" {
		t.Errorf("default time zone is %q, want Europe/Berlin", view.Timezone)
	}

	if resp, body := h.do(http.MethodPut, "/api/config", `{"timezone":"America/New_York"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("valid zone returned %d: %s", resp.StatusCode, body)
	}
	if got := h.cfg.Get().Schedule.Timezone; got != "America/New_York" {
		t.Errorf("stored zone is %q", got)
	}

	resp, _ := h.do(http.MethodPut, "/api/config", `{"timezone":"Mars/Olympus_Mons"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an unknown zone returned %d, want 400", resp.StatusCode)
	}
	if got := h.cfg.Get().Schedule.Timezone; got != "America/New_York" {
		t.Errorf("a rejected zone changed the stored value to %q", got)
	}
}

// The interface translates backend error codes by key. If a code is added on
// the Go side without a matching entry in every language file, the user sees
// the untranslated English detail instead - this catches that drift.
func TestEveryErrorCodeHasATranslation(t *testing.T) {
	codes := []string{
		backup.CodeNoToken, backup.CodeNoDirectory, backup.CodeNoSelection,
		backup.CodeDirNotWritable, backup.CodeGitHubAuth, backup.CodeGitHubForbidden,
		backup.CodeGitHubNotFound, backup.CodeGitHubUnreachable,
		backup.CodeRepoNotVisible, backup.CodeCloneFailed,
		backup.CodeArchiveFailed, backup.CodeCancelled,
	}

	for _, lang := range config.Languages {
		raw, err := assetsFS.ReadFile("assets/i18n/" + lang + ".json")
		if err != nil {
			t.Fatalf("read %s translations: %v", lang, err)
		}
		var strings_ map[string]string
		if err := json.Unmarshal(raw, &strings_); err != nil {
			t.Fatalf("parse %s translations: %v", lang, err)
		}
		for _, code := range codes {
			if _, ok := strings_["error."+code]; !ok {
				t.Errorf("%s.json is missing the key \"error.%s\"", lang, code)
			}
		}
	}
}

// All language files must define exactly the same keys, or switching language
// blanks out parts of the interface.
func TestTranslationFilesDefineTheSameKeys(t *testing.T) {
	load := func(lang string) map[string]string {
		t.Helper()
		raw, err := assetsFS.ReadFile("assets/i18n/" + lang + ".json")
		if err != nil {
			t.Fatalf("read %s: %v", lang, err)
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("parse %s: %v", lang, err)
		}
		return m
	}

	en := load("en")
	if len(en) == 0 {
		t.Fatal("en.json is empty")
	}
	placeholder := regexp.MustCompile(`\{\w+\}`)
	placeholders := func(text string) []string {
		found := placeholder.FindAllString(text, -1)
		slices.Sort(found)
		return slices.Compact(found)
	}
	for _, lang := range config.Languages {
		translated := load(lang)
		for key, text := range en {
			got, ok := translated[key]
			if !ok {
				t.Errorf("key %q exists in en.json but not in %s.json", key, lang)
			} else if !slices.Equal(placeholders(got), placeholders(text)) {
				t.Errorf("%s.json: placeholders of %q differ from en.json", lang, key)
			}
		}
		for key := range translated {
			if _, ok := en[key]; !ok {
				t.Errorf("key %q exists in %s.json but not in en.json", key, lang)
			}
		}
	}
}

// doAsHost sends a request that claims to have arrived under another name, the
// way a browser on the LAN reaching the NAS by host name does.
func (h *harness) doAsHost(method, path, host string) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(method, h.server.URL+path, nil)
	if err != nil {
		h.t.Fatalf("build request: %v", err)
	}
	req.Host = host
	if h.csrf != "" {
		req.Header.Set(csrfHeader, h.csrf)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp
}

func TestInterfaceAddressIsTakenFromTheBrowser(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	if got := h.cfg.Get().WebURL; got != "" {
		t.Fatalf("address is %q before any usable request, want empty", got)
	}

	h.doAsHost(http.MethodGet, "/api/status", "diskstation:8477")
	if got := h.cfg.Get().WebURL; got != "http://diskstation:8477" {
		t.Fatalf("address is %q, want the address the browser used", got)
	}

	// Once recorded it stands: a later request under a different name must not
	// overwrite what the user may have corrected by hand.
	h.doAsHost(http.MethodGet, "/api/status", "other-nas:8477")
	if got := h.cfg.Get().WebURL; got != "http://diskstation:8477" {
		t.Errorf("address changed to %q behind the user's back", got)
	}
}

func TestInterfaceAddressIsEditableAndClearable(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	resp, body := h.do(http.MethodPut, "/api/config", `{"web_url":"https://nas.example.com/"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT returned %d: %s", resp.StatusCode, body)
	}
	if got := h.cfg.Get().WebURL; got != "https://nas.example.com" {
		t.Errorf("stored %q, want the address without its trailing slash", got)
	}

	resp, body = h.do(http.MethodPut, "/api/config", `{"web_url":"not a url at all"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an unusable address was accepted: %d %s", resp.StatusCode, body)
	}

	// Saving it empty asks for a fresh detection.
	if resp, body := h.do(http.MethodPut, "/api/config", `{"web_url":""}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("clearing the address returned %d: %s", resp.StatusCode, body)
	}
	h.doAsHost(http.MethodGet, "/api/status", "diskstation:8477")
	if got := h.cfg.Get().WebURL; got != "http://diskstation:8477" {
		t.Errorf("address is %q after being cleared, want a fresh detection", got)
	}
}

func TestAutomaticInclusionIsSavedAndReported(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	resp, body := h.do(http.MethodPut, "/api/config", `{"auto_include":true}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT returned %d: %s", resp.StatusCode, body)
	}
	if !h.cfg.Get().GitHub.AutoInclude {
		t.Error("the setting was not stored")
	}

	_, body = h.do(http.MethodGet, "/api/config", "")
	var view struct {
		AutoInclude bool `json:"auto_include"`
	}
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if !view.AutoInclude {
		t.Errorf("the interface is not told about the setting: %s", body)
	}
}

func TestRequestOriginRejectsWhatWouldBeADeadLink(t *testing.T) {
	cases := map[string]string{
		"diskstation:8477":  "http://diskstation:8477",
		"nas.example.com":   "http://nas.example.com",
		"192.168.1.20:8477": "http://192.168.1.20:8477",
		"localhost:8477":    "",
		"127.0.0.1:8477":    "",
		"[::1]:8477":        "",
		"evil host":         "",
		"nas/../../etc":     "",
		"":                  "",
	}
	for host, want := range cases {
		r := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		r.Host = host
		if got := requestOrigin(r); got != want {
			t.Errorf("host %q: got %q, want %q", host, got, want)
		}
	}
}

func TestRequestOriginFollowsAReverseProxy(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	r.Host = "diskstation:8477"
	r.Header.Set("X-Forwarded-Host", "github-backup.example.com")
	r.Header.Set("X-Forwarded-Proto", "https")

	if got, want := requestOrigin(r), "https://github-backup.example.com"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// withLocalAddr fakes the server side of the connection, which is where the
// NAS's own address on the browser's network comes from.
func withLocalAddr(r *http.Request, addr string) *http.Request {
	resolved, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		panic(err)
	}
	return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, resolved))
}

func TestLinkAddressPrefersTheIPOverTheName(t *testing.T) {
	// A report is read on a phone that may not resolve the name the browser
	// used, so the link carries the address the connection arrived on.
	r := withLocalAddr(httptest.NewRequest(http.MethodGet, "/api/status", nil), "192.168.1.20:8477")
	r.Host = "diskstation:8477"

	if got, want := requestOrigin(r), "http://192.168.1.20:8477"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLinkAddressKeepsAnIPTheBrowserAlreadyUsed(t *testing.T) {
	r := withLocalAddr(httptest.NewRequest(http.MethodGet, "/api/status", nil), "192.168.1.20:8477")
	r.Host = "10.0.0.5:5001"

	if got, want := requestOrigin(r), "http://10.0.0.5:5001"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLinkAddressKeepsTheNameBehindAReverseProxy(t *testing.T) {
	// There the IP is the proxy's and would not be reachable at all.
	r := withLocalAddr(httptest.NewRequest(http.MethodGet, "/api/status", nil), "192.168.1.20:8477")
	r.Host = "diskstation:8477"
	r.Header.Set("X-Forwarded-Host", "backup.example.com")
	r.Header.Set("X-Forwarded-Proto", "https")

	if got, want := requestOrigin(r), "https://backup.example.com"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLinkAddressKeepsTheNameWhenThereIsNoUsableIP(t *testing.T) {
	// A loopback connection says nothing about how the NAS is reached.
	r := withLocalAddr(httptest.NewRequest(http.MethodGet, "/api/status", nil), "127.0.0.1:8477")
	r.Host = "diskstation:8477"

	if got, want := requestOrigin(r), "http://diskstation:8477"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReportLanguageIsChosenSeparately(t *testing.T) {
	h := newHarness(t)
	h.setUp("testpassword")

	// The interface was set up in German; the report is wanted in English.
	resp, body := h.do(http.MethodPut, "/api/config", `{"mail_language":"en"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT returned %d: %s", resp.StatusCode, body)
	}
	cfg := h.cfg.Get()
	if cfg.Language != "de" {
		t.Fatalf("interface language is %q, want it untouched", cfg.Language)
	}
	if got := cfg.MailLanguage(); got != "en" {
		t.Errorf("report language is %q, want en", got)
	}

	// Cleared, the report follows the interface again.
	if resp, body := h.do(http.MethodPut, "/api/config", `{"mail_language":""}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("clearing returned %d: %s", resp.StatusCode, body)
	}
	if got := h.cfg.Get().MailLanguage(); got != "de" {
		t.Errorf("report language is %q, want it to follow the interface", got)
	}

	if resp, _ := h.do(http.MethodPut, "/api/config", `{"mail_language":"xx"}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an unsupported report language was accepted: %d", resp.StatusCode)
	}
}

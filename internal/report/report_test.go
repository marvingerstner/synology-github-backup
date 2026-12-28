package report

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
)

func successfulRun() backup.Result {
	start := time.Date(2026, 8, 30, 3, 0, 0, 0, time.UTC)
	return backup.Result{
		Trigger:    backup.TriggerSchedule,
		StartedAt:  start,
		FinishedAt: start.Add(4 * time.Minute),
		Succeeded:  3,
		TotalBytes: 12_582_912,
		Repos: []backup.RepoResult{
			{FullName: "octocat/one", OK: true, Bytes: 4_194_304, Branches: 2, Tags: 1, Seconds: 30},
			{FullName: "octocat/two", OK: true, Bytes: 4_194_304, Branches: 1, Seconds: 40},
			{FullName: "octocat/three", OK: true, Bytes: 4_194_304, Branches: 5, Tags: 9, Seconds: 50},
		},
	}
}

func failedRun() backup.Result {
	r := successfulRun()
	r.Repos[1].OK = false
	r.Repos[1].Error = "GitHub rejected the token"
	r.Succeeded, r.Failed = 2, 1
	return r
}

func TestSubjectReflectsTheOutcome(t *testing.T) {
	okDE, _, _ := Compose("de", successfulRun(), "")
	if !strings.Contains(okDE, "3") || !strings.Contains(okDE, "gesichert") {
		t.Errorf("German success subject: %q", okDE)
	}

	okEN, _, _ := Compose("en", successfulRun(), "")
	if !strings.Contains(okEN, "3") || !strings.Contains(okEN, "backed up") {
		t.Errorf("English success subject: %q", okEN)
	}

	failDE, _, _ := Compose("de", failedRun(), "")
	if !strings.Contains(failDE, "1") || !strings.Contains(failDE, "fehlgeschlagen") {
		t.Errorf("German failure subject: %q", failDE)
	}

	aborted := backup.Result{Error: "no backup directory configured", StartedAt: time.Now(), FinishedAt: time.Now()}
	abortedEN, plain, _ := Compose("en", aborted, "")
	if !strings.Contains(abortedEN, "aborted") {
		t.Errorf("aborted subject: %q", abortedEN)
	}
	if !strings.Contains(plain, "no backup directory configured") {
		t.Error("the aborted body does not name the cause")
	}
}

func TestBothBodiesListEveryRepository(t *testing.T) {
	for _, lang := range config.Languages {
		_, plain, htmlBody := Compose(lang, failedRun(), "")
		for _, name := range []string{"octocat/one", "octocat/two", "octocat/three"} {
			if !strings.Contains(plain, name) {
				t.Errorf("%s plain body is missing %s", lang, name)
			}
			if !strings.Contains(htmlBody, name) {
				t.Errorf("%s HTML body is missing %s", lang, name)
			}
		}
		if !strings.Contains(plain, "GitHub rejected the token") {
			t.Errorf("%s plain body is missing the failure reason", lang)
		}
	}
}

func TestHTMLBodyEscapesRepositoryContent(t *testing.T) {
	r := successfulRun()
	r.Repos[0].FullName = `octocat/<script>alert(1)</script>`
	r.Repos[0].OK = false
	r.Repos[0].Error = `<img src=x onerror=alert(2)>`

	_, _, htmlBody := Compose("en", r, "")
	// Escaping the angle brackets is what disarms these values: the payload
	// then renders as visible text rather than as a tag.
	for _, raw := range []string{"<script>", "<img src=x"} {
		if strings.Contains(htmlBody, raw) {
			t.Errorf("repository text was interpolated into the HTML unescaped (%q):\n%s", raw, htmlBody)
		}
	}
	for _, escaped := range []string{"&lt;script&gt;", "&lt;img src=x onerror=alert(2)&gt;"} {
		if !strings.Contains(htmlBody, escaped) {
			t.Errorf("expected the escaped form %q; the value was dropped rather than escaped", escaped)
		}
	}
}

func TestEveryLanguageHasACompleteReport(t *testing.T) {
	for _, lang := range config.Languages {
		entry, ok := catalogue[lang]
		if !ok {
			t.Errorf("no report texts for %q", lang)
			continue
		}
		for fields, i := reflect.ValueOf(entry), 0; i < fields.NumField(); i++ {
			if fields.Field(i).String() == "" {
				t.Errorf("%s report text %q is empty", lang, fields.Type().Field(i).Name)
			}
		}
		for code := range errorCatalogue["en"] {
			if errorCatalogue[lang][code] == "" {
				t.Errorf("%s report has no sentence for error code %q", lang, code)
			}
		}
	}
}

func TestUnknownLanguageFallsBackToEnglish(t *testing.T) {
	subject, _, _ := Compose("xx", successfulRun(), "")
	if !strings.Contains(subject, "backed up") {
		t.Errorf("got %q, want the English fallback", subject)
	}
}

func TestNotifyRespectsTheMailMode(t *testing.T) {
	cases := []struct {
		mode config.MailMode
		ok   bool
		want bool
	}{
		{config.MailAlways, true, true},
		{config.MailAlways, false, true},
		{config.MailOnError, true, false},
		{config.MailOnError, false, true},
		{config.MailNever, true, false},
		{config.MailNever, false, false},
	}

	for _, c := range cases {
		var sent bool
		n := &Notifier{
			log: logging.Discard(),
			send: func(config.SMTP, string, string, string) error {
				sent = true
				return nil
			},
		}

		cfg := config.Default()
		cfg.SMTP.Mode = c.mode
		cfg.SMTP.Host = "smtp.example.com"

		run := successfulRun()
		if !c.ok {
			run = failedRun()
		}
		n.Notify(cfg, run)

		if sent != c.want {
			t.Errorf("mode %q with ok=%v: sent=%v, want %v", c.mode, c.ok, sent, c.want)
		}
	}
}

func TestNotifyDoesNotSendWithoutAServer(t *testing.T) {
	var sent bool
	n := &Notifier{
		log:  logging.Discard(),
		send: func(config.SMTP, string, string, string) error { sent = true; return nil },
	}

	cfg := config.Default()
	cfg.SMTP.Mode = config.MailAlways
	cfg.SMTP.Host = ""
	n.Notify(cfg, successfulRun())

	if sent {
		t.Error("a mail was attempted although no server is configured")
	}
}

func TestErrorCodesAreTranslated(t *testing.T) {
	aborted := backup.Result{
		Error:     "GitHub rejected the token (401) - it is invalid or has been revoked",
		ErrorCode: backup.CodeGitHubAuth,
		StartedAt: time.Now(), FinishedAt: time.Now(),
	}

	_, plainDE, htmlDE := Compose("de", aborted, "")
	if !strings.Contains(plainDE, "GitHub hat den Token abgelehnt") {
		t.Errorf("the German body does not carry the translated reason:\n%s", plainDE)
	}
	if !strings.Contains(htmlDE, "GitHub hat den Token abgelehnt") {
		t.Error("the German HTML body does not carry the translated reason")
	}
	// The English detail is kept alongside, since it is what makes a failure
	// diagnosable.
	if !strings.Contains(plainDE, "401") {
		t.Error("the technical detail was dropped from the German body")
	}

	_, plainEN, _ := Compose("en", aborted, "")
	if !strings.Contains(plainEN, "GitHub rejected the token") {
		t.Errorf("the English body lost the reason:\n%s", plainEN)
	}
}

func TestPerRepositoryErrorCodesAreTranslated(t *testing.T) {
	r := successfulRun()
	r.Repos[0].OK = false
	r.Repos[0].Error = "octocat/one is selected but not visible to this token"
	r.Repos[0].ErrorCode = backup.CodeRepoNotVisible
	r.Failed, r.Succeeded = 1, 2

	_, plain, _ := Compose("de", r, "")
	if !strings.Contains(plain, "nicht mehr sichtbar") {
		t.Errorf("the per-repository reason was not translated:\n%s", plain)
	}
}

func TestUnknownErrorCodeFallsBackToTheDetail(t *testing.T) {
	aborted := backup.Result{
		Error: "something specific went wrong", ErrorCode: "not_a_known_code",
		StartedAt: time.Now(), FinishedAt: time.Now(),
	}
	_, plain, _ := Compose("de", aborted, "")
	if !strings.Contains(plain, "something specific went wrong") {
		t.Errorf("an untranslatable error lost its message:\n%s", plain)
	}
}

// Umlauts in the German labels must not throw the aligned columns off, which
// byte-based padding would do.
func TestGermanPlainBodyColumnsStayAligned(t *testing.T) {
	_, plain, _ := Compose("de", successfulRun(), "")

	var widths []int
	for _, line := range strings.Split(plain, "\n") {
		idx := strings.Index(line, ": ")
		if idx < 0 || !strings.HasPrefix(line, strings.TrimSpace(line)) {
			continue
		}
		if value := strings.TrimLeft(line[idx+1:], " "); value != "" {
			widths = append(widths, len([]rune(line))-len([]rune(value)))
		}
	}
	if len(widths) < 5 {
		t.Fatalf("found only %d label lines to compare", len(widths))
	}
	for i, w := range widths {
		if w != widths[0] {
			t.Errorf("line %d starts its value at column %d, the first at %d:\n%s",
				i, w, widths[0], plain)
			break
		}
	}
}

func TestReportLinksBackToTheInterface(t *testing.T) {
	const link = "http://diskstation:8477"

	for _, run := range []backup.Result{successfulRun(), failedRun()} {
		_, plain, htmlBody := Compose("de", run, link)
		if !strings.Contains(plain, link) {
			t.Errorf("the plain body carries no link to the interface:\n%s", plain)
		}
		if !strings.Contains(htmlBody, `href="`+link+`"`) {
			t.Errorf("the HTML body carries no link to the interface:\n%s", htmlBody)
		}
	}

	// An aborted run is the case the link exists for.
	aborted := backup.Result{
		Error: "no backup directory configured", ErrorCode: backup.CodeNoDirectory,
		StartedAt: time.Now(), FinishedAt: time.Now(),
	}
	_, plain, htmlBody := Compose("en", aborted, link)
	if !strings.Contains(plain, link) || !strings.Contains(htmlBody, link) {
		t.Error("an aborted run was reported without a link to the interface")
	}
}

func TestReportWithoutAnAddressCarriesNoLink(t *testing.T) {
	_, plain, htmlBody := Compose("de", successfulRun(), "")
	if strings.Contains(plain, "http") {
		t.Errorf("the plain body invented a link:\n%s", plain)
	}
	if strings.Contains(htmlBody, "<a href") {
		t.Errorf("the HTML body invented a link:\n%s", htmlBody)
	}
}

// A hand-edited configuration file is the only way such a value can arrive,
// but a "javascript:" href in someone's mail client is not an acceptable
// outcome of it.
func TestOnlyHTTPAddressesBecomeLinks(t *testing.T) {
	for _, raw := range []string{"javascript:alert(1)", "file:///etc/passwd", "nas:8477", " "} {
		_, plain, htmlBody := Compose("en", successfulRun(), raw)
		if strings.Contains(htmlBody, "<a href") {
			t.Errorf("%q was turned into a link:\n%s", raw, htmlBody)
		}
		if strings.Contains(plain, strings.TrimSpace(raw)) && strings.TrimSpace(raw) != "" {
			t.Errorf("%q reached the plain body", raw)
		}
	}
}

func TestAdoptedRepositoriesAreNamedInTheReport(t *testing.T) {
	run := successfulRun()
	run.AutoAdded = []string{"octocat/three"}

	for _, lang := range config.Languages {
		_, plain, htmlBody := Compose(lang, run, "")
		if !strings.Contains(plain, "octocat/three") {
			t.Errorf("%s plain body does not name the adopted repository", lang)
		}
		if !strings.Contains(htmlBody, "octocat/three") {
			t.Errorf("%s HTML body does not name the adopted repository", lang)
		}
	}

	_, plainDE, _ := Compose("de", run, "")
	if !strings.Contains(plainDE, "Neu aufgenommen") {
		t.Errorf("the German body has no label for the adopted repositories:\n%s", plainDE)
	}
}

func TestNotifyUsesTheConfiguredAddress(t *testing.T) {
	var body string
	n := &Notifier{
		log: logging.Discard(),
		send: func(_ config.SMTP, _, plain, _ string) error {
			body = plain
			return nil
		},
	}

	cfg := config.Default()
	cfg.SMTP.Host = "smtp.example.com"
	cfg.WebURL = "https://nas.example.com"
	n.Notify(cfg, successfulRun())

	if !strings.Contains(body, "https://nas.example.com") {
		t.Errorf("the sent report does not link to the configured address:\n%s", body)
	}
}

func TestAVanishedRepositoryIsSpelledOutInTheReport(t *testing.T) {
	run := successfulRun()
	run.Vanished = []string{"octocat/deleted-repo"}

	subject, plain, htmlBody := Compose("de", run, "")
	if !strings.Contains(subject, "nicht mehr vorhanden") {
		t.Errorf("the subject says nothing about it: %q", subject)
	}
	for _, body := range []string{plain, htmlBody} {
		if !strings.Contains(body, "octocat/deleted-repo") {
			t.Errorf("the repository is not named:\n%s", body)
		}
		// The reader has to be told what happens next, or they will go looking
		// for the setting themselves.
		if !strings.Contains(body, "aus der Auswahl entfernt") {
			t.Errorf("the body does not say the selection was changed:\n%s", body)
		}
	}

	_, plainEN, _ := Compose("en", run, "")
	if !strings.Contains(plainEN, "removed from the selection") {
		t.Errorf("the English body does not say what happened:\n%s", plainEN)
	}
}

func TestAVanishedRepositoryStillReachesAnOnFailureRecipient(t *testing.T) {
	var sent bool
	n := &Notifier{
		log:  logging.Discard(),
		send: func(config.SMTP, string, string, string) error { sent = true; return nil },
	}

	cfg := config.Default()
	cfg.SMTP.Host = "smtp.example.com"
	cfg.SMTP.Mode = config.MailOnError

	run := successfulRun()
	run.Vanished = []string{"octocat/deleted-repo"}
	n.Notify(cfg, run)

	if !sent {
		t.Error("nobody was told that a repository disappeared")
	}
}

func TestTheReportLanguageCanDifferFromTheInterface(t *testing.T) {
	var subject string
	n := &Notifier{
		log: logging.Discard(),
		send: func(_ config.SMTP, s, _, _ string) error {
			subject = s
			return nil
		},
	}

	cfg := config.Default() // interface in German
	cfg.SMTP.Host = "smtp.example.com"
	cfg.SMTP.Language = "en"
	n.Notify(cfg, successfulRun())

	if !strings.Contains(subject, "backed up") {
		t.Errorf("subject is %q, want the English report", subject)
	}
}

func TestAnEmptyRepositoryIsNamedAsEmptyNotAsPlainOK(t *testing.T) {
	run := successfulRun()
	run.Repos[1].Empty = true
	run.Repos[1].Branches, run.Repos[1].Tags = 0, 0

	for _, lang := range config.Languages {
		_, plain, htmlBody := Compose(lang, run, "")
		word := map[string]string{"de": "Leer", "en": "Empty", "fr": "Vide"}[lang]
		for name, body := range map[string]string{"plain": plain, "html": htmlBody} {
			if !strings.Contains(body, word) {
				t.Errorf("%s %s body never says the repository is empty:\n%s", lang, name, body)
			}
			if !strings.Contains(body, "octocat/two") {
				t.Errorf("%s %s body does not name it", lang, name)
			}
		}
		// It is not a failure and must not be dressed up as one.
		if strings.Contains(plain, "[Fehler] octocat/two") || strings.Contains(plain, "[Failed] octocat/two") ||
			strings.Contains(plain, "[Échec] octocat/two") {
			t.Errorf("%s: the empty repository was reported as a failure:\n%s", lang, plain)
		}
	}

	// The run as a whole stays unremarkable, so nobody is paged over it.
	if !run.OK() {
		t.Error("an empty repository made the run look like it needs attention")
	}
}

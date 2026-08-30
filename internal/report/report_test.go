package report

import (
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
	okDE, _, _ := Compose("de", successfulRun())
	if !strings.Contains(okDE, "3") || !strings.Contains(okDE, "gesichert") {
		t.Errorf("German success subject: %q", okDE)
	}

	okEN, _, _ := Compose("en", successfulRun())
	if !strings.Contains(okEN, "3") || !strings.Contains(okEN, "backed up") {
		t.Errorf("English success subject: %q", okEN)
	}

	failDE, _, _ := Compose("de", failedRun())
	if !strings.Contains(failDE, "1") || !strings.Contains(failDE, "fehlgeschlagen") {
		t.Errorf("German failure subject: %q", failDE)
	}

	aborted := backup.Result{Error: "no backup directory configured", StartedAt: time.Now(), FinishedAt: time.Now()}
	abortedEN, plain, _ := Compose("en", aborted)
	if !strings.Contains(abortedEN, "aborted") {
		t.Errorf("aborted subject: %q", abortedEN)
	}
	if !strings.Contains(plain, "no backup directory configured") {
		t.Error("the aborted body does not name the cause")
	}
}

func TestBothBodiesListEveryRepository(t *testing.T) {
	for _, lang := range []string{"de", "en"} {
		_, plain, htmlBody := Compose(lang, failedRun())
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

	_, _, htmlBody := Compose("en", r)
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

func TestUnknownLanguageFallsBackToEnglish(t *testing.T) {
	subject, _, _ := Compose("fr", successfulRun())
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

	_, plainDE, htmlDE := Compose("de", aborted)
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

	_, plainEN, _ := Compose("en", aborted)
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

	_, plain, _ := Compose("de", r)
	if !strings.Contains(plain, "nicht mehr sichtbar") {
		t.Errorf("the per-repository reason was not translated:\n%s", plain)
	}
}

func TestUnknownErrorCodeFallsBackToTheDetail(t *testing.T) {
	aborted := backup.Result{
		Error: "something specific went wrong", ErrorCode: "not_a_known_code",
		StartedAt: time.Now(), FinishedAt: time.Now(),
	}
	_, plain, _ := Compose("de", aborted)
	if !strings.Contains(plain, "something specific went wrong") {
		t.Errorf("an untranslatable error lost its message:\n%s", plain)
	}
}

// Umlauts in the German labels must not throw the aligned columns off, which
// byte-based padding would do.
func TestGermanPlainBodyColumnsStayAligned(t *testing.T) {
	_, plain, _ := Compose("de", successfulRun())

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

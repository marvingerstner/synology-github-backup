// Package report turns a finished backup run into the notification e-mail.
package report

import (
	"fmt"
	"html"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
	"github.com/marvingerstner/synology-github-backup/internal/mailer"
)

// Sender delivers a composed message. Swapped out in tests.
type Sender func(cfg config.SMTP, subject, plain, html string) error

// Notifier implements backup.Notifier by mailing a report.
type Notifier struct {
	send Sender
	log  *logging.Logger
}

// NewNotifier returns a notifier that sends through SMTP.
func NewNotifier(log *logging.Logger) *Notifier {
	return &Notifier{send: mailer.Send, log: log}
}

// Notify sends the report if the configured mail mode calls for it.
func (n *Notifier) Notify(cfg config.Config, r backup.Result) {
	if !shouldSend(cfg.SMTP.Mode, r.OK()) {
		return
	}
	if cfg.SMTP.Host == "" {
		n.log.Warnf("a report was due but no mail server is configured")
		return
	}

	subject, plain, htmlBody := Compose(cfg.Language, r)
	if err := n.send(cfg.SMTP, subject, plain, htmlBody); err != nil {
		n.log.Errorf("could not send the report: %v", err)
		return
	}
	n.log.Infof("report sent to %s", cfg.SMTP.To)
}

func shouldSend(mode config.MailMode, ok bool) bool {
	switch mode {
	case config.MailAlways:
		return true
	case config.MailOnError:
		return !ok
	default:
		return false
	}
}

// texts holds the language-dependent strings of the report.
type texts struct {
	subjectOK      string // one %d: repository count
	subjectPartial string // two %d: failed, total
	subjectAborted string
	heading        string
	started        string
	duration       string
	trigger        string
	triggerAuto    string
	triggerManual  string
	succeeded      string
	failed         string
	size           string
	removed        string
	abortedIntro   string
	tableRepo      string
	tableStatus    string
	tableSize      string
	tableRefs      string
	tableTime      string
	statusOK       string
	statusFail     string
	detailsHeading string
	footer         string
	branches       string
	tags           string
	timeFormat     string
}

// catalogue maps the language code to its report strings.
var catalogue = map[string]texts{
	"de": {
		subjectOK:      "GitHub Backup: %d Repositorys gesichert",
		subjectPartial: "GitHub Backup: %d von %d Repositorys fehlgeschlagen",
		subjectAborted: "GitHub Backup: Lauf abgebrochen",
		heading:        "GitHub Backup",
		started:        "Gestartet",
		duration:       "Dauer",
		trigger:        "Ausgelöst durch",
		triggerAuto:    "Zeitplan",
		triggerManual:  "manuell",
		succeeded:      "Erfolgreich",
		failed:         "Fehlgeschlagen",
		size:           "Geschriebene Datenmenge",
		removed:        "Alte Archive gelöscht",
		abortedIntro:   "Der Lauf wurde abgebrochen, bevor ein Repository gesichert werden konnte:",
		tableRepo:      "Repository",
		tableStatus:    "Status",
		tableSize:      "Größe",
		tableRefs:      "Refs",
		tableTime:      "Dauer",
		statusOK:       "OK",
		statusFail:     "Fehler",
		detailsHeading: "Einzelergebnisse",
		footer:         "Gesendet von GitHub Backup auf deiner Synology.",
		branches:       "Branches",
		tags:           "Tags",
		timeFormat:     "02.01.2006 15:04:05 MST",
	},
	"en": {
		subjectOK:      "GitHub Backup: %d repositories backed up",
		subjectPartial: "GitHub Backup: %d of %d repositories failed",
		subjectAborted: "GitHub Backup: run aborted",
		heading:        "GitHub Backup",
		started:        "Started",
		duration:       "Duration",
		trigger:        "Triggered by",
		triggerAuto:    "schedule",
		triggerManual:  "manual",
		succeeded:      "Succeeded",
		failed:         "Failed",
		size:           "Data written",
		removed:        "Old archives removed",
		abortedIntro:   "The run was aborted before any repository could be backed up:",
		tableRepo:      "Repository",
		tableStatus:    "Status",
		tableSize:      "Size",
		tableRefs:      "Refs",
		tableTime:      "Duration",
		statusOK:       "OK",
		statusFail:     "Failed",
		detailsHeading: "Per-repository results",
		footer:         "Sent by GitHub Backup on your Synology.",
		branches:       "branches",
		tags:           "tags",
		timeFormat:     "2006-01-02 15:04:05",
	},
}

// errorCatalogue translates the backup package's error codes. It mirrors the
// interface's translations so a report reads the same as the screen.
var errorCatalogue = map[string]map[string]string{
	"de": {
		backup.CodeNoToken:           "Es ist kein GitHub-Token hinterlegt.",
		backup.CodeNoDirectory:       "Es ist kein Zielordner festgelegt.",
		backup.CodeNoSelection:       "Es ist kein Repository ausgewählt.",
		backup.CodeDirNotWritable:    "In den Zielordner kann nicht geschrieben werden.",
		backup.CodeGitHubAuth:        "GitHub hat den Token abgelehnt. Er ist ungültig oder wurde zurückgezogen.",
		backup.CodeGitHubForbidden:   "GitHub hat die Anfrage abgewiesen. Dem Token fehlt eine Berechtigung, oder das Anfragelimit ist erreicht.",
		backup.CodeGitHubNotFound:    "GitHub kennt diese Ressource nicht, oder der Token darf sie nicht sehen.",
		backup.CodeGitHubUnreachable: "GitHub ist nicht erreichbar.",
		backup.CodeRepoNotVisible:    "Dieses Repository ist für den Token nicht mehr sichtbar.",
		backup.CodeCloneFailed:       "Das Repository konnte nicht geklont werden.",
		backup.CodeArchiveFailed:     "Das ZIP-Archiv konnte nicht geschrieben werden.",
		backup.CodeCancelled:         "Der Lauf wurde abgebrochen.",
	},
	"en": {
		backup.CodeNoToken:           "No GitHub token is configured.",
		backup.CodeNoDirectory:       "No destination folder is configured.",
		backup.CodeNoSelection:       "No repository is selected.",
		backup.CodeDirNotWritable:    "The destination folder cannot be written to.",
		backup.CodeGitHubAuth:        "GitHub rejected the token. It is invalid or has been revoked.",
		backup.CodeGitHubForbidden:   "GitHub denied the request. The token is missing a permission, or the rate limit is exhausted.",
		backup.CodeGitHubNotFound:    "GitHub does not know this resource, or the token cannot see it.",
		backup.CodeGitHubUnreachable: "GitHub cannot be reached.",
		backup.CodeRepoNotVisible:    "This repository is no longer visible to the token.",
		backup.CodeCloneFailed:       "The repository could not be cloned.",
		backup.CodeArchiveFailed:     "The ZIP archive could not be written.",
		backup.CodeCancelled:         "The run was cancelled.",
	},
}

// describeError prefers the translated sentence and keeps the English detail
// after it, since that detail is often what makes a failure diagnosable.
func describeError(language, code, detail string) string {
	table, ok := errorCatalogue[language]
	if !ok {
		table = errorCatalogue["en"]
	}
	sentence, ok := table[code]
	if !ok {
		return detail
	}
	if detail == "" || detail == sentence {
		return sentence
	}
	return sentence + " (" + detail + ")"
}

// Compose builds the subject and both body variants for a run.
func Compose(language string, r backup.Result) (subject, plain, htmlBody string) {
	t, ok := catalogue[language]
	if !ok {
		t = catalogue["en"]
	}

	switch {
	case r.Error != "":
		subject = t.subjectAborted
	case r.Failed > 0:
		subject = fmt.Sprintf(t.subjectPartial, r.Failed, len(r.Repos))
	default:
		subject = fmt.Sprintf(t.subjectOK, r.Succeeded)
	}
	return subject, composePlain(t, language, r), composeHTML(t, language, r)
}

func triggerLabel(t texts, trigger string) string {
	if trigger == backup.TriggerManual {
		return t.triggerManual
	}
	return t.triggerAuto
}

func composePlain(t texts, language string, r backup.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n%s\n\n", t.heading, strings.Repeat("=", len(t.heading)))

	if r.Error != "" {
		fmt.Fprintf(&b, "%s\n\n  %s\n\n", t.abortedIntro, describeError(language, r.ErrorCode, r.Error))
	}

	line := func(label, value string) {
		fmt.Fprintf(&b, "%s %s\n", pad(label+":", 24), value)
	}
	line(t.started, r.StartedAt.Format(t.timeFormat))
	line(t.duration, r.Duration().Round(time.Second).String())
	line(t.trigger, triggerLabel(t, r.Trigger))
	line(t.succeeded, fmt.Sprint(r.Succeeded))
	line(t.failed, fmt.Sprint(r.Failed))
	line(t.size, backup.HumanBytes(r.TotalBytes))
	line(t.removed, fmt.Sprintf("%d (%s)", r.Removed, backup.HumanBytes(r.FreedBytes)))

	if len(r.Repos) > 0 {
		fmt.Fprintf(&b, "\n%s\n%s\n\n", t.detailsHeading, strings.Repeat("-", len(t.detailsHeading)))
		for _, rr := range r.Repos {
			if rr.OK {
				fmt.Fprintf(&b, "  [%s] %s - %s, %d %s, %d %s, %s\n",
					t.statusOK, rr.FullName, backup.HumanBytes(rr.Bytes),
					rr.Branches, t.branches, rr.Tags, t.tags,
					time.Duration(rr.Seconds)*time.Second)
			} else {
				fmt.Fprintf(&b, "  [%s] %s\n        %s\n", t.statusFail, rr.FullName,
					describeError(language, rr.ErrorCode, rr.Error))
			}
		}
	}

	fmt.Fprintf(&b, "\n%s\n", t.footer)
	return b.String()
}

// pad right-aligns to a column width counted in characters, not bytes, so
// labels containing umlauts line up like the rest.
func pad(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}

func composeHTML(t texts, language string, r backup.Result) string {
	accent := "#1f883d"
	if !r.OK() {
		accent = "#cf222e"
	}

	var b strings.Builder
	b.WriteString(`<!doctype html><html><body style="margin:0;padding:24px;background:#f6f8fa;` +
		`font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;color:#1f2328">`)
	b.WriteString(`<div style="max-width:680px;margin:0 auto;background:#fff;border:1px solid #d0d7de;border-radius:8px;overflow:hidden">`)
	fmt.Fprintf(&b, `<div style="background:%s;color:#fff;padding:16px 20px;font-size:18px;font-weight:600">%s</div>`,
		accent, html.EscapeString(t.heading))
	b.WriteString(`<div style="padding:20px">`)

	if r.Error != "" {
		fmt.Fprintf(&b, `<p style="margin:0 0 16px">%s</p>`+
			`<pre style="margin:0 0 20px;padding:12px;background:#fff1f0;border:1px solid #ffcecb;`+
			`border-radius:6px;white-space:pre-wrap;font-size:13px">%s</pre>`,
			html.EscapeString(t.abortedIntro),
			html.EscapeString(describeError(language, r.ErrorCode, r.Error)))
	}

	b.WriteString(`<table style="width:100%;border-collapse:collapse;font-size:14px">`)
	row := func(label, value string) {
		fmt.Fprintf(&b, `<tr><td style="padding:4px 0;color:#59636e">%s</td>`+
			`<td style="padding:4px 0;text-align:right;font-weight:600">%s</td></tr>`,
			html.EscapeString(label), html.EscapeString(value))
	}
	row(t.started, r.StartedAt.Format(t.timeFormat))
	row(t.duration, r.Duration().Round(time.Second).String())
	row(t.trigger, triggerLabel(t, r.Trigger))
	row(t.succeeded, fmt.Sprint(r.Succeeded))
	row(t.failed, fmt.Sprint(r.Failed))
	row(t.size, backup.HumanBytes(r.TotalBytes))
	row(t.removed, fmt.Sprintf("%d (%s)", r.Removed, backup.HumanBytes(r.FreedBytes)))
	b.WriteString(`</table>`)

	if len(r.Repos) > 0 {
		fmt.Fprintf(&b, `<h3 style="margin:24px 0 8px;font-size:15px">%s</h3>`, html.EscapeString(t.detailsHeading))
		b.WriteString(`<table style="width:100%;border-collapse:collapse;font-size:13px">`)
		fmt.Fprintf(&b, `<tr style="text-align:left;color:#59636e;border-bottom:1px solid #d0d7de">`+
			`<th style="padding:6px 4px;font-weight:600">%s</th>`+
			`<th style="padding:6px 4px;font-weight:600">%s</th>`+
			`<th style="padding:6px 4px;font-weight:600;text-align:right">%s</th>`+
			`<th style="padding:6px 4px;font-weight:600;text-align:right">%s</th></tr>`,
			html.EscapeString(t.tableRepo), html.EscapeString(t.tableStatus),
			html.EscapeString(t.tableSize), html.EscapeString(t.tableRefs))

		for _, rr := range r.Repos {
			status, colour := t.statusOK, "#1f883d"
			if !rr.OK {
				status, colour = t.statusFail, "#cf222e"
			}
			size, refs := "-", "-"
			if rr.OK {
				size = backup.HumanBytes(rr.Bytes)
				refs = fmt.Sprintf("%d / %d", rr.Branches, rr.Tags)
			}
			fmt.Fprintf(&b, `<tr style="border-bottom:1px solid #eaeef2">`+
				`<td style="padding:6px 4px">%s</td>`+
				`<td style="padding:6px 4px;color:%s;font-weight:600">%s</td>`+
				`<td style="padding:6px 4px;text-align:right">%s</td>`+
				`<td style="padding:6px 4px;text-align:right">%s</td></tr>`,
				html.EscapeString(rr.FullName), colour, html.EscapeString(status),
				html.EscapeString(size), html.EscapeString(refs))
			if !rr.OK && rr.Error != "" {
				fmt.Fprintf(&b, `<tr><td colspan="4" style="padding:0 4px 8px;color:#cf222e;font-size:12px">%s</td></tr>`,
					html.EscapeString(describeError(language, rr.ErrorCode, rr.Error)))
			}
		}
		b.WriteString(`</table>`)
	}

	fmt.Fprintf(&b, `<p style="margin:24px 0 0;color:#59636e;font-size:12px">%s</p>`, html.EscapeString(t.footer))
	b.WriteString(`</div></div></body></html>`)
	return b.String()
}

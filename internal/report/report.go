// Package report turns a finished backup run into the notification e-mail.
package report

import (
	"fmt"
	"html"
	"net/url"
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

	subject, plain, htmlBody := Compose(cfg.MailLanguage(), r, cfg.WebURL)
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
	subjectOK       string // one %d: repository count
	subjectPartial  string // two %d: failed, total
	subjectAborted  string
	subjectVanished string
	heading         string
	started         string
	duration        string
	trigger         string
	triggerAuto     string
	triggerManual   string
	succeeded       string
	failed          string
	size            string
	removed         string
	abortedIntro    string
	autoAdded       string
	openLink        string
	badgeAborted    string
	badgeNotice     string
	vanishedHeading string
	vanishedIntro   string
	tableRepo       string
	tableStatus     string
	tableSize       string
	tableRefs       string
	tableTime       string
	statusOK        string
	statusFail      string
	statusEmpty     string
	emptyLabel      string
	emptyNote       string
	detailsHeading  string
	footer          string
	branches        string
	tags            string
	timeFormat      string
}

// catalogue maps the language code to its report strings.
var catalogue = map[string]texts{
	"de": {
		subjectOK:       "GitHub Backup: %d Repositorys gesichert",
		subjectPartial:  "GitHub Backup: %d von %d Repositorys fehlgeschlagen",
		subjectAborted:  "GitHub Backup: Lauf abgebrochen",
		subjectVanished: "GitHub Backup: %d Repositorys gesichert, %d nicht mehr vorhanden",
		heading:         "GitHub Backup",
		started:         "Gestartet",
		duration:        "Dauer",
		trigger:         "Ausgelöst durch",
		triggerAuto:     "Zeitplan",
		triggerManual:   "manuell",
		succeeded:       "Erfolgreich",
		failed:          "Fehlgeschlagen",
		size:            "Geschriebene Datenmenge",
		removed:         "Alte Archive gelöscht",
		abortedIntro:    "Der Lauf wurde abgebrochen, bevor ein Repository gesichert werden konnte:",
		autoAdded:       "Neu aufgenommen",
		openLink:        "GitHub Backup auf der Synology öffnen",
		badgeAborted:    "Abgebrochen",
		badgeNotice:     "Hinweis",
		vanishedHeading: "Nicht mehr vorhanden",
		vanishedIntro:   "Diese Repositorys gibt es in deinem GitHub-Konto nicht mehr. Sie wurden aus der Auswahl entfernt und ab dem nächsten Lauf nicht mehr gesichert. Die bereits gespeicherten Archive bleiben unangetastet.",
		tableRepo:       "Repository",
		tableStatus:     "Status",
		tableSize:       "Größe",
		tableRefs:       "Refs",
		tableTime:       "Dauer",
		statusOK:        "OK",
		statusFail:      "Fehler",
		statusEmpty:     "Leer",
		emptyLabel:      "Leere Repositorys",
		emptyNote:       "Diese Repositorys enthalten noch keinen Commit. Sie wurden als leeres Archiv gesichert - das ist kein Fehler.",
		detailsHeading:  "Einzelergebnisse",
		footer:          "Gesendet von GitHub Backup auf deiner Synology.",
		branches:        "Branches",
		tags:            "Tags",
		timeFormat:      "02.01.2006 15:04:05 MST",
	},
	"en": {
		subjectOK:       "GitHub Backup: %d repositories backed up",
		subjectPartial:  "GitHub Backup: %d of %d repositories failed",
		subjectAborted:  "GitHub Backup: run aborted",
		subjectVanished: "GitHub Backup: %d repositories backed up, %d no longer there",
		heading:         "GitHub Backup",
		started:         "Started",
		duration:        "Duration",
		trigger:         "Triggered by",
		triggerAuto:     "schedule",
		triggerManual:   "manual",
		succeeded:       "Succeeded",
		failed:          "Failed",
		size:            "Data written",
		removed:         "Old archives removed",
		abortedIntro:    "The run was aborted before any repository could be backed up:",
		autoAdded:       "Newly included",
		openLink:        "Open GitHub Backup on your Synology",
		badgeAborted:    "Aborted",
		badgeNotice:     "Notice",
		vanishedHeading: "No longer there",
		vanishedIntro:   "These repositories are no longer in your GitHub account. They have been removed from the selection and will not be backed up from the next run on. The archives already stored are left untouched.",
		tableRepo:       "Repository",
		tableStatus:     "Status",
		tableSize:       "Size",
		tableRefs:       "Refs",
		tableTime:       "Duration",
		statusOK:        "OK",
		statusFail:      "Failed",
		statusEmpty:     "Empty",
		emptyLabel:      "Empty repositories",
		emptyNote:       "These repositories hold no commit yet. They were backed up as an empty archive - this is not a failure.",
		detailsHeading:  "Per-repository results",
		footer:          "Sent by GitHub Backup on your Synology.",
		branches:        "branches",
		tags:            "tags",
		timeFormat:      "2006-01-02 15:04:05",
	},
	"fr": {
		subjectOK:       "GitHub Backup - dépôts sauvegardés\u00a0: %d",
		subjectPartial:  "GitHub Backup - dépôts en échec\u00a0: %d sur %d",
		subjectAborted:  "GitHub Backup - sauvegarde interrompue",
		subjectVanished: "GitHub Backup - dépôts sauvegardés\u00a0: %d, disparus\u00a0: %d",
		heading:         "GitHub Backup",
		started:         "Début",
		duration:        "Durée",
		trigger:         "Déclenchement",
		triggerAuto:     "planifié",
		triggerManual:   "manuel",
		succeeded:       "Réussites",
		failed:          "Échecs",
		size:            "Données écrites",
		removed:         "Archives supprimées",
		abortedIntro:    "La sauvegarde a été interrompue avant le traitement du moindre dépôt\u00a0:",
		autoAdded:       "Nouveaux dépôts",
		openLink:        "Ouvrir GitHub Backup sur votre Synology",
		badgeAborted:    "Interrompue",
		badgeNotice:     "Avis",
		vanishedHeading: "Dépôts disparus",
		vanishedIntro:   "Ces dépôts n’existent plus dans votre compte GitHub. Ils ont été retirés de la sélection et ne seront plus sauvegardés à partir de la prochaine exécution. Les archives déjà enregistrées restent intactes.",
		tableRepo:       "Dépôt",
		tableStatus:     "État",
		tableSize:       "Taille",
		tableRefs:       "Refs",
		tableTime:       "Durée",
		statusOK:        "OK",
		statusFail:      "Échec",
		statusEmpty:     "Vide",
		emptyLabel:      "Dépôts vides",
		emptyNote:       "Ces dépôts ne contiennent encore aucun commit. Ils ont été sauvegardés sous forme d’archive vide\u00a0: ce n’est pas une erreur.",
		detailsHeading:  "Résultats par dépôt",
		footer:          "Envoyé par GitHub Backup sur votre Synology.",
		branches:        "branches",
		tags:            "tags",
		timeFormat:      "02/01/2006 15:04:05 MST",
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
	"fr": {
		backup.CodeNoToken:           "Aucun jeton GitHub n’est configuré.",
		backup.CodeNoDirectory:       "Aucun dossier de destination n’est configuré.",
		backup.CodeNoSelection:       "Aucun dépôt n’est sélectionné.",
		backup.CodeDirNotWritable:    "Impossible d’écrire dans le dossier de destination.",
		backup.CodeGitHubAuth:        "GitHub a refusé le jeton. Il est invalide ou a été révoqué.",
		backup.CodeGitHubForbidden:   "GitHub a rejeté la requête. Il manque une autorisation au jeton, ou la limite de requêtes est atteinte.",
		backup.CodeGitHubNotFound:    "GitHub ne connaît pas cette ressource, ou le jeton ne permet pas de la voir.",
		backup.CodeGitHubUnreachable: "GitHub est injoignable.",
		backup.CodeRepoNotVisible:    "Ce dépôt n’est plus visible avec ce jeton.",
		backup.CodeCloneFailed:       "Le dépôt n’a pas pu être cloné.",
		backup.CodeArchiveFailed:     "L’archive ZIP n’a pas pu être écrite.",
		backup.CodeCancelled:         "La sauvegarde a été annulée.",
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

// Compose builds the subject and both body variants for a run. webURL is the
// address of the interface on the NAS; when it is empty the report carries no
// link, which is what a mail sent before the interface was ever opened in a
// browser gets.
func Compose(language string, r backup.Result, webURL string) (subject, plain, htmlBody string) {
	t, ok := catalogue[language]
	if !ok {
		t = catalogue["en"]
	}

	switch {
	case r.Error != "":
		subject = t.subjectAborted
	case r.Failed > 0:
		subject = fmt.Sprintf(t.subjectPartial, r.Failed, len(r.Repos))
	case len(r.Vanished) > 0:
		subject = fmt.Sprintf(t.subjectVanished, r.Succeeded, len(r.Vanished))
	default:
		subject = fmt.Sprintf(t.subjectOK, r.Succeeded)
	}
	link := safeLink(webURL)
	return subject, composePlain(t, language, r, link), composeHTML(t, language, r, link)
}

// safeLink keeps anything but an absolute http(s) address out of the mail. The
// value is validated when it is saved, so this only covers a hand-edited
// configuration file - but it is the difference between a dead link and a
// "javascript:" href in the recipient's mail client.
func safeLink(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return raw
}

// emptyNames lists the repositories of a run that hold no commit yet.
func emptyNames(r backup.Result) []string {
	var out []string
	for _, rr := range r.Repos {
		if rr.OK && rr.Empty {
			out = append(out, rr.FullName)
		}
	}
	return out
}

func triggerLabel(t texts, trigger string) string {
	if trigger == backup.TriggerManual {
		return t.triggerManual
	}
	return t.triggerAuto
}

func composePlain(t texts, language string, r backup.Result, link string) string {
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
	if len(r.AutoAdded) > 0 {
		line(t.autoAdded, strings.Join(r.AutoAdded, ", "))
	}

	if link != "" {
		fmt.Fprintf(&b, "\n%s:\n  %s\n", t.openLink, link)
	}

	if empty := emptyNames(r); len(empty) > 0 {
		fmt.Fprintf(&b, "\n%s\n%s\n\n%s\n\n", t.emptyLabel,
			strings.Repeat("-", utf8.RuneCountInString(t.emptyLabel)), t.emptyNote)
		for _, name := range empty {
			fmt.Fprintf(&b, "  %s\n", name)
		}
	}

	if len(r.Vanished) > 0 {
		fmt.Fprintf(&b, "\n%s\n%s\n\n%s\n\n", t.vanishedHeading,
			strings.Repeat("-", utf8.RuneCountInString(t.vanishedHeading)), t.vanishedIntro)
		for _, name := range r.Vanished {
			fmt.Fprintf(&b, "  %s\n", name)
		}
	}

	if len(r.Repos) > 0 {
		fmt.Fprintf(&b, "\n%s\n%s\n\n", t.detailsHeading, strings.Repeat("-", utf8.RuneCountInString(t.detailsHeading)))
		for _, rr := range r.Repos {
			if rr.OK {
				label := t.statusOK
				if rr.Empty {
					label = t.statusEmpty
				}
				fmt.Fprintf(&b, "  [%s] %s - %s, %d %s, %d %s, %s\n",
					label, rr.FullName, backup.HumanBytes(rr.Bytes),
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
// labels containing umlauts or accents line up like the rest.
func pad(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}

// Palette mirrors the interface's light theme, so a report looks like the page
// it links to. Mail clients get no stylesheet and no variables, so the values
// are repeated inline on every element that needs them.
const (
	colBG      = "#f2f4f7"
	colSurface = "#ffffff"
	colTile    = "#f6f8fa"
	colBorder  = "#d5dae1"
	colText    = "#1f2328"
	colMuted   = "#59636e"
	colOK      = "#1a7f37"
	colOKBG    = "#dafbe1"
	colError   = "#cf222e"
	colErrorBG = "#ffebe9"
	colWarn    = "#9a6700"
	colWarnBG  = "#fff8c5"
	colAccent  = "#1f6feb"

	fontStack = `-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif`
)

func composeHTML(t texts, language string, r backup.Result, link string) string {
	status, statusColour, statusBG := t.statusOK, colOK, colOKBG
	switch {
	case r.Error != "":
		status, statusColour, statusBG = t.badgeAborted, colError, colErrorBG
	case r.Failed > 0:
		status, statusColour, statusBG = t.statusFail, colError, colErrorBG
	case len(r.Vanished) > 0:
		status, statusColour, statusBG = t.badgeNotice, colWarn, colWarnBG
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html><html><head><meta charset="utf-8">`+
		`<meta name="viewport" content="width=device-width,initial-scale=1">`+
		`<title>%s</title></head>`+
		`<body style="margin:0;padding:24px 16px;background:%s;color:%s;font:14px/1.5 %s;`+
		`-webkit-font-smoothing:antialiased">`,
		html.EscapeString(t.heading), colBG, colText, fontStack)

	// A fixed-width table is what holds the layout together in the mail
	// clients that ignore max-width on a div.
	fmt.Fprintf(&b, `<table role="presentation" cellpadding="0" cellspacing="0" border="0" `+
		`style="width:100%%;background:%s"><tr><td align="center">`+
		`<table role="presentation" cellpadding="0" cellspacing="0" border="0" width="640" `+
		`style="width:640px;max-width:100%%;background:%s;border:1px solid %s;border-radius:10px;`+
		`overflow:hidden">`, colBG, colSurface, colBorder)

	// Header: the interface's top bar, mark and all.
	fmt.Fprintf(&b, `<tr><td style="padding:16px 20px;border-bottom:1px solid %s;background:%s">`+
		`<table role="presentation" cellpadding="0" cellspacing="0" border="0" style="width:100%%">`+
		`<tr>`+
		`<td width="28" style="width:28px;padding-right:12px;vertical-align:middle">`+
		`<img src="cid:%s" width="28" height="28" alt="" style="display:block;border:0;width:28px;height:28px"></td>`+
		`<td style="vertical-align:middle">`+
		`<div style="font-size:16px;font-weight:600;color:%s">%s</div>`+
		`<div style="font-size:12px;color:%s">%s</div></td>`+
		`<td align="right" style="vertical-align:middle;padding-left:12px">`+
		`<span style="display:inline-block;padding:3px 12px;border-radius:999px;background:%s;`+
		`border:1px solid %s;color:%s;font-size:12px;font-weight:600;white-space:nowrap">%s</span></td>`+
		`</tr></table></td></tr>`,
		colBorder, colSurface, mailer.LogoCID, colText, html.EscapeString(t.heading),
		colMuted, html.EscapeString(r.StartedAt.Format(t.timeFormat)),
		statusBG, statusColour, statusColour, html.EscapeString(status))

	b.WriteString(`<tr><td style="padding:20px">`)

	if r.Error != "" {
		fmt.Fprintf(&b, `<div style="margin:0 0 16px;padding:12px 14px;background:%s;`+
			`border:1px solid %s;border-radius:6px;color:%s;font-size:13px">`+
			`<div style="font-weight:600;margin-bottom:4px">%s</div>%s</div>`,
			colErrorBG, colError, colError,
			html.EscapeString(t.abortedIntro),
			html.EscapeString(describeError(language, r.ErrorCode, r.Error)))
	}

	if len(r.Vanished) > 0 {
		fmt.Fprintf(&b, `<div style="margin:0 0 16px;padding:12px 14px;background:%s;`+
			`border:1px solid %s;border-radius:6px;color:%s;font-size:13px">`+
			`<div style="font-weight:600;margin-bottom:4px">%s</div>%s`+
			`<div style="margin-top:8px;font-weight:600">%s</div></div>`,
			colWarnBG, colWarn, colWarn,
			html.EscapeString(t.vanishedHeading), html.EscapeString(t.vanishedIntro),
			html.EscapeString(strings.Join(r.Vanished, ", ")))
	}

	// The figures, as the tiles the overview screen shows them in.
	stats := [][2]string{
		{t.started, r.StartedAt.Format(t.timeFormat)},
		{t.duration, r.Duration().Round(time.Second).String()},
		{t.trigger, triggerLabel(t, r.Trigger)},
		{t.succeeded, fmt.Sprint(r.Succeeded)},
		{t.failed, fmt.Sprint(r.Failed)},
		{t.size, backup.HumanBytes(r.TotalBytes)},
		{t.removed, fmt.Sprintf("%d (%s)", r.Removed, backup.HumanBytes(r.FreedBytes))},
	}
	if len(r.AutoAdded) > 0 {
		stats = append(stats, [2]string{t.autoAdded, strings.Join(r.AutoAdded, ", ")})
	}
	if empty := emptyNames(r); len(empty) > 0 {
		stats = append(stats, [2]string{t.emptyLabel, strings.Join(empty, ", ")})
	}
	writeTiles(&b, stats)

	if link != "" {
		// The link is the point of the mail when something failed: it is what
		// gets the reader from the notification to the log without having to
		// remember the address of the NAS.
		fmt.Fprintf(&b, `<table role="presentation" cellpadding="0" cellspacing="0" border="0" `+
			`style="margin:18px 0 0"><tr><td style="background:%s;border-radius:6px">`+
			`<a href="%s" style="display:inline-block;padding:10px 18px;color:#ffffff;`+
			`text-decoration:none;font-size:14px;font-weight:600">%s</a></td></tr></table>`+
			`<div style="margin:8px 0 0;font-size:12px;color:%s">%s</div>`,
			colAccent, html.EscapeString(link), html.EscapeString(t.openLink),
			colMuted, html.EscapeString(link))
	}

	if len(r.Repos) > 0 {
		writeDetails(&b, t, language, r)
	}

	fmt.Fprintf(&b, `<div style="margin:24px 0 0;padding-top:14px;border-top:1px solid %s;`+
		`color:%s;font-size:12px">%s</div>`, colBorder, colMuted, html.EscapeString(t.footer))

	b.WriteString(`</td></tr></table></td></tr></table></body></html>`)
	return b.String()
}

// writeTiles lays the figures out two to a row, the way the overview screen
// does. A table is used rather than a grid because no mail client has one.
func writeTiles(b *strings.Builder, stats [][2]string) {
	fmt.Fprintf(b, `<table role="presentation" cellpadding="0" cellspacing="0" border="0" style="width:100%%">`)
	for i := 0; i < len(stats); i += 2 {
		b.WriteString(`<tr>`)
		for j := i; j < i+2; j++ {
			pad := "padding:0 5px 10px 0"
			if j > i {
				pad = "padding:0 0 10px 5px"
			}
			if j >= len(stats) {
				fmt.Fprintf(b, `<td width="50%%" style="width:50%%;%s"></td>`, pad)
				continue
			}
			fmt.Fprintf(b, `<td width="50%%" style="width:50%%;%s;vertical-align:top">`+
				`<div style="background:%s;border:1px solid %s;border-radius:6px;padding:10px 12px">`+
				`<div style="font-size:11px;letter-spacing:.04em;text-transform:uppercase;color:%s">%s</div>`+
				`<div style="font-size:15px;font-weight:600;color:%s;word-break:break-word">%s</div>`+
				`</div></td>`,
				pad, colTile, colBorder, colMuted, html.EscapeString(stats[j][0]),
				colText, html.EscapeString(stats[j][1]))
		}
		b.WriteString(`</tr>`)
	}
	b.WriteString(`</table>`)
}

// writeDetails renders the per-repository table in the shape the interface
// uses: muted uppercase headings, one hairline per row, failures spelled out
// underneath the row they belong to.
func writeDetails(b *strings.Builder, t texts, language string, r backup.Result) {
	fmt.Fprintf(b, `<div style="margin:24px 0 8px;font-size:15px;font-weight:600;color:%s">%s</div>`,
		colText, html.EscapeString(t.detailsHeading))
	fmt.Fprintf(b, `<table role="presentation" cellpadding="0" cellspacing="0" border="0" `+
		`style="width:100%%;border-collapse:collapse;font-size:13px">`)

	headCell := `<th style="padding:6px 8px;border-bottom:1px solid %s;color:%s;font-size:11px;` +
		`font-weight:600;letter-spacing:.03em;text-transform:uppercase;text-align:%s">%s</th>`
	b.WriteString(`<tr>`)
	for _, col := range [][2]string{
		{t.tableRepo, "left"}, {t.tableStatus, "left"},
		{t.tableSize, "right"}, {t.tableRefs, "right"}, {t.tableTime, "right"},
	} {
		fmt.Fprintf(b, headCell, colBorder, colMuted, col[1], html.EscapeString(col[0]))
	}
	b.WriteString(`</tr>`)

	for _, rr := range r.Repos {
		status, colour := t.statusOK, colOK
		size, refs := "-", "-"
		switch {
		case !rr.OK:
			status, colour = t.statusFail, colError
		case rr.Empty:
			// Backed up, but there was nothing in it. Saying "OK" next to a
			// zero would read like a backup that quietly lost something.
			status, colour = t.statusEmpty, colWarn
			fallthrough
		default:
			size = backup.HumanBytes(rr.Bytes)
			refs = fmt.Sprintf("%d / %d", rr.Branches, rr.Tags)
		}

		// A failure carries its reason on a second row, so the hairline that
		// separates the repositories moves down to below that reason - the
		// explanation belongs to the row above it, not to the next one.
		reason := ""
		if !rr.OK {
			reason = describeError(language, rr.ErrorCode, rr.Error)
		}
		rule := fmt.Sprintf("border-bottom:1px solid %s;", colBorder)
		if reason != "" {
			rule = ""
		}

		cell := `<td style="padding:7px 8px;%stext-align:%s;color:%s">%s</td>`
		b.WriteString(`<tr>`)
		fmt.Fprintf(b, cell, rule, "left", colText, html.EscapeString(rr.FullName))
		fmt.Fprintf(b, `<td style="padding:7px 8px;%scolor:%s;font-weight:600">%s</td>`,
			rule, colour, html.EscapeString(status))
		fmt.Fprintf(b, cell, rule, "right", colText, html.EscapeString(size))
		fmt.Fprintf(b, cell, rule, "right", colText, html.EscapeString(refs))
		fmt.Fprintf(b, cell, rule, "right", colText,
			html.EscapeString((time.Duration(rr.Seconds) * time.Second).String()))
		b.WriteString(`</tr>`)

		if reason != "" {
			fmt.Fprintf(b, `<tr><td colspan="5" style="padding:0 8px 8px;border-bottom:1px solid %s;`+
				`color:%s;font-size:12px">%s</td></tr>`,
				colBorder, colError, html.EscapeString(reason))
		}
	}
	b.WriteString(`</table>`)
}

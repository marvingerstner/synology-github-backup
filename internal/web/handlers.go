package web

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/github"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
	"github.com/marvingerstner/synology-github-backup/internal/mailer"
	"github.com/marvingerstner/synology-github-backup/internal/report"
)

// minPasswordLength is enforced on the first-run setup and on changes.
const minPasswordLength = 8

// --- session -----------------------------------------------------------

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Get()
	resp := map[string]any{
		"setup_required": !cfg.IsSetUp(),
		"authenticated":  false,
		"language":       cfg.Language,
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if sess, ok := s.sessions.lookup(cookie.Value); ok {
			resp["authenticated"] = true
			resp["csrf"] = sess.csrf
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Get()
	if cfg.IsSetUp() {
		writeError(w, http.StatusConflict, "a password has already been set")
		return
	}

	var body struct {
		Password string `json:"password"`
		Language string `json:"language"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request: "+err.Error())
		return
	}
	if len(body.Password) < minPasswordLength {
		writeError(w, http.StatusBadRequest,
			fmt.Sprintf("the password must be at least %d characters long", minPasswordLength))
		return
	}

	hash, salt, err := config.HashPassword(body.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := s.cfg.Update(func(c *config.Config) {
		c.PasswordHash, c.PasswordSalt = hash, salt
		if body.Language == "de" || body.Language == "en" {
			c.Language = body.Language
		}
	}); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.log.Infof("initial password set")
	s.issueSession(w)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if ok, wait := s.limiter.allow(time.Now()); !ok {
		writeError(w, http.StatusTooManyRequests,
			fmt.Sprintf("too many failed attempts, try again in %s", wait))
		return
	}

	var body struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request: "+err.Error())
		return
	}

	cfg := s.cfg.Get()
	if !cfg.IsSetUp() {
		writeError(w, http.StatusConflict, "no password has been set yet")
		return
	}
	if !config.VerifyPassword(body.Password, cfg.PasswordHash, cfg.PasswordSalt) {
		s.limiter.fail(time.Now())
		s.log.Warnf("failed login attempt from %s", clientIP(r))
		writeError(w, http.StatusUnauthorized, "wrong password")
		return
	}

	s.limiter.succeed()
	s.issueSession(w)
}

func (s *Server) issueSession(w http.ResponseWriter) {
	id, csrf, err := s.sessions.create()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create a session: "+err.Error())
		return
	}
	setSessionCookie(w, id)
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "csrf": csrf})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.destroy(cookie.Value)
	}
	clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request: "+err.Error())
		return
	}

	cfg := s.cfg.Get()
	if !config.VerifyPassword(body.Current, cfg.PasswordHash, cfg.PasswordSalt) {
		writeError(w, http.StatusUnauthorized, "the current password is wrong")
		return
	}
	if len(body.New) < minPasswordLength {
		writeError(w, http.StatusBadRequest,
			fmt.Sprintf("the new password must be at least %d characters long", minPasswordLength))
		return
	}

	hash, salt, err := config.HashPassword(body.New)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := s.cfg.Update(func(c *config.Config) {
		c.PasswordHash, c.PasswordSalt = hash, salt
	}); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Every existing session was authenticated with the old password.
	s.sessions.destroyAll()
	clearSessionCookie(w)
	s.log.Infof("password changed, all sessions invalidated")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- configuration -----------------------------------------------------

// configView is the configuration as the browser sees it: secrets are replaced
// by a flag saying whether one is stored.
type configView struct {
	Language      string   `json:"language"`
	TokenSet      bool     `json:"token_set"`
	Selected      []string `json:"selected"`
	Directory     string   `json:"directory"`
	RetentionDays int      `json:"retention_days"`
	ScheduleOn    bool     `json:"schedule_enabled"`
	ScheduleTime  string   `json:"schedule_time"`
	Timezone      string   `json:"timezone"`

	SMTPHost        string `json:"smtp_host"`
	SMTPPort        int    `json:"smtp_port"`
	SMTPTLS         string `json:"smtp_tls"`
	SMTPUser        string `json:"smtp_username"`
	SMTPPasswordSet bool   `json:"smtp_password_set"`
	SMTPFrom        string `json:"smtp_from"`
	SMTPTo          string `json:"smtp_to"`
	MailMode        string `json:"mail_mode"`
}

func viewOf(cfg config.Config) configView {
	return configView{
		Language:        cfg.Language,
		TokenSet:        cfg.GitHub.Token != "",
		Selected:        cfg.GitHub.Selected,
		Directory:       cfg.Backup.Directory,
		RetentionDays:   cfg.Backup.RetentionDays,
		ScheduleOn:      cfg.Schedule.Enabled,
		ScheduleTime:    cfg.Schedule.Time,
		Timezone:        cfg.Schedule.Timezone,
		SMTPHost:        cfg.SMTP.Host,
		SMTPPort:        cfg.SMTP.Port,
		SMTPTLS:         string(cfg.SMTP.TLS),
		SMTPUser:        cfg.SMTP.Username,
		SMTPPasswordSet: cfg.SMTP.Password != "",
		SMTPFrom:        cfg.SMTP.From,
		SMTPTo:          cfg.SMTP.To,
		MailMode:        string(cfg.SMTP.Mode),
	}
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, viewOf(s.cfg.Get()))
}

// configUpdate uses pointers for the secret fields so the browser can leave
// them out to mean "keep what is stored", send a value to replace it, or send
// an empty string to clear it.
type configUpdate struct {
	Language      *string `json:"language"`
	Token         *string `json:"token"`
	Directory     *string `json:"directory"`
	RetentionDays *int    `json:"retention_days"`
	ScheduleOn    *bool   `json:"schedule_enabled"`
	ScheduleTime  *string `json:"schedule_time"`
	Timezone      *string `json:"timezone"`
	SMTPHost      *string `json:"smtp_host"`
	SMTPPort      *int    `json:"smtp_port"`
	SMTPTLS       *string `json:"smtp_tls"`
	SMTPUser      *string `json:"smtp_username"`
	SMTPPassword  *string `json:"smtp_password"`
	SMTPFrom      *string `json:"smtp_from"`
	SMTPTo        *string `json:"smtp_to"`
	MailMode      *string `json:"mail_mode"`
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	var body configUpdate
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request: "+err.Error())
		return
	}

	updated, err := s.cfg.Update(func(c *config.Config) { body.applyTo(c) })
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Keep the redaction list in step with the stored secrets so neither the
	// old nor the new token can leak into the log.
	logging.ClearSecrets()
	logging.RegisterSecret(updated.GitHub.Token)
	logging.RegisterSecret(updated.SMTP.Password)

	s.log.Infof("settings updated")
	writeJSON(w, http.StatusOK, viewOf(updated))
}

func (u configUpdate) applyTo(c *config.Config) {
	setString(&c.Language, u.Language)
	setString(&c.GitHub.Token, u.Token)
	setString(&c.Backup.Directory, u.Directory)
	if u.RetentionDays != nil {
		c.Backup.RetentionDays = *u.RetentionDays
	}
	if u.ScheduleOn != nil {
		c.Schedule.Enabled = *u.ScheduleOn
	}
	setString(&c.Schedule.Time, u.ScheduleTime)
	setString(&c.Schedule.Timezone, u.Timezone)
	setString(&c.SMTP.Host, u.SMTPHost)
	if u.SMTPPort != nil {
		c.SMTP.Port = *u.SMTPPort
	}
	if u.SMTPTLS != nil {
		c.SMTP.TLS = config.TLSMode(*u.SMTPTLS)
	}
	setString(&c.SMTP.Username, u.SMTPUser)
	setString(&c.SMTP.Password, u.SMTPPassword)
	setString(&c.SMTP.From, u.SMTPFrom)
	setString(&c.SMTP.To, u.SMTPTo)
	if u.MailMode != nil {
		c.SMTP.Mode = config.MailMode(*u.MailMode)
	}

	c.Backup.Directory = strings.TrimRight(strings.TrimSpace(c.Backup.Directory), "/")
	c.GitHub.Token = strings.TrimSpace(c.GitHub.Token)
}

func setString(dst *string, src *string) {
	if src != nil {
		*dst = *src
	}
}

func (s *Server) handleCheckDirectory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Directory string `json:"directory"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request: "+err.Error())
		return
	}

	dir := strings.TrimRight(strings.TrimSpace(body.Directory), "/")
	if err := backup.CheckDirectory(dir); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               false,
			"error":            err.Error(),
			"code":             backup.CodeDirNotWritable,
			"permission_issue": errors.Is(err, os.ErrPermission),
			"service_account":  serviceAccount(),
		})
		return
	}

	files, bytes, _ := backup.DirectorySize(dir)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"archives": files,
		"bytes":    bytes,
	})
}

func (s *Server) handleTestMail(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Get()
	if cfg.SMTP.Host == "" {
		writeError(w, http.StatusBadRequest, "save the mail server settings first")
		return
	}

	sample := backup.Result{
		Trigger:    backup.TriggerManual,
		StartedAt:  time.Now().Add(-90 * time.Second),
		FinishedAt: time.Now(),
		Succeeded:  1,
		TotalBytes: 4_718_592,
		Repos: []backup.RepoResult{{
			FullName: "octocat/hello-world", OK: true,
			Bytes: 4_718_592, Branches: 3, Tags: 2, Seconds: 89,
		}},
	}
	subject, plain, htmlBody := report.Compose(cfg.Language, sample)
	subject = "[Test] " + subject

	if err := mailer.Send(cfg.SMTP, subject, plain, htmlBody); err != nil {
		s.log.Warnf("test mail failed: %v", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": logging.Redact(err.Error())})
		return
	}
	s.log.Infof("test mail sent to %s", cfg.SMTP.To)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- repositories ------------------------------------------------------

func (s *Server) handleRepositories(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Get()
	if cfg.GitHub.Token == "" {
		writeCodedError(w, http.StatusBadRequest, backup.CodeNoToken, "no GitHub token configured")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	client := github.New(cfg.GitHub.Token)
	user, err := client.Whoami(ctx)
	if err != nil {
		writeCodedError(w, http.StatusBadGateway, githubCode(err), err.Error())
		return
	}
	repos, rate, err := client.ListRepositories(ctx)
	if err != nil {
		writeCodedError(w, http.StatusBadGateway, githubCode(err), err.Error())
		return
	}

	selected := make(map[string]bool, len(cfg.GitHub.Selected))
	for _, name := range cfg.GitHub.Selected {
		selected[name] = true
	}

	type item struct {
		FullName string    `json:"full_name"`
		Owner    string    `json:"owner"`
		Name     string    `json:"name"`
		Private  bool      `json:"private"`
		Fork     bool      `json:"fork"`
		Archived bool      `json:"archived"`
		Bytes    int64     `json:"bytes"`
		Branch   string    `json:"default_branch"`
		PushedAt time.Time `json:"pushed_at"`
		Selected bool      `json:"selected"`
	}
	out := make([]item, 0, len(repos))
	for _, repo := range repos {
		out = append(out, item{
			FullName: repo.FullName,
			Owner:    repo.Owner.Login,
			Name:     repo.Name,
			Private:  repo.Private,
			Fork:     repo.Fork,
			Archived: repo.Archived,
			Bytes:    repo.SizeKB * 1024,
			Branch:   repo.DefaultBranch,
			PushedAt: repo.PushedAt,
			Selected: selected[repo.FullName],
		})
		delete(selected, repo.FullName)
	}

	// Anything still in the map is selected but no longer visible; surface it
	// rather than dropping it silently.
	missing := make([]string, 0, len(selected))
	for name := range selected {
		missing = append(missing, name)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"account":        user.Login,
		"repositories":   out,
		"missing":        missing,
		"rate_remaining": rate.Remaining,
		"rate_limit":     rate.Limit,
	})
}

func (s *Server) handleSelectRepositories(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Selected []string `json:"selected"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request: "+err.Error())
		return
	}

	updated, err := s.cfg.Update(func(c *config.Config) { c.GitHub.Selected = body.Selected })
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Infof("%d repositories selected for backup", len(updated.GitHub.Selected))
	writeJSON(w, http.StatusOK, map[string]any{"selected": updated.GitHub.Selected})
}

// --- runs --------------------------------------------------------------

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Get()
	st := s.state.Get()

	var last *backup.Result
	if len(st.History) > 0 {
		last = &st.History[0]
	}

	var (
		archives int
		bytes    int64
	)
	if cfg.Backup.Directory != "" {
		archives, bytes, _ = backup.DirectorySize(cfg.Backup.Directory)
	}

	var next any
	if t := s.scheduler.Next(time.Now()); !t.IsZero() {
		next = t
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"progress":        s.runner.Progress(),
		"next_run":        next,
		"last_run":        last,
		"selected_count":  len(cfg.GitHub.Selected),
		"directory":       cfg.Backup.Directory,
		"archive_count":   archives,
		"archive_bytes":   bytes,
		"retention_days":  cfg.Backup.RetentionDays,
		"clone_strategy":  s.runner.Strategy(),
		"configured":      cfg.GitHub.Token != "" && cfg.Backup.Directory != "",
		"service_account": serviceAccount(),
	})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"history": s.state.Get().History})
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	if p := s.runner.Progress(); p.Running {
		writeError(w, http.StatusConflict, "a backup is already running")
		return
	}

	// Detach from the request: a run takes minutes to hours and must survive
	// the browser navigating away.
	go func() {
		if _, err := s.runner.Run(context.Background(), backup.TriggerManual); err != nil &&
			!errors.Is(err, backup.ErrAlreadyRunning) {
			s.log.Errorf("manual run failed: %v", err)
		}
	}()

	writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	s.runner.Cancel()
	s.log.Infof("cancellation requested")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- log ---------------------------------------------------------------

func (s *Server) handleLog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"lines": s.log.Lines()})
}

func (s *Server) handleLogDownload(w http.ResponseWriter, r *http.Request) {
	name := fmt.Sprintf("github-backup_%s.log", time.Now().Format("2006-01-02_1504"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)

	if s.logPath != "" {
		if f, err := os.Open(s.logPath); err == nil {
			defer f.Close()
			http.ServeContent(w, r, name, time.Now(), f)
			return
		}
	}
	// No file on disk (development mode): fall back to the in-memory buffer.
	for _, line := range s.log.Lines() {
		fmt.Fprintln(w, line)
	}
}

// githubCode maps a GitHub client failure onto a translatable code. An error
// with no recognisable status is reported as an unreachable API, which is what
// a DNS or connectivity failure amounts to from the user's point of view.
func githubCode(err error) string {
	if code := backup.CodeOf(err); code != "" {
		return code
	}
	return backup.CodeGitHubUnreachable
}

// serviceAccount reports the account the service actually runs as. The UI puts
// this name into the instructions for granting the shared folder permission, so
// it has to be the real name: DSM assigns it from the package name, and the
// environment the package framework starts us in carries no USER variable.
func serviceAccount() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return fmt.Sprintf("uid %d", os.Getuid())
}

func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

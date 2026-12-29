// Package config holds the on-disk settings of the application. Secrets are
// encrypted at rest; the in-memory Config always carries them in plaintext.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Languages lists the codes the interface and the report are available in.
var Languages = []string{"de", "en", "fr"}

// SupportedLanguage reports whether a translation exists for the code.
func SupportedLanguage(code string) bool { return slices.Contains(Languages, code) }

// MailMode decides when a report is sent.
type MailMode string

const (
	MailAlways  MailMode = "always"
	MailOnError MailMode = "on_error"
	MailNever   MailMode = "never"
)

// TLSMode selects how the SMTP connection is secured.
type TLSMode string

const (
	TLSStartTLS TLSMode = "starttls"
	TLSImplicit TLSMode = "tls"
	TLSNone     TLSMode = "none"
)

// Config is the complete application configuration.
type Config struct {
	Language string `json:"language"`

	// WebURL is the address this interface is reached at, used for the link in
	// report mails. It is detected from the browser on the first signed-in
	// request and can be corrected by hand, which is what a NAS reached
	// through a DDNS name or a reverse proxy needs.
	WebURL string `json:"web_url"`

	// PasswordHash is empty until the first-run setup completes.
	PasswordHash string `json:"password_hash"`
	PasswordSalt string `json:"password_salt"`

	GitHub   GitHub   `json:"github"`
	Backup   Backup   `json:"backup"`
	Schedule Schedule `json:"schedule"`
	SMTP     SMTP     `json:"smtp"`
}

// GitHub holds the API credentials and the repository selection.
type GitHub struct {
	Token string `json:"token"`
	// Selected holds "owner/name" identifiers of the repositories to back up.
	Selected []string `json:"selected"`
	// AutoInclude adds repositories that turn up in the account later on, so a
	// newly created repository is backed up without anyone having to remember
	// to tick it.
	AutoInclude bool `json:"auto_include"`
	// Known records every repository that has been seen at least once. It is
	// what tells a genuinely new repository apart from one the user
	// deliberately unticked. It is never pruned: a repository that drops out of
	// sight for a while - an organisation permission being changed, say - must
	// not come back as "new" and re-select itself.
	Known []string `json:"known"`
}

// Backup describes where archives go and how long they are kept.
type Backup struct {
	Directory     string `json:"directory"`
	RetentionDays int    `json:"retention_days"`
}

// Schedule controls the automatic run.
type Schedule struct {
	Enabled bool   `json:"enabled"`
	Time    string `json:"time"` // "HH:MM" in the zone named below
	// Timezone is an IANA name such as "Europe/Berlin". It is resolved against
	// the database embedded in the binary, so the schedule does not depend on
	// how the NAS itself is configured.
	Timezone string `json:"timezone"`
}

// DefaultTimezone is used when none is configured.
const DefaultTimezone = "Europe/Berlin"

// Location resolves the configured zone, falling back to the system zone if
// the name is unusable. Validate rejects bad names on the way in, so the
// fallback only covers a hand-edited config file.
func (s Schedule) Location() *time.Location {
	name := s.Timezone
	if name == "" {
		name = DefaultTimezone
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.Local
	}
	return loc
}

// SMTP holds the outgoing mail settings.
type SMTP struct {
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	TLS      TLSMode  `json:"tls"`
	Username string   `json:"username"`
	Password string   `json:"password"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Mode     MailMode `json:"mode"`
	// Language is the language of the report itself. It is separate from the
	// interface language because the person reading the alert is not always
	// the person who set the NAS up. Empty means "follow the interface".
	Language string `json:"language"`
}

// Default returns a configuration with sensible starting values.
func Default() Config {
	return Config{
		Language: "de",
		Backup:   Backup{RetentionDays: 30},
		Schedule: Schedule{Enabled: true, Time: "03:00", Timezone: DefaultTimezone},
		SMTP:     SMTP{Port: 587, TLS: TLSStartTLS, Mode: MailAlways},
	}
}

// MailLanguage is the language a report is written in: the one chosen for mail
// if there is one, otherwise the language of the interface.
func (c Config) MailLanguage() string {
	if c.SMTP.Language != "" {
		return c.SMTP.Language
	}
	return c.Language
}

// IsSetUp reports whether the first-run password has been chosen.
func (c Config) IsSetUp() bool { return c.PasswordHash != "" }

// Store loads and saves the configuration, handling encryption of secrets and
// serialising concurrent writes.
type Store struct {
	path string
	keys *Keyring

	// writeMu serialises whole read-modify-write cycles. Without it two
	// concurrent Update calls - a backup run discovering a new repository
	// while the browser saves the settings, say - would each start from the
	// same snapshot and the second would undo the first.
	writeMu sync.Mutex

	mu  sync.RWMutex
	cfg Config
}

// stored mirrors Config but is what actually lands in the file: the secret
// fields hold ciphertext.
type stored Config

// NewStore opens the configuration at path, creating defaults if it is absent.
func NewStore(path, keyPath string) (*Store, error) {
	keys, err := LoadKeyring(keyPath)
	if err != nil {
		return nil, err
	}
	s := &Store{path: path, keys: keys, cfg: Default()}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s.Save(Default())
	}
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}

	cfg := Default()
	if err := json.Unmarshal(data, (*stored)(&cfg)); err != nil {
		return fmt.Errorf("parse config %s: %w", s.path, err)
	}
	if cfg.GitHub.Token, err = s.keys.Decrypt(cfg.GitHub.Token); err != nil {
		return fmt.Errorf("github token: %w", err)
	}
	if cfg.SMTP.Password, err = s.keys.Decrypt(cfg.SMTP.Password); err != nil {
		return fmt.Errorf("smtp password: %w", err)
	}

	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	return nil
}

// Get returns a copy of the current configuration.
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return copyOf(s.cfg)
}

// copyOf detaches the slice-valued fields so a caller cannot reach back into
// the stored configuration through them.
func copyOf(cfg Config) Config {
	cfg.GitHub.Selected = append([]string(nil), cfg.GitHub.Selected...)
	cfg.GitHub.Known = append([]string(nil), cfg.GitHub.Known...)
	return cfg
}

// Save validates, encrypts and atomically writes cfg.
func (s *Store) Save(cfg Config) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.save(cfg)
}

// save is Save without the write lock, for callers that already hold it.
func (s *Store) save(cfg Config) error {
	if err := Validate(cfg); err != nil {
		return err
	}
	cfg.GitHub.Selected = normaliseSelection(cfg.GitHub.Selected)
	cfg.GitHub.Known = normaliseSelection(cfg.GitHub.Known)

	out := stored(cfg)
	var err error
	if out.GitHub.Token, err = s.keys.Encrypt(cfg.GitHub.Token); err != nil {
		return err
	}
	if out.SMTP.Password, err = s.keys.Encrypt(cfg.SMTP.Password); err != nil {
		return err
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	if err := writeFileAtomic(s.path, append(data, '\n'), 0o600); err != nil {
		return err
	}

	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	return nil
}

// Update applies fn to a copy of the configuration and saves the result.
func (s *Store) Update(fn func(*Config)) (Config, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.RLock()
	cfg := copyOf(s.cfg)
	s.mu.RUnlock()

	fn(&cfg)
	if err := s.save(cfg); err != nil {
		return Config{}, err
	}
	return s.Get(), nil
}

// Discover reconciles the configuration with the repositories the token can
// currently see. It returns the names it added to the selection, which is
// empty unless automatic inclusion is switched on.
//
// The very first listing only records what is there. Treating it as a set of
// new repositories would select the entire account at once - on a fresh
// installation, and on one upgrading from a version without this setting.
func (s *Store) Discover(visible []string) ([]string, error) {
	var added []string
	if _, err := s.Update(func(c *Config) { added = adopt(&c.GitHub, visible) }); err != nil {
		return nil, err
	}
	return added, nil
}

// Forget drops repositories from the selection and from the record of what has
// been seen. It is what happens to a repository that no longer exists on
// GitHub: the next run does not try to clone it again, and should it ever come
// back it counts as new and is adopted like any other new repository.
//
// The archives already written are not touched. Nothing here deletes a backup.
func (s *Store) Forget(names []string) error {
	if len(names) == 0 {
		return nil
	}
	drop := make(map[string]struct{}, len(names))
	for _, name := range names {
		drop[name] = struct{}{}
	}
	_, err := s.Update(func(c *Config) {
		c.GitHub.Selected = without(c.GitHub.Selected, drop)
		c.GitHub.Known = without(c.GitHub.Known, drop)
	})
	return err
}

func without(list []string, drop map[string]struct{}) []string {
	out := make([]string, 0, len(list))
	for _, name := range list {
		if _, gone := drop[name]; !gone {
			out = append(out, name)
		}
	}
	return out
}

func adopt(g *GitHub, visible []string) []string {
	known := make(map[string]struct{}, len(g.Known)+len(visible))
	for _, name := range g.Known {
		known[name] = struct{}{}
	}
	first := len(known) == 0

	note := func(name string) bool {
		if _, seen := known[name]; seen {
			return false
		}
		known[name] = struct{}{}
		g.Known = append(g.Known, name)
		return true
	}

	// Anything already chosen counts as known, whether or not the token can
	// still see it.
	for _, name := range g.Selected {
		note(name)
	}

	var added []string
	for _, name := range visible {
		name = strings.TrimSpace(name)
		if name == "" || !note(name) {
			continue
		}
		if first || !g.AutoInclude {
			continue
		}
		g.Selected = append(g.Selected, name)
		added = append(added, name)
	}
	return added
}

var timeOfDay = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Validate checks the fields that would otherwise fail much later, at backup
// time or when a mail is sent.
func Validate(cfg Config) error {
	if !SupportedLanguage(cfg.Language) {
		return fmt.Errorf("language must be one of %q, got %q", Languages, cfg.Language)
	}
	if err := validateWebURL(cfg.WebURL); err != nil {
		return err
	}
	if !timeOfDay.MatchString(cfg.Schedule.Time) {
		return fmt.Errorf("schedule time must be HH:MM, got %q", cfg.Schedule.Time)
	}
	if cfg.Schedule.Timezone != "" {
		if _, err := time.LoadLocation(cfg.Schedule.Timezone); err != nil {
			return fmt.Errorf("unknown time zone %q - use an IANA name such as \"Europe/Berlin\"", cfg.Schedule.Timezone)
		}
	}
	if cfg.Backup.RetentionDays < 1 {
		return fmt.Errorf("retention must be at least 1 day, got %d", cfg.Backup.RetentionDays)
	}
	if cfg.Backup.Directory != "" && !filepath.IsAbs(cfg.Backup.Directory) {
		return fmt.Errorf("backup directory must be an absolute path, got %q", cfg.Backup.Directory)
	}
	switch cfg.SMTP.Mode {
	case MailAlways, MailOnError, MailNever:
	default:
		return fmt.Errorf("unknown mail mode %q", cfg.SMTP.Mode)
	}
	if cfg.SMTP.Language != "" && !SupportedLanguage(cfg.SMTP.Language) {
		return fmt.Errorf("report language must be empty or one of %q, got %q", Languages, cfg.SMTP.Language)
	}
	if cfg.SMTP.Mode != MailNever && cfg.SMTP.Host != "" {
		switch cfg.SMTP.TLS {
		case TLSStartTLS, TLSImplicit, TLSNone:
		default:
			return fmt.Errorf("unknown TLS mode %q", cfg.SMTP.TLS)
		}
		if cfg.SMTP.Port < 1 || cfg.SMTP.Port > 65535 {
			return fmt.Errorf("SMTP port must be between 1 and 65535, got %d", cfg.SMTP.Port)
		}
		if cfg.SMTP.From == "" || cfg.SMTP.To == "" {
			return errors.New("sender and recipient address are required when a mail server is configured")
		}
	}
	return nil
}

// validateWebURL accepts an empty value - no link is then put into the report
// mails - or an absolute http(s) address with a host.
func validateWebURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("the interface address is not a valid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("the interface address must start with http:// or https://, got %q", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("the interface address is missing a host name, got %q", raw)
	}
	return nil
}

// NormaliseWebURL trims the value a form delivers into the form that is
// stored: no surrounding space and no trailing slash, so appending a fragment
// to it later cannot produce a double slash.
func NormaliseWebURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// ParsePort turns a port string into an int, for form handling.
func ParsePort(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("port %q is not a number", s)
	}
	return n, nil
}

// normaliseSelection deduplicates and sorts the repository list so config.json
// stays stable across saves and diffs are readable.
func normaliseSelection(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// writeFileAtomic writes via a temporary file in the same directory so a crash
// mid-write cannot leave a half-written config behind.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

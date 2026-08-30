// Package config holds the on-disk settings of the application. Secrets are
// encrypted at rest; the in-memory Config always carries them in plaintext.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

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
}

// Backup describes where archives go and how long they are kept.
type Backup struct {
	Directory     string `json:"directory"`
	RetentionDays int    `json:"retention_days"`
}

// Schedule controls the nightly run.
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

// IsSetUp reports whether the first-run password has been chosen.
func (c Config) IsSetUp() bool { return c.PasswordHash != "" }

// Store loads and saves the configuration, handling encryption of secrets and
// serialising concurrent writes.
type Store struct {
	path string
	keys *Keyring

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
	cfg := s.cfg
	cfg.GitHub.Selected = append([]string(nil), cfg.GitHub.Selected...)
	return cfg
}

// Save validates, encrypts and atomically writes cfg.
func (s *Store) Save(cfg Config) error {
	if err := Validate(cfg); err != nil {
		return err
	}
	cfg.GitHub.Selected = normaliseSelection(cfg.GitHub.Selected)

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
	s.mu.Lock()
	cfg := s.cfg
	cfg.GitHub.Selected = append([]string(nil), cfg.GitHub.Selected...)
	s.mu.Unlock()

	fn(&cfg)
	if err := s.Save(cfg); err != nil {
		return Config{}, err
	}
	return s.Get(), nil
}

var timeOfDay = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Validate checks the fields that would otherwise fail much later, at backup
// time or when a mail is sent.
func Validate(cfg Config) error {
	if cfg.Language != "de" && cfg.Language != "en" {
		return fmt.Errorf("language must be \"de\" or \"en\", got %q", cfg.Language)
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

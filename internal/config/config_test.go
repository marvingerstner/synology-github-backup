package config

import (
	"os"
	"path/filepath"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "config.json"), filepath.Join(dir, ".key"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return s
}

func TestSecretsAreEncryptedOnDiskAndReadBack(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	keyPath := filepath.Join(dir, ".key")

	store, err := NewStore(cfgPath, keyPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	const token = "ghp_thisIsAFakeTokenForTesting1234567890"
	cfg := store.Get()
	cfg.GitHub.Token = token
	cfg.SMTP.Password = "hunter2hunter2"
	cfg.SMTP.Host = "smtp.example.com"
	cfg.SMTP.From = "nas@example.com"
	cfg.SMTP.To = "me@example.com"
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(raw) == "" {
		t.Fatal("config file is empty")
	}
	for _, secret := range []string{token, "hunter2hunter2"} {
		if contains(string(raw), secret) {
			t.Errorf("secret %q was written to disk in plaintext", secret)
		}
	}

	reopened, err := NewStore(cfgPath, keyPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got := reopened.Get()
	if got.GitHub.Token != token {
		t.Errorf("token round-trip: got %q, want %q", got.GitHub.Token, token)
	}
	if got.SMTP.Password != "hunter2hunter2" {
		t.Errorf("smtp password round-trip: got %q", got.SMTP.Password)
	}
}

func TestKeyFileIsNotWorldReadable(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, ".key")
	if _, err := LoadKeyring(keyPath); err != nil {
		t.Fatalf("LoadKeyring: %v", err)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("key file mode is %o, want 600", perm)
	}
}

func TestPasswordHashing(t *testing.T) {
	hash, salt, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !VerifyPassword("correct horse battery staple", hash, salt) {
		t.Error("the correct password was rejected")
	}
	if VerifyPassword("wrong password", hash, salt) {
		t.Error("a wrong password was accepted")
	}

	other, otherSalt, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if hash == other || salt == otherSalt {
		t.Error("hashing the same password twice produced the same salt or hash")
	}
}

func TestValidateRejectsBadInput(t *testing.T) {
	cases := map[string]func(*Config){
		"unknown language":    func(c *Config) { c.Language = "fr" },
		"malformed time":      func(c *Config) { c.Schedule.Time = "25:00" },
		"time without colon":  func(c *Config) { c.Schedule.Time = "0300" },
		"zero retention":      func(c *Config) { c.Backup.RetentionDays = 0 },
		"relative directory":  func(c *Config) { c.Backup.Directory = "backups/github" },
		"unknown mail mode":   func(c *Config) { c.SMTP.Mode = "sometimes" },
		"mail without sender": func(c *Config) { c.SMTP.Host = "smtp.example.com"; c.SMTP.To = "a@b.c" },
		"port out of range": func(c *Config) {
			c.SMTP.Host = "smtp.example.com"
			c.SMTP.From = "a@b.c"
			c.SMTP.To = "d@e.f"
			c.SMTP.Port = 70000
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := Default()
			mutate(&cfg)
			if err := Validate(cfg); err == nil {
				t.Error("expected an error, got none")
			}
		})
	}

	if err := Validate(Default()); err != nil {
		t.Errorf("the default configuration must be valid, got: %v", err)
	}
}

func TestSelectionIsDeduplicatedAndSorted(t *testing.T) {
	store := newTestStore(t)
	cfg := store.Get()
	cfg.GitHub.Selected = []string{"b/two", "a/one", "b/two", "  ", "a/one"}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got := store.Get().GitHub.Selected
	want := []string{"a/one", "b/two"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestGetReturnsACopy(t *testing.T) {
	store := newTestStore(t)
	cfg := store.Get()
	cfg.GitHub.Selected = []string{"a/one"}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Mutating what Get handed back must not reach into the store.
	snapshot := store.Get()
	snapshot.GitHub.Selected[0] = "tampered/name"
	if store.Get().GitHub.Selected[0] != "a/one" {
		t.Error("Get returned a slice that aliases the stored configuration")
	}
}

func contains(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) &&
		func() bool {
			for i := 0; i+len(needle) <= len(haystack); i++ {
				if haystack[i:i+len(needle)] == needle {
					return true
				}
			}
			return false
		}()
}

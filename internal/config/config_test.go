package config

import (
	"encoding/json"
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

func TestDiscoverRecordsTheFirstListingWithoutSelectingIt(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.Update(func(c *Config) { c.GitHub.AutoInclude = true }); err != nil {
		t.Fatalf("enable automatic inclusion: %v", err)
	}

	// Treating the first listing as a set of new repositories would select the
	// whole account at once - on a fresh install, and on one upgrading from a
	// version without the setting.
	added, err := store.Discover([]string{"a/one", "b/two"})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(added) != 0 {
		t.Errorf("the first listing selected %v, want nothing", added)
	}
	if got := store.Get().GitHub.Known; len(got) != 2 {
		t.Errorf("known repositories are %v, want both recorded", got)
	}
	if got := store.Get().GitHub.Selected; len(got) != 0 {
		t.Errorf("selection is %v, want empty", got)
	}
}

func TestDiscoverAdoptsOnlyGenuinelyNewRepositories(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.Update(func(c *Config) {
		c.GitHub.AutoInclude = true
		c.GitHub.Selected = []string{"a/one"}
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if _, err := store.Discover([]string{"a/one", "b/two"}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	added, err := store.Discover([]string{"a/one", "b/two", "c/three"})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(added) != 1 || added[0] != "c/three" {
		t.Fatalf("adopted %v, want only c/three", added)
	}

	got := store.Get().GitHub.Selected
	want := []string{"a/one", "c/three"}
	if len(got) != len(want) {
		t.Fatalf("selection is %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("selection is %v, want %v", got, want)
		}
	}

	// b/two was offered and left unticked: it must stay that way however often
	// the account is listed again.
	if again, err := store.Discover([]string{"a/one", "b/two", "c/three"}); err != nil {
		t.Fatalf("Discover: %v", err)
	} else if len(again) != 0 {
		t.Errorf("a second listing adopted %v, want nothing", again)
	}
}

func TestDiscoverRecordsWithoutSelectingWhenTheSettingIsOff(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.Discover([]string{"a/one"}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	added, err := store.Discover([]string{"a/one", "b/two"})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(added) != 0 {
		t.Errorf("adopted %v although automatic inclusion is off", added)
	}
	// Recording still has to happen, or switching the setting on later would
	// treat the whole account as new.
	if got := store.Get().GitHub.Known; len(got) != 2 {
		t.Errorf("known repositories are %v, want both recorded", got)
	}
}

func TestWebURLIsValidated(t *testing.T) {
	cases := map[string]bool{
		"":                        true,
		"http://diskstation:8477": true,
		"https://nas.example.com": true,
		"diskstation:8477":        false,
		"javascript:alert(1)":     false,
		"file:///etc/passwd":      false,
		"http://":                 false,
	}
	for value, ok := range cases {
		cfg := Default()
		cfg.WebURL = value
		if err := Validate(cfg); (err == nil) != ok {
			t.Errorf("WebURL %q: error %v, want ok=%v", value, err, ok)
		}
	}
}

func TestWebURLLosesItsTrailingSlash(t *testing.T) {
	if got := NormaliseWebURL("  http://diskstation:8477/  "); got != "http://diskstation:8477" {
		t.Errorf("got %q, want the trimmed address", got)
	}
}

// An upgrade keeps config.json and the key file; the new build has to read the
// file the old build wrote, with its settings intact and the fields that did
// not exist yet simply absent.
func TestAConfigFileFromAnOlderVersionIsReadUnchanged(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	keyPath := filepath.Join(dir, ".key")

	store, err := NewStore(cfgPath, keyPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	const token = "ghp_thisIsAFakeTokenForTesting1234567890"
	if _, err := store.Update(func(c *Config) {
		c.Language = "de"
		c.PasswordHash, c.PasswordSalt = "deadbeef", "cafe"
		c.GitHub.Token = token
		c.GitHub.Selected = []string{"octocat/hello-world", "acme/tooling"}
		c.Backup.Directory = "/volume1/Backup/GitHub"
		c.Backup.RetentionDays = 45
		c.Schedule = Schedule{Enabled: true, Time: "13:00", Timezone: "Europe/Vienna"}
		c.SMTP = SMTP{
			Host: "smtp.example.com", Port: 465, TLS: TLSImplicit,
			Username: "nas", Password: "hunter2hunter2",
			From: "nas@example.com", To: "me@example.com", Mode: MailOnError,
		}
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}

	// Strip what the older version did not write, leaving the real encrypted
	// secrets in place.
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var onDisk map[string]any
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	delete(onDisk, "web_url")
	github, _ := onDisk["github"].(map[string]any)
	delete(github, "auto_include")
	delete(github, "known")
	old, err := json.MarshalIndent(onDisk, "", "  ")
	if err != nil {
		t.Fatalf("encode config: %v", err)
	}
	if err := os.WriteFile(cfgPath, old, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	reopened, err := NewStore(cfgPath, keyPath)
	if err != nil {
		t.Fatalf("reopening the older file failed - an upgrade would lose the settings: %v", err)
	}
	got := reopened.Get()

	if got.GitHub.Token != token {
		t.Errorf("token is %q, want it decrypted and intact", got.GitHub.Token)
	}
	if got.SMTP.Password != "hunter2hunter2" {
		t.Errorf("SMTP password is %q, want it decrypted and intact", got.SMTP.Password)
	}
	if len(got.GitHub.Selected) != 2 {
		t.Errorf("selection is %v, want both repositories", got.GitHub.Selected)
	}
	if got.Backup.Directory != "/volume1/Backup/GitHub" || got.Backup.RetentionDays != 45 {
		t.Errorf("backup settings are %+v", got.Backup)
	}
	if got.Schedule.Time != "13:00" || got.Schedule.Timezone != "Europe/Vienna" || !got.Schedule.Enabled {
		t.Errorf("schedule is %+v", got.Schedule)
	}
	if got.SMTP.Host != "smtp.example.com" || got.SMTP.Port != 465 || got.SMTP.Mode != MailOnError {
		t.Errorf("SMTP settings are %+v", got.SMTP)
	}
	if got.PasswordHash != "deadbeef" || got.PasswordSalt != "cafe" {
		t.Error("the interface password was lost")
	}

	// The settings that did not exist yet start at their defaults rather than
	// switching themselves on.
	if got.WebURL != "" || got.GitHub.AutoInclude || len(got.GitHub.Known) != 0 {
		t.Errorf("new settings came up as %q / %v / %v, want the defaults",
			got.WebURL, got.GitHub.AutoInclude, got.GitHub.Known)
	}
}

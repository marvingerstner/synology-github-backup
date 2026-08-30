package logging

import (
	"bytes"
	"strings"
	"testing"
)

func TestRedactRemovesRegisteredSecrets(t *testing.T) {
	ClearSecrets()
	t.Cleanup(ClearSecrets)

	RegisterSecret("s3cr3t-password")
	got := Redact("connecting with s3cr3t-password now")
	if strings.Contains(got, "s3cr3t-password") {
		t.Errorf("secret survived redaction: %q", got)
	}
}

func TestRedactCatchesTokenShapedStringsWithoutRegistration(t *testing.T) {
	ClearSecrets()
	t.Cleanup(ClearSecrets)

	cases := []string{
		"ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"github_pat_11ABCDEFG0abcdefghijkl_mnopqrstuvwxyz",
	}
	for _, token := range cases {
		got := Redact("git failed: authentication with " + token)
		if strings.Contains(got, token) {
			t.Errorf("token-shaped string was not redacted: %q", got)
		}
	}
}

func TestRedactStripsCredentialsFromURLs(t *testing.T) {
	ClearSecrets()
	t.Cleanup(ClearSecrets)

	got := Redact("fatal: could not read https://x-access-token:abc123def@github.com/o/r.git")
	if strings.Contains(got, "abc123def") {
		t.Errorf("URL credentials survived redaction: %q", got)
	}
	if !strings.Contains(got, "github.com/o/r.git") {
		t.Errorf("redaction destroyed the useful part of the message: %q", got)
	}
}

// The logger must redact on the way to the file, not only in the ring buffer.
func TestLoggerRedactsWhatItWrites(t *testing.T) {
	ClearSecrets()
	t.Cleanup(ClearSecrets)
	RegisterSecret("ghp_supersecrettoken1234")

	var sink bytes.Buffer
	log := New(&sink, NewRing(10))
	log.Errorf("clone failed for %s: %s", "octocat/hello", "bad token ghp_supersecrettoken1234")

	if strings.Contains(sink.String(), "ghp_supersecrettoken1234") {
		t.Errorf("secret reached the log sink: %q", sink.String())
	}
	if len(log.Lines()) != 1 {
		t.Fatalf("ring holds %d lines, want 1", len(log.Lines()))
	}
	if strings.Contains(log.Lines()[0], "ghp_supersecrettoken1234") {
		t.Errorf("secret reached the ring buffer: %q", log.Lines()[0])
	}
}

func TestRingKeepsOnlyTheMostRecentLines(t *testing.T) {
	ring := NewRing(3)
	log := New(&bytes.Buffer{}, ring)
	for _, msg := range []string{"one", "two", "three", "four", "five"} {
		log.Infof("%s", msg)
	}

	lines := ring.Lines()
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3", len(lines))
	}
	if !strings.Contains(lines[0], "three") || !strings.Contains(lines[2], "five") {
		t.Errorf("ring kept the wrong window: %v", lines)
	}
}

func TestShortValuesAreNotRegistered(t *testing.T) {
	ClearSecrets()
	t.Cleanup(ClearSecrets)

	// Registering a very short string would redact ordinary words everywhere.
	RegisterSecret("abc")
	if got := Redact("abc is a normal word here"); !strings.Contains(got, "abc") {
		t.Errorf("a three-character value was registered as a secret: %q", got)
	}
}

package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// berlin is the zone the product defaults to, so the tests exercise the same
// arithmetic that a real installation performs.
func berlin(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("load Europe/Berlin: %v", err)
	}
	return loc
}

// writeArchive creates a fake archive whose name carries the given timestamp.
func writeArchive(t *testing.T, dir string, when time.Time, size int) string {
	t.Helper()
	name := "owner__repo_" + when.Format(stampLayout) + ".zip"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, make([]byte, size), 0o640); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func TestPurgeRemovesOnlyExpiredArchives(t *testing.T) {
	dir := t.TempDir()
	loc := berlin(t)
	now := time.Date(2026, 8, 30, 3, 0, 0, 0, loc)

	fresh := writeArchive(t, dir, now.AddDate(0, 0, -1), 100)
	borderline := writeArchive(t, dir, now.AddDate(0, 0, -6), 100)
	old := writeArchive(t, dir, now.AddDate(0, 0, -40), 500)

	removed, freed, err := purge(dir, 7, now, loc)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed %d archives, want 1", removed)
	}
	if freed != 500 {
		t.Errorf("freed %d bytes, want 500", freed)
	}

	for _, keep := range []string{fresh, borderline} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("%s should have been kept: %v", filepath.Base(keep), err)
		}
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("%s should have been deleted", filepath.Base(old))
	}
}

// The rule that matters most: a NAS that was offline for longer than the
// retention period must not wake up and delete its only remaining backup.
func TestPurgeAlwaysKeepsTheNewestArchive(t *testing.T) {
	dir := t.TempDir()
	loc := berlin(t)
	now := time.Date(2026, 8, 30, 3, 0, 0, 0, loc)

	newest := writeArchive(t, dir, now.AddDate(0, 0, -100), 100)
	older := writeArchive(t, dir, now.AddDate(0, 0, -200), 100)

	removed, _, err := purge(dir, 7, now, loc)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed %d archives, want 1", removed)
	}
	if _, err := os.Stat(newest); err != nil {
		t.Error("the newest archive was deleted even though it is the only copy left")
	}
	if _, err := os.Stat(older); !os.IsNotExist(err) {
		t.Error("the older archive should have been deleted")
	}
}

func TestPurgeOnSingleOrMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	loc := berlin(t)
	now := time.Now().In(loc)

	removed, _, err := purge(filepath.Join(dir, "does-not-exist"), 7, now, loc)
	if err != nil || removed != 0 {
		t.Errorf("missing directory: removed=%d err=%v, want 0 and no error", removed, err)
	}

	writeArchive(t, dir, now.AddDate(0, 0, -365), 100)
	if removed, _, err := purge(dir, 7, now, loc); err != nil || removed != 0 {
		t.Errorf("single archive: removed=%d err=%v, want 0 and no error", removed, err)
	}
}

func TestPurgeIgnoresUnrelatedFiles(t *testing.T) {
	dir := t.TempDir()
	loc := berlin(t)
	now := time.Now().In(loc)
	writeArchive(t, dir, now, 10)
	writeArchive(t, dir, now.AddDate(0, 0, -30), 10)

	readme := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(readme, []byte("keep me"), 0o640); err != nil {
		t.Fatal(err)
	}

	if _, _, err := purge(dir, 7, now, loc); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if _, err := os.Stat(readme); err != nil {
		t.Error("purge deleted a non-archive file")
	}
}

func TestTimestampFallsBackToModTime(t *testing.T) {
	loc := berlin(t)
	fallback := time.Date(2020, 1, 1, 0, 0, 0, 0, loc)
	if got := timestampOf("no-timestamp-here.zip", fallback, loc); !got.Equal(fallback) {
		t.Errorf("got %v, want the fallback %v", got, fallback)
	}

	want := time.Date(2026, 8, 30, 3, 15, 0, 0, loc)
	if got := timestampOf("owner__repo_2026-08-30_0315.zip", fallback, loc); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSanitiseKeepsNamesSafe(t *testing.T) {
	cases := map[string]string{
		"octocat/hello-world": "octocat/hello-world",
		"../../etc/passwd":    "etc/passwd",
		"weird name!":         "weird-name",
		"...":                 "repository",
	}
	for in, want := range cases {
		if got := sanitise(in); got != want {
			t.Errorf("sanitise(%q) = %q, want %q", in, got, want)
		}
	}

	if got := archiveBase("octocat/hello-world"); got != "octocat__hello-world" {
		t.Errorf("archiveBase = %q", got)
	}
	if got := archiveBase("../../etc/passwd"); got != "etc__passwd" {
		t.Errorf("archiveBase on a traversal attempt = %q", got)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{
		0:             "0 B",
		512:           "512 B",
		1536:          "1.5 KB",
		5_242_880:     "5.0 MB",
		3_221_225_472: "3.0 GB",
	}
	for in, want := range cases {
		if got := HumanBytes(in); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

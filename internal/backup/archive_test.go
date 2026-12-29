package backup

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/logging"
)

// makeSourceRepo builds a small repository with two branches and a tag, so a
// mirror clone has something meaningful to capture.
func makeSourceRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed; skipping the clone round-trip test")
	}

	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}

	run("init", "--quiet", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("README.md", filepath.Join(dir, "readme-link")); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md", "bin/run.sh", "readme-link")
	run("commit", "--quiet", "-m", "first commit")
	run("tag", "v1.0.0")

	// A slashed name exercises the folder nesting in the archive.
	run("checkout", "--quiet", "-b", "feature/login")
	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("work in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "feature.txt")
	run("commit", "--quiet", "-m", "second commit")
	run("checkout", "--quiet", "main")
	return dir
}

// roundTrip mirrors, archives, unzips and clones back, asserting that the
// history and every ref survived. This is the promise the whole tool makes.
func roundTrip(t *testing.T, cloner *Cloner) {
	t.Helper()
	source := makeSourceRepo(t)
	cloner.remoteURL = func(string) string { return source }

	work := t.TempDir()
	bare := filepath.Join(work, "hello-world.git")
	if err := cloner.Mirror(context.Background(), "octocat/hello-world", "", bare); err != nil {
		t.Fatalf("Mirror: %v", err)
	}

	stats, err := inspect(bare)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if stats.Branches != 2 {
		t.Errorf("captured %d branches, want 2 (main and feature/login)", stats.Branches)
	}
	if stats.Tags != 1 {
		t.Errorf("captured %d tags, want 1", stats.Tags)
	}

	dest := filepath.Join(work, "backup.zip")
	size, err := archive(bare, dest, manifest{
		FullName:  "octocat/hello-world",
		HTMLURL:   "https://github.com/octocat/hello-world",
		Branch:    "main",
		CreatedAt: time.Now(),
		Stats:     stats,
		Language:  "de",
	}, func(format string, args ...any) {
		t.Errorf("unexpected warning: "+format, args...)
	})
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if size <= 0 {
		t.Fatal("archive reported a size of zero")
	}

	zr, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	present := map[string]*zip.File{}
	for _, f := range zr.File {
		present[f.Name] = f
		if strings.Contains(f.Name, "..") {
			t.Errorf("archive contains a path traversal entry: %q", f.Name)
		}
	}

	// The whole point of the layout: the files are simply there, per branch.
	for _, want := range []string{
		"BACKUP_INFO.txt",
		"main/README.md",
		"main/bin/run.sh",
		"feature/login/README.md",
		"feature/login/feature.txt",
		"hello-world.git/HEAD",
	} {
		if present[want] == nil {
			t.Errorf("archive is missing %q", want)
		}
	}
	// A branch must only carry its own content.
	if present["main/feature.txt"] != nil {
		t.Error("main/ contains a file that only exists on the other branch")
	}

	if f := present["main/README.md"]; f != nil {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open main/README.md: %v", err)
		}
		body, _ := io.ReadAll(rc)
		rc.Close()
		if string(body) != "# hello\n" {
			t.Errorf("main/README.md holds %q", body)
		}
	}
	if f := present["main/bin/run.sh"]; f != nil {
		if mode := f.Mode(); mode&0o111 == 0 {
			t.Errorf("the executable bit was lost, mode is %v", mode)
		}
	}
	if f := present["main/readme-link"]; f == nil {
		t.Error("the symlink is missing from the archive")
	} else if f.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was stored as a plain file, mode is %v", f.Mode())
	}
	zr.Close()

	// The real test: unzip and clone back out.
	restoreRoot := filepath.Join(work, "restore")
	unzip(t, dest, restoreRoot)

	restored := filepath.Join(work, "restored")
	out, err := exec.Command("git", "clone", "--quiet",
		filepath.Join(restoreRoot, "hello-world.git"), restored).CombinedOutput()
	if err != nil {
		t.Fatalf("cloning the restored repository failed: %v\n%s", err, out)
	}

	if _, err := os.Stat(filepath.Join(restored, "README.md")); err != nil {
		t.Errorf("README.md is missing from the restored working tree: %v", err)
	}

	tags, err := exec.Command("git", "-C", restored, "tag", "-l").Output()
	if err != nil || !strings.Contains(string(tags), "v1.0.0") {
		t.Errorf("tag v1.0.0 did not survive the round trip (tags: %q, err: %v)", tags, err)
	}

	branches, err := exec.Command("git", "-C", restored, "branch", "-r").Output()
	if err != nil || !strings.Contains(string(branches), "feature/login") {
		t.Errorf("branch \"feature/login\" did not survive the round trip (branches: %q, err: %v)", branches, err)
	}
}

func TestRoundTripWithSystemGit(t *testing.T) {
	path, ok := findGit()
	if !ok {
		t.Skip("no git binary available")
	}
	roundTrip(t, &Cloner{GitBinary: path, log: logging.Discard(), remoteURL: githubURL})
}

func TestRoundTripWithGoGit(t *testing.T) {
	roundTrip(t, &Cloner{log: logging.Discard(), remoteURL: githubURL})
}

func TestManifestMentionsRestoreCommand(t *testing.T) {
	for _, lang := range []string{"de", "en", "fr"} {
		text := manifest{
			FullName: "octocat/hello-world", Branch: "main",
			CreatedAt: time.Now(), Language: lang,
			Stats: Stats{Branches: 2, Tags: 1, Head: "abc123"},
		}.render()

		for _, want := range []string{"octocat/hello-world", "git clone", "hello-world.git", "abc123"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s manifest is missing %q:\n%s", lang, want, text)
			}
		}
	}
}

func unzip(t *testing.T, archivePath, dest string) {
	t.Helper()
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		target := filepath.Join(dest, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(os.PathSeparator)) {
			t.Fatalf("entry %q escapes the destination", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o750); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			t.Fatal(err)
		}

		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(target)
		if err != nil {
			rc.Close()
			t.Fatal(err)
		}
		if _, err := out.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		out.Close()
		rc.Close()
	}
}

// The archive must be usable by someone who has never touched git: unpack it,
// open the branch folder, and the files are simply there.
func TestUnpackedArchiveIsDirectlyUsable(t *testing.T) {
	source := makeSourceRepo(t)
	cloner := &Cloner{log: logging.Discard(), remoteURL: func(string) string { return source }}

	work := t.TempDir()
	bare := filepath.Join(work, "hello-world.git")
	if err := cloner.Mirror(context.Background(), "octocat/hello-world", "", bare); err != nil {
		t.Fatalf("Mirror: %v", err)
	}
	stats, err := inspect(bare)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}

	dest := filepath.Join(work, "backup.zip")
	if _, err := archive(bare, dest, manifest{
		FullName: "octocat/hello-world", Branch: "main",
		CreatedAt: time.Now(), Stats: stats, Language: "de",
	}, func(string, ...any) {}); err != nil {
		t.Fatalf("archive: %v", err)
	}

	out := filepath.Join(work, "unpacked")
	unzip(t, dest, out)

	// Reading a file straight off disk after unpacking is the actual promise.
	body, err := os.ReadFile(filepath.Join(out, "main", "README.md"))
	if err != nil {
		t.Fatalf("reading main/README.md after unpacking: %v", err)
	}
	if string(body) != "# hello\n" {
		t.Errorf("main/README.md holds %q", body)
	}

	if _, err := os.Stat(filepath.Join(out, "feature", "login", "feature.txt")); err != nil {
		t.Errorf("the second branch's file is not on disk: %v", err)
	}

	note, err := os.ReadFile(filepath.Join(out, "BACKUP_INFO.txt"))
	if err != nil {
		t.Fatalf("read BACKUP_INFO.txt: %v", err)
	}
	for _, want := range []string{"main/", "feature/login/", "hello-world.git", "git clone"} {
		if !strings.Contains(string(note), want) {
			t.Errorf("BACKUP_INFO.txt does not mention %q:\n%s", want, note)
		}
	}
}

func TestBranchFolderNamesAreMadeSafe(t *testing.T) {
	cases := map[string]string{
		"main":          "main",
		"feature/login": "feature/login",
		"release: v2":   "release- v2",
		"../escape":     "escape",
		"weird\\name":   "weird-name",
		"  ":            "branch",
		"trailing.":     "trailing",
	}
	for in, want := range cases {
		if got := sanitiseBranch(in); got != want {
			t.Errorf("sanitiseBranch(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCollidingBranchFoldersGetDistinctNames(t *testing.T) {
	used := map[string]bool{}
	first := uniqueFolder("feature-a", used)
	second := uniqueFolder("feature-a", used)
	if first != "feature-a" || second != "feature-a-2" {
		t.Errorf("got %q and %q, want feature-a and feature-a-2", first, second)
	}
}

func TestDefaultBranchIsListedFirst(t *testing.T) {
	names := []string{"zeta", "develop", "main", "alpha"}
	sortBranches(names, "main")
	if names[0] != "main" {
		t.Errorf("the default branch is at position %v, want first: %v", names, names)
	}
	for i := 1; i < len(names)-1; i++ {
		if names[i] > names[i+1] {
			t.Errorf("the remaining branches are not alphabetical: %v", names)
			break
		}
	}
}

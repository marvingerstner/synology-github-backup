package report

import (
	"os"
	"testing"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
)

// TestWritePreview is not an assertion but a tool: it writes the HTML report
// in each of its shapes to a directory so the design can be looked at in a
// browser after it is changed. It does nothing unless GHB_PREVIEW names a
// directory.
//
//	GHB_PREVIEW=/tmp/report go test ./internal/report -run TestWritePreview
//
// The mark is referenced as "cid:", which only a mail client resolves; in a
// browser that one picture stays blank.
func TestWritePreview(t *testing.T) {
	dir := os.Getenv("GHB_PREVIEW")
	if dir == "" {
		t.Skip("set GHB_PREVIEW to a directory to write the previews")
	}

	failed := failedRun()
	failed.Repos[1].ErrorCode = backup.CodeCloneFailed
	failed.AutoAdded = []string{"octocat/brand-new"}
	failed.Removed, failed.FreedBytes = 2, 9_000_000
	failed.FinishedAt = failed.StartedAt.Add(7 * time.Minute)

	ok := successfulRun()
	ok.Removed, ok.FreedBytes = 3, 21_000_000

	empty := successfulRun()
	empty.Repos[1].Empty = true
	empty.Repos[1].Branches, empty.Repos[1].Tags, empty.Repos[1].Bytes = 0, 0, 17_507
	empty.AutoAdded = []string{"octocat/two"}

	vanished := successfulRun()
	vanished.Vanished = []string{"octocat/old-prototype"}
	vanished.AutoAdded = []string{"octocat/brand-new"}
	vanished.Removed, vanished.FreedBytes = 1, 5_000_000

	aborted := backup.Result{
		Trigger:   backup.TriggerSchedule,
		Error:     "no write permission in /volume1/Backup/GitHub: permission denied",
		ErrorCode: backup.CodeDirNotWritable,
		StartedAt: time.Date(2026, 8, 30, 3, 0, 0, 0, time.UTC),
	}
	aborted.FinishedAt = aborted.StartedAt.Add(2 * time.Second)

	for name, r := range map[string]backup.Result{"failed": failed, "ok": ok, "aborted": aborted, "vanished": vanished, "empty": empty} {
		_, _, htmlBody := Compose("de", r, "http://diskstation:8477")
		if err := os.WriteFile(dir+"/report-"+name+".html", []byte(htmlBody), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

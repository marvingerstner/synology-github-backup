package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// stampLayout is the date/time suffix used in archive file names.
const stampLayout = "2006-01-02_1504"

// stampPattern extracts that suffix again during a retention sweep.
var stampPattern = regexp.MustCompile(`_(\d{4}-\d{2}-\d{2}_\d{4})\.zip$`)

// archiveFile is one backup on disk.
type archiveFile struct {
	path  string
	when  time.Time
	bytes int64
}

// purge deletes archives in dir older than retentionDays and returns how many
// files and bytes were freed.
//
// The newest archive is always kept, whatever its age. Without that rule a NAS
// that was offline for longer than the retention period would wake up and
// delete the only copy it had.
func purge(dir string, retentionDays int, now time.Time, loc *time.Location) (removed int, freed int64, err error) {
	files, err := listArchives(dir, loc)
	if err != nil {
		return 0, 0, err
	}
	if len(files) <= 1 {
		return 0, 0, nil
	}

	// Newest first, so index 0 is the one we never touch.
	sort.Slice(files, func(i, j int) bool { return files[i].when.After(files[j].when) })

	cutoff := now.AddDate(0, 0, -retentionDays)
	var errs []string
	for _, f := range files[1:] {
		if !f.when.Before(cutoff) {
			continue
		}
		if err := os.Remove(f.path); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", filepath.Base(f.path), err))
			continue
		}
		removed++
		freed += f.bytes
	}
	if len(errs) > 0 {
		return removed, freed, fmt.Errorf("could not delete %d old archive(s): %s",
			len(errs), strings.Join(errs, "; "))
	}
	return removed, freed, nil
}

// listArchives reads the .zip files in dir, dating each by the timestamp in its
// name and falling back to the modification time.
func listArchives(dir string, loc *time.Location) ([]archiveFile, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}

	var out []archiveFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".zip") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, archiveFile{
			path:  filepath.Join(dir, e.Name()),
			when:  timestampOf(e.Name(), info.ModTime(), loc),
			bytes: info.Size(),
		})
	}
	return out, nil
}

func timestampOf(name string, fallback time.Time, loc *time.Location) time.Time {
	m := stampPattern.FindStringSubmatch(name)
	if m == nil {
		return fallback
	}
	t, err := time.ParseInLocation(stampLayout, m[1], loc)
	if err != nil {
		return fallback
	}
	return t
}

// DirectorySize sums the size of every archive below root. Used for the
// "space used" figure in the overview.
func DirectorySize(root string) (files int, bytes int64, err error) {
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			// An unreadable subdirectory should not blank out the whole figure.
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".zip") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		files++
		bytes += info.Size()
		return nil
	})
	if os.IsNotExist(err) {
		return 0, 0, nil
	}
	return files, bytes, err
}

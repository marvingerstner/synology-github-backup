package backup

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// BranchExport records what a single branch contributed to the archive.
type BranchExport struct {
	Name    string
	Folder  string
	Files   int
	Bytes   int64
	Skipped string
}

// exportBranches writes the checked-out files of every branch into zw, each
// under a folder named after the branch. This is what makes an unpacked
// archive directly usable: the files are simply there, ready to be re-uploaded
// or copied somewhere else, with no git needed.
//
// The default branch is exported first so it appears at the top of the listing.
func exportBranches(repo *gogit.Repository, zw *zip.Writer, defaultBranch string,
	modTime time.Time, warn func(string, ...any)) ([]BranchExport, error) {

	names, err := branchNames(repo)
	if err != nil {
		return nil, err
	}
	sortBranches(names, defaultBranch)

	// Folder names are derived from branch names, which may collide after
	// sanitising ("feature/a" and "feature-a" both become "feature-a").
	used := make(map[string]bool, len(names))

	exports := make([]BranchExport, 0, len(names))
	for _, name := range names {
		folder := uniqueFolder(sanitiseBranch(name), used)

		export, err := exportOneBranch(repo, zw, name, folder, modTime)
		if err != nil {
			// One unreadable branch must not cost us the rest of the backup.
			warn("branch %q could not be exported: %v", name, err)
			exports = append(exports, BranchExport{Name: name, Folder: folder, Skipped: err.Error()})
			continue
		}
		exports = append(exports, export)
	}
	return exports, nil
}

func exportOneBranch(repo *gogit.Repository, zw *zip.Writer, name, folder string,
	modTime time.Time) (BranchExport, error) {

	ref, err := repo.Reference(plumbing.NewBranchReferenceName(name), true)
	if err != nil {
		return BranchExport{}, fmt.Errorf("resolve branch: %w", err)
	}
	commit, err := repo.CommitObject(ref.Hash())
	if err != nil {
		return BranchExport{}, fmt.Errorf("read commit: %w", err)
	}
	tree, err := commit.Tree()
	if err != nil {
		return BranchExport{}, fmt.Errorf("read tree: %w", err)
	}

	export := BranchExport{Name: name, Folder: folder}

	walker := object.NewTreeWalker(tree, true, nil)
	defer walker.Close()

	for {
		entryPath, entry, err := walker.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return export, fmt.Errorf("walk tree: %w", err)
		}
		// Directories appear as their own entries; the paths below carry them.
		if entry.Mode == filemode.Dir {
			continue
		}
		// A submodule is a pointer to another repository, not content we hold.
		if entry.Mode == filemode.Submodule {
			continue
		}

		written, err := writeTreeEntry(repo, zw, folder, entryPath, entry, modTime)
		if err != nil {
			return export, err
		}
		export.Files++
		export.Bytes += written
	}
	return export, nil
}

func writeTreeEntry(repo *gogit.Repository, zw *zip.Writer, folder, entryPath string,
	entry object.TreeEntry, modTime time.Time) (int64, error) {

	blob, err := repo.BlobObject(entry.Hash)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", entryPath, err)
	}

	name := path.Join(folder, safeTreePath(entryPath))
	header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modTime}
	header.SetMode(zipMode(entry.Mode))
	if alreadyCompressed[strings.ToLower(path.Ext(entryPath))] {
		header.Method = zip.Store
	}

	w, err := zw.CreateHeader(header)
	if err != nil {
		return 0, fmt.Errorf("add %s: %w", name, err)
	}

	reader, err := blob.Reader()
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", entryPath, err)
	}
	defer reader.Close()

	written, err := io.Copy(w, reader)
	if err != nil {
		return 0, fmt.Errorf("write %s: %w", name, err)
	}
	return written, nil
}

// zipMode maps a git file mode onto the unix mode stored in the archive, so an
// executable script stays executable and a symlink stays a symlink.
func zipMode(mode filemode.FileMode) os.FileMode {
	switch mode {
	case filemode.Executable:
		return 0o755
	case filemode.Symlink:
		return os.ModeSymlink | 0o777
	default:
		return 0o644
	}
}

func branchNames(repo *gogit.Repository) ([]string, error) {
	iter, err := repo.Branches()
	if err != nil {
		return nil, fmt.Errorf("read branches: %w", err)
	}
	defer iter.Close()

	var names []string
	err = iter.ForEach(func(ref *plumbing.Reference) error {
		names = append(names, ref.Name().Short())
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("iterate branches: %w", err)
	}
	return names, nil
}

// sortBranches puts the default branch first and the rest in alphabetical
// order, so the archive listing opens with the branch people actually want.
func sortBranches(names []string, defaultBranch string) {
	sort.Slice(names, func(i, j int) bool {
		switch {
		case names[i] == defaultBranch:
			return true
		case names[j] == defaultBranch:
			return false
		default:
			return strings.ToLower(names[i]) < strings.ToLower(names[j])
		}
	})
}

// sanitiseBranch turns a branch name into a folder name that is safe on every
// filesystem. Slashes are kept, so "feature/login" nests naturally, but the
// components are cleaned of anything Windows or macOS would refuse.
func sanitiseBranch(name string) string {
	parts := strings.Split(name, "/")
	cleaned := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.Map(func(r rune) rune {
			switch r {
			case '\\', ':', '*', '?', '"', '<', '>', '|', 0:
				return '-'
			}
			if r < 0x20 {
				return '-'
			}
			return r
		}, part)
		part = strings.Trim(part, " .")
		if part == "" || part == "." || part == ".." {
			continue
		}
		cleaned = append(cleaned, part)
	}
	if len(cleaned) == 0 {
		return "branch"
	}
	return strings.Join(cleaned, "/")
}

// safeTreePath keeps a path from git inside the branch folder. Git itself
// rejects "..", but an archive is read by many tools and this costs nothing.
func safeTreePath(p string) string {
	parts := strings.Split(p, "/")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "/")
}

func uniqueFolder(base string, used map[string]bool) string {
	name := base
	for i := 2; used[strings.ToLower(name)]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	used[strings.ToLower(name)] = true
	return name
}

package backup

import (
	"archive/zip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// alreadyCompressed lists extensions where deflate costs CPU and saves nothing:
// git packfiles are zlib-compressed on disk already.
var alreadyCompressed = map[string]bool{
	".pack":   true,
	".idx":    true,
	".rev":    true,
	".bitmap": true,
}

// Stats summarises what a mirror clone actually captured.
type Stats struct {
	Branches int
	Tags     int
	Head     string
}

// inspect reads the ref database of a bare repository. It is cheap: no object
// traversal, just the loose and packed refs.
func inspect(bareDir string) (Stats, error) {
	repo, err := gogit.PlainOpen(bareDir)
	if err != nil {
		return Stats{}, fmt.Errorf("open cloned repository: %w", err)
	}
	iter, err := repo.References()
	if err != nil {
		return Stats{}, fmt.Errorf("read refs: %w", err)
	}
	defer iter.Close()

	var s Stats
	err = iter.ForEach(func(ref *plumbing.Reference) error {
		switch {
		case ref.Name().IsBranch():
			s.Branches++
		case ref.Name().IsTag():
			s.Tags++
		}
		return nil
	})
	if err != nil {
		return s, fmt.Errorf("iterate refs: %w", err)
	}
	if head, err := repo.Head(); err == nil {
		s.Head = head.Hash().String()
	}
	return s, nil
}

// manifest is the human-readable note placed at the root of every archive so a
// restore does not depend on remembering how the backup was made.
type manifest struct {
	FullName  string
	HTMLURL   string
	Branch    string
	CreatedAt time.Time
	Stats     Stats
	Language  string
	Exports   []BranchExport
}

func (m manifest) render() string {
	var b strings.Builder
	gitDir := m.repoName() + ".git"
	empty := m.Stats.Head == ""

	if m.Language == "de" {
		head := m.Stats.Head
		if empty {
			head = "(noch keine Commits)"
		}
		fmt.Fprintf(&b, "GitHub-Backup\n=============\n\n")
		fmt.Fprintf(&b, "Repository:      %s\n", m.FullName)
		fmt.Fprintf(&b, "URL:             %s\n", m.HTMLURL)
		fmt.Fprintf(&b, "Standard-Branch: %s\n", m.Branch)
		fmt.Fprintf(&b, "Gesichert am:    %s\n", m.CreatedAt.Format("02.01.2006 15:04:05 MST"))
		fmt.Fprintf(&b, "Branches:        %d\n", m.Stats.Branches)
		fmt.Fprintf(&b, "Tags:            %d\n", m.Stats.Tags)
		fmt.Fprintf(&b, "HEAD:            %s\n\n", head)

		fmt.Fprintf(&b, "Inhalt dieses Archivs\n---------------------\n\n")
		if empty {
			fmt.Fprintf(&b, "Dieses Repository war zum Zeitpunkt der Sicherung leer: es\n")
			fmt.Fprintf(&b, "enthielt noch keinen einzigen Commit. Gesichert ist deshalb nur\n")
			fmt.Fprintf(&b, "das leere Repository selbst - das ist kein Fehler.\n\n")
		} else {
			fmt.Fprintf(&b, "Für jeden Branch gibt es einen Ordner mit den fertigen Dateien.\n")
			fmt.Fprintf(&b, "Du kannst sie direkt öffnen, kopieren oder wieder hochladen —\n")
			fmt.Fprintf(&b, "git wird dafür nicht gebraucht.\n\n")
		}
		m.renderBranchList(&b, "Datei", "Dateien", "übersprungen")
		fmt.Fprintf(&b, "\n  %-28s vollständige Historie (alle Commits und Tags)\n\n", gitDir+"/")

		fmt.Fprintf(&b, "Wiederherstellen\n----------------\n\n")
		fmt.Fprintf(&b, "Nur die Dateien zurückspielen:\n")
		fmt.Fprintf(&b, "  Ordner des gewünschten Branches entpacken und den Inhalt\n")
		fmt.Fprintf(&b, "  verwenden, zum Beispiel per Drag-and-drop im Browser.\n\n")
		fmt.Fprintf(&b, "Das komplette Repository mit Historie zurückspielen:\n")
		fmt.Fprintf(&b, "  git clone %s %s\n", gitDir, m.repoName())
		return b.String()
	}

	if m.Language == "fr" {
		head := m.Stats.Head
		if empty {
			head = "(aucun commit pour le moment)"
		}
		fmt.Fprintf(&b, "Sauvegarde GitHub\n=================\n\n")
		fmt.Fprintf(&b, "Dépôt :              %s\n", m.FullName)
		fmt.Fprintf(&b, "URL :                %s\n", m.HTMLURL)
		fmt.Fprintf(&b, "Branche par défaut : %s\n", m.Branch)
		fmt.Fprintf(&b, "Sauvegardé le :      %s\n", m.CreatedAt.Format("02/01/2006 15:04:05 MST"))
		fmt.Fprintf(&b, "Branches :           %d\n", m.Stats.Branches)
		fmt.Fprintf(&b, "Tags :               %d\n", m.Stats.Tags)
		fmt.Fprintf(&b, "HEAD :               %s\n\n", head)

		fmt.Fprintf(&b, "Contenu de cette archive\n------------------------\n\n")
		if empty {
			fmt.Fprintf(&b, "Ce dépôt était vide au moment de la sauvegarde : il ne\n")
			fmt.Fprintf(&b, "contenait aucun commit. Seul le dépôt vide lui-même est\n")
			fmt.Fprintf(&b, "enregistré ici ; ce n'est pas une erreur.\n\n")
		} else {
			fmt.Fprintf(&b, "Chaque branche possède un dossier contenant ses fichiers,\n")
			fmt.Fprintf(&b, "prêts à être ouverts, copiés ou envoyés de nouveau, sans\n")
			fmt.Fprintf(&b, "avoir besoin de git.\n\n")
		}
		m.renderBranchList(&b, "fichier", "fichiers", "ignorée")
		fmt.Fprintf(&b, "\n  %-28s historique complet (tous les commits et tags)\n\n", gitDir+"/")

		fmt.Fprintf(&b, "Restauration\n------------\n\n")
		fmt.Fprintf(&b, "Uniquement les fichiers :\n")
		fmt.Fprintf(&b, "  Extrayez le dossier de la branche voulue et utilisez son\n")
		fmt.Fprintf(&b, "  contenu, par exemple par glisser-déposer dans un navigateur.\n\n")
		fmt.Fprintf(&b, "Le dépôt entier avec son historique :\n")
		fmt.Fprintf(&b, "  git clone %s %s\n", gitDir, m.repoName())
		return b.String()
	}

	head := m.Stats.Head
	if empty {
		head = "(no commits yet)"
	}
	fmt.Fprintf(&b, "GitHub backup\n=============\n\n")
	fmt.Fprintf(&b, "Repository:     %s\n", m.FullName)
	fmt.Fprintf(&b, "URL:            %s\n", m.HTMLURL)
	fmt.Fprintf(&b, "Default branch: %s\n", m.Branch)
	fmt.Fprintf(&b, "Backed up at:   %s\n", m.CreatedAt.Format("2006-01-02 15:04:05 MST"))
	fmt.Fprintf(&b, "Branches:       %d\n", m.Stats.Branches)
	fmt.Fprintf(&b, "Tags:           %d\n", m.Stats.Tags)
	fmt.Fprintf(&b, "HEAD:           %s\n\n", head)

	fmt.Fprintf(&b, "What is in this archive\n-----------------------\n\n")
	if empty {
		fmt.Fprintf(&b, "This repository was empty when it was backed up: it held no\n")
		fmt.Fprintf(&b, "commit at all. What is stored here is the empty repository\n")
		fmt.Fprintf(&b, "itself - this is not a failure.\n\n")
	} else {
		fmt.Fprintf(&b, "Every branch has a folder holding its files, ready to use.\n")
		fmt.Fprintf(&b, "Open them, copy them or upload them again - no git required.\n\n")
	}
	m.renderBranchList(&b, "file", "files", "skipped")
	fmt.Fprintf(&b, "\n  %-28s complete history (every commit and tag)\n\n", gitDir+"/")

	fmt.Fprintf(&b, "Restoring\n---------\n\n")
	fmt.Fprintf(&b, "Just the files:\n")
	fmt.Fprintf(&b, "  Unpack the folder of the branch you want and use its\n")
	fmt.Fprintf(&b, "  contents, for instance by dragging them into a browser.\n\n")
	fmt.Fprintf(&b, "The whole repository including its history:\n")
	fmt.Fprintf(&b, "  git clone %s %s\n", gitDir, m.repoName())
	return b.String()
}

// renderBranchList prints one aligned line per exported branch.
func (m manifest) renderBranchList(b *strings.Builder, one, many, skipped string) {
	for _, e := range m.Exports {
		folder := e.Folder + "/"
		if e.Skipped != "" {
			fmt.Fprintf(b, "  %-28s %s: %s\n", folder, skipped, e.Skipped)
			continue
		}
		unit := many
		if e.Files == 1 {
			unit = one
		}
		fmt.Fprintf(b, "  %-28s %d %s, %s\n", folder, e.Files, unit, HumanBytes(e.Bytes))
	}
}

func (m manifest) repoName() string {
	if i := strings.LastIndex(m.FullName, "/"); i >= 0 {
		return m.FullName[i+1:]
	}
	return m.FullName
}

// archive writes destZip from the bare mirror in bareDir.
//
// The layout is what makes the result usable without git: one folder per
// branch holding that branch's files ready to open or re-upload, plus the
// complete mirror under "<name>.git/" for a full restore.
func archive(bareDir, destZip string, m manifest, warn func(string, ...any)) (int64, error) {
	repo, err := gogit.PlainOpen(bareDir)
	if err != nil {
		return 0, fmt.Errorf("open cloned repository: %w", err)
	}

	tmp := destZip + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, fmt.Errorf("create archive: %w", err)
	}
	// A failed archive must not be left behind looking like a good backup.
	success := false
	defer func() {
		f.Close()
		if !success {
			os.Remove(tmp)
		}
	}()

	zw := zip.NewWriter(f)

	// Branches first: their result is what the note describes, so it has to be
	// known before the note is written.
	m.Exports, err = exportBranches(repo, zw, m.Branch, m.CreatedAt, warn)
	if err != nil {
		return 0, fmt.Errorf("export branches: %w", err)
	}

	note, err := zw.CreateHeader(&zip.FileHeader{
		Name:     "BACKUP_INFO.txt",
		Method:   zip.Deflate,
		Modified: m.CreatedAt,
	})
	if err != nil {
		return 0, fmt.Errorf("write note: %w", err)
	}
	if _, err := io.WriteString(note, m.render()); err != nil {
		return 0, fmt.Errorf("write note: %w", err)
	}

	if err := addBareRepository(zw, bareDir, m.repoName()+".git"); err != nil {
		return 0, err
	}

	if err := zw.Close(); err != nil {
		return 0, fmt.Errorf("finalise archive: %w", err)
	}
	if err := f.Sync(); err != nil {
		return 0, fmt.Errorf("flush archive: %w", err)
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, fmt.Errorf("measure archive: %w", err)
	}
	if err := f.Close(); err != nil {
		return 0, fmt.Errorf("close archive: %w", err)
	}
	if err := os.Rename(tmp, destZip); err != nil {
		return 0, fmt.Errorf("move archive into place: %w", err)
	}
	success = true
	return size, nil
}

// addBareRepository copies the mirror clone into the archive under prefix.
func addBareRepository(zw *zip.Writer, bareDir, prefix string) error {
	err := filepath.WalkDir(bareDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(bareDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := path.Join(prefix, filepath.ToSlash(rel))

		info, err := d.Info()
		if err != nil {
			return err
		}
		// Symlinks are not something a bare repo contains; skipping them keeps
		// the archive free of anything that could escape on unzip.
		if !info.Mode().IsRegular() && !d.IsDir() {
			return nil
		}

		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = name
		switch {
		case d.IsDir():
			hdr.Name += "/"
			hdr.Method = zip.Store
		case alreadyCompressed[strings.ToLower(filepath.Ext(rel))]:
			// Packfiles are zlib-compressed already; deflate would only burn CPU.
			hdr.Method = zip.Store
		default:
			hdr.Method = zip.Deflate
		}

		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}

		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer src.Close()
		_, err = io.Copy(w, src)
		return err
	})
	if err != nil {
		return fmt.Errorf("pack repository: %w", err)
	}
	return nil
}

// archiveBase turns "owner/repo" into the "owner__repo" stem used for both the
// per-repository folder and the archive file name.
func archiveBase(fullName string) string {
	return strings.ReplaceAll(sanitise(fullName), "/", "__")
}

// sanitise strips anything that could escape the backup directory or upset a
// filesystem, while keeping the name recognisable.
func sanitise(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.' || r == '/':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), ".-/")
	if out == "" {
		return "repository"
	}
	return out
}

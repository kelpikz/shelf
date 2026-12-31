package sites

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

var (
	ErrNotFolder    = errors.New("the Site is one file, not a folder")
	ErrFileConflict = errors.New("a file and a folder have the same path")
	ErrFileExists   = errors.New("the file is already in the Site")
	ErrSiteFull     = errors.New("the Site is full")
)

// stagedFile is the name of the new file until it gets its real name.
// checkName refuses dotfiles, so no file of a Site has this name.
const stagedFile = ".upload"

// MaxFile is the limit in bytes for the body of PutFile. checkStorage
// reserves only MaxUnpacked, so a larger MaxUpload does not apply.
func (s *Sites) MaxFile() int64 { return min(s.MaxUpload, s.MaxUnpacked) }

// PutFile adds one file to the folder Site at path, or replaces it. It
// reports if it replaced a file. All other files and settings stay the same.
func (s *Sites) PutFile(ctx context.Context, path, name string, body io.Reader) (Site, bool, error) {
	return s.putFile(ctx, path, name, body, false)
}

// PutNewFile is PutFile for a new name. It returns ErrFileExists, and changes
// nothing, if the Site has a file with this name.
func (s *Sites) PutNewFile(ctx context.Context, path, name string, body io.Reader) (Site, bool, error) {
	return s.putFile(ctx, path, name, body, true)
}

func (s *Sites) putFile(ctx context.Context, path, name string, body io.Reader, onlyNew bool) (Site, bool, error) {
	// Fail before the body is read. installFile checks the Site again.
	if _, err := folderSite(s.Check(ctx, path)); err != nil {
		return Site{}, false, err
	}
	if checkName(name) != nil {
		return Site{}, false, ErrBadFile
	}
	release, err := s.beginUpload()
	if err != nil {
		return Site{}, false, err
	}
	defer release()
	if err := s.prepareUploadStorage(ctx); err != nil {
		return Site{}, false, err
	}
	staged, size, err := s.stageFile(ctx, path, body)
	if err != nil {
		return Site{}, false, err
	}
	defer staged.discard()
	return s.installFile(ctx, staged, Entry{Name: name, Size: size}, onlyNew)
}

// folderSite takes the result of Check or Get and refuses all but a folder Site.
func folderSite(site Site, found bool, err error) (Site, error) {
	switch {
	case err != nil:
		return Site{}, err
	case !found:
		return Site{}, ErrNotFound
	case site.Kind != Folder:
		return Site{}, ErrNotFolder
	}
	return site, nil
}

// stageFile writes body to stagedFile in a new <path>-<uuid> folder and gives
// its size. The folder is on the disk of the live Site, so links work.
func (s *Sites) stageFile(ctx context.Context, path string, body io.Reader) (*stagedUpload, int64, error) {
	staged := &stagedUpload{path: path, kind: Folder, folder: path + "-" + uuid.NewString()}
	staged.dir = filepath.Join(s.dir, staged.folder)
	size, err := s.writeStaged(ctx, staged.dir, body)
	if err != nil {
		staged.discard()
		return nil, 0, err
	}
	return staged, size, nil
}

func (s *Sites) writeStaged(ctx context.Context, dir string, body io.Reader) (int64, error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(filepath.Join(dir, stagedFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	size, err := io.Copy(f, &limitReader{r: contextReader{ctx, body}, n: s.MaxFile(), err: ErrUploadTooLarge})
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = ctx.Err()
	}
	return size, err
}

// installFile completes the staged folder with the other files of the Site,
// then switches the record to it. The lock keeps the old folder in place
// until its files are linked.
func (s *Sites) installFile(ctx context.Context, staged *stagedUpload, file Entry, onlyNew bool) (Site, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := folderSite(s.Get(ctx, staged.path))
	if err != nil {
		return Site{}, false, err
	}
	files, dirs, err := s.walkTree(ctx, old)
	if err != nil {
		return Site{}, false, err
	}
	kept, err := s.keptFiles(files, dirs, file)
	if err != nil {
		return Site{}, false, err
	}
	replaced := len(kept) < len(files)
	if replaced && onlyNew {
		return Site{}, false, ErrFileExists
	}
	if err := s.linkFiles(ctx, old.folder, staged.folder, kept, dirs, file.Name); err != nil {
		return Site{}, false, err
	}
	site, err := s.commitStaged(ctx, staged, old.folder, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, `UPDATE sites SET folder = ?, updated_at = ? WHERE path = ?`,
			staged.folder, s.Now().Unix(), staged.path)
		return err
	})
	return site, replaced, err
}

// walkTree lists all files and folders of the Site, also the empty folders.
// A folder comes before its subfolders.
func (s *Sites) walkTree(ctx context.Context, site Site) (files []Entry, dirs []string, err error) {
	root, err := s.openRoot(site)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		switch {
		case name == ".":
		case d.IsDir():
			dirs = append(dirs, name)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			files = append(files, Entry{Name: name, Size: info.Size()})
		}
		return nil
	})
	return files, dirs, err
}

// foldCase maps Unicode case-equivalent names to one key so Go and Rust's
// str::to_lowercase agree on collisions such as Greek "ΟΣ"/"ος" and "İ"/"i̇".
func foldCase(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\u0130' { // Turkish İ -> i + combining dot above (I + dot after folding)
			b.WriteString("I\u0307")
			continue
		}
		minR := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < minR {
				minR = f
			}
		}
		b.WriteRune(minR)
	}
	return b.String()
}

// keptFiles gives the files that stay when file goes into the Site. It
// checks the limits of a full upload: folders count toward MaxFiles.
//
// A new name must not match an existing one with different case: the CLI
// cannot fetch such a Site to a disk that ignores case.
func (s *Sites) keptFiles(files []Entry, dirs []string, file Entry) ([]Entry, error) {
	isDir := map[string]bool{} // each exact name in the Site
	folded := map[string]bool{}
	for _, dir := range dirs {
		isDir[dir] = true
		folded[foldCase(dir)] = true
	}
	kept := make([]Entry, 0, len(files))
	unpacked := file.Size
	for _, e := range files {
		isDir[e.Name] = false
		folded[foldCase(e.Name)] = true
		if e.Name != file.Name {
			kept = append(kept, e)
			unpacked += e.Size
		}
	}

	if dir, found := isDir[file.Name]; dir || !found && folded[foldCase(file.Name)] {
		return nil, ErrFileConflict
	}
	count := len(kept) + 1 + len(dirs)
	for dir := pathpkg.Dir(file.Name); dir != "."; dir = pathpkg.Dir(dir) {
		if isDir[dir] {
			break // its parents are folders too
		}
		if folded[foldCase(dir)] {
			return nil, ErrFileConflict
		}
		count++
	}
	if unpacked > s.MaxUnpacked || count > s.MaxFiles {
		return nil, ErrSiteFull
	}
	return kept, nil
}

// linkFiles gives the staged file its real name in newFolder, makes dirs, and
// hard-links the kept files from oldFolder. Site files never change in place,
// so two folders can share them. dirs has the parents of all kept files.
func (s *Sites) linkFiles(ctx context.Context, oldFolder, newFolder string, kept []Entry, dirs []string, name string) error {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := root.MkdirAll(filepath.Join(newFolder, filepath.FromSlash(dir)), 0o755); err != nil {
			return err
		}
	}
	target := filepath.Join(newFolder, filepath.FromSlash(name))
	if err := root.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := root.Rename(filepath.Join(newFolder, stagedFile), target); err != nil {
		return err
	}
	for _, e := range kept {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := filepath.FromSlash(e.Name)
		if err := root.Link(filepath.Join(oldFolder, rel), filepath.Join(newFolder, rel)); err != nil {
			return err
		}
	}
	return nil
}

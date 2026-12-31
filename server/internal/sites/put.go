package sites

import (
	"context"
	"errors"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"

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
	size, err := io.Copy(f, &limitReader{r: contextReader{ctx, body}, n: s.MaxUpload, err: ErrUploadTooLarge})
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
	entries, err := s.walk(ctx, old, nil)
	if err != nil {
		return Site{}, false, err
	}
	kept, err := s.keptFiles(entries, file)
	if err != nil {
		return Site{}, false, err
	}
	replaced := len(kept) < len(entries)
	if replaced && onlyNew {
		return Site{}, false, ErrFileExists
	}
	if err := s.linkFiles(ctx, old.folder, staged.folder, kept, file.Name); err != nil {
		return Site{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return Site{}, false, err
	}
	// A cancel during the write can hide a commit, and discard would then
	// remove the live files.
	ctx = context.WithoutCancel(ctx)
	_, err = s.db.ExecContext(ctx, `UPDATE sites SET folder = ?, updated_at = ? WHERE path = ?`,
		staged.folder, s.Now().Unix(), staged.path)
	if err != nil {
		return Site{}, false, err
	}
	// Keep the installed files even if the following read fails.
	staged.installed = true
	s.removeFolder(old.folder)
	site, _, err := s.Get(ctx, staged.path)
	return site, replaced, err
}

// keptFiles gives the entries that stay when file goes into the Site. It
// checks the limits of a full upload: folders count toward MaxFiles.
func (s *Sites) keptFiles(entries []Entry, file Entry) ([]Entry, error) {
	kept := make([]Entry, 0, len(entries))
	dirs := map[string]bool{}
	addDirs := func(name string) {
		for dir := pathpkg.Dir(name); dir != "." && !dirs[dir]; dir = pathpkg.Dir(dir) {
			dirs[dir] = true
		}
	}
	addDirs(file.Name)
	unpacked := file.Size
	for _, e := range entries {
		if e.Name == file.Name {
			continue
		}
		if strings.HasPrefix(e.Name, file.Name+"/") || strings.HasPrefix(file.Name, e.Name+"/") {
			return nil, ErrFileConflict
		}
		kept = append(kept, e)
		addDirs(e.Name)
		unpacked += e.Size
	}
	if unpacked > s.MaxUnpacked || len(kept)+1+len(dirs) > s.MaxFiles {
		return nil, ErrSiteFull
	}
	return kept, nil
}

// linkFiles gives the staged file its real name in newFolder, and hard-links
// the kept files from oldFolder. Site files never change in place, so two
// folders can share them.
func (s *Sites) linkFiles(ctx context.Context, oldFolder, newFolder string, kept []Entry, name string) error {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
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
		link := filepath.Join(newFolder, rel)
		if err := root.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return err
		}
		if err := root.Link(filepath.Join(oldFolder, rel), link); err != nil {
			return err
		}
	}
	return nil
}

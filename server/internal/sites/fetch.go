package sites

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

var (
	ErrBadFile        = errors.New("bad file or folder name")
	ErrFileNotFound   = errors.New("file not found")
	ErrFolderNotFound = errors.New("folder not found")
	ErrIsFolder       = errors.New("this path is a folder")
	ErrNoFolders      = errors.New("a one-file Site has no folders")
	ErrSiteChanged    = errors.New("the Site changed during the read")
)

// Entry is one plain file of a Site. Name uses "/" and starts at the top of
// the Site, also when the list is for one folder.
type Entry struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Files lists the plain files of the Site at path, sorted by name. A nil
// folder means the whole Site.
func (s *Sites) Files(ctx context.Context, path string, folder *string) (Site, []Entry, error) {
	if folder != nil && checkName(*folder) != nil {
		return Site{}, nil, ErrBadFile
	}
	var entries []Entry
	site, err := s.readStable(ctx, path, func(site Site) (err error) {
		entries, err = s.walk(ctx, site, folder)
		return err
	})
	return site, entries, err
}

// OpenFile opens one plain file of the Site at path. The caller closes it.
func (s *Sites) OpenFile(ctx context.Context, path, name string) (Site, *os.File, int64, error) {
	if checkName(name) != nil {
		return Site{}, nil, 0, ErrBadFile
	}
	var f *os.File
	var size int64
	site, err := s.readStable(ctx, path, func(site Site) (err error) {
		if f != nil { // from a version that is gone
			f.Close()
			f = nil
		}
		f, size, err = s.openPlain(site, name)
		return err
	})
	if err != nil {
		if f != nil {
			f.Close()
		}
		return Site{}, nil, 0, err
	}
	return site, f, size, nil
}

// WriteArchive streams entries as a .tar.gz. On an error the gzip trailer is
// missing, so a reader can tell that the archive is not complete. If the
// files of this version are gone at the start, it returns ErrSiteChanged and
// writes nothing.
func (s *Sites) WriteArchive(w io.Writer, site Site, entries []Entry) error {
	root, err := s.openRoot(site)
	if err != nil {
		return changedIfMissing(err)
	}
	defer root.Close()
	// No deferred Close: it would write a valid end after an error.
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := archiveFile(tw, root, site, e); err != nil {
			return fmt.Errorf("archive %q: %w", e.Name, err)
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func archiveFile(tw *tar.Writer, root *os.Root, site Site, e Entry) error {
	f, err := root.Open(filepath.FromSlash(e.Name))
	if err != nil {
		return changedIfMissing(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != e.Size {
		return ErrSiteChanged
	}
	err = tw.WriteHeader(&tar.Header{
		Name: e.Name, Size: e.Size, Mode: 0o644, ModTime: site.UpdatedAt, Typeflag: tar.TypeReg,
	})
	if err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, e.Size)
	return err
}

// readStable runs read on the Site at path. A replace deletes the old files,
// so the result of read, also an error, counts only if the version is still
// the same after it. It gives up after 3 tries, like Serving.
func (s *Sites) readStable(ctx context.Context, path string, read func(Site) error) (Site, error) {
	for range 3 {
		site, found, err := s.Check(ctx, path)
		if err != nil {
			return Site{}, err
		}
		if !found {
			return Site{}, ErrNotFound
		}
		readErr := read(site)
		now, found, err := s.Get(ctx, path)
		if err != nil {
			return Site{}, err
		}
		if found && now.Version() == site.Version() {
			return site, readErr
		}
	}
	return Site{}, ErrSiteChanged
}

func (s *Sites) walk(ctx context.Context, site Site, folder *string) ([]Entry, error) {
	if folder != nil && site.Kind == File {
		return nil, ErrNoFolders
	}
	root, err := s.openRoot(site)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	top := "."
	if folder != nil {
		top = *folder
		info, err := root.Lstat(filepath.FromSlash(top))
		if isMissing(err) || err == nil && !info.IsDir() {
			return nil, ErrFolderNotFound
		}
		if err != nil {
			return nil, err
		}
	}
	entries := []Entry{}
	err = fs.WalkDir(root.FS(), top, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries = append(entries, Entry{Name: name, Size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	// WalkDir sorts each folder, not the full names: it gives "a/b" before "a.txt".
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

func (s *Sites) openPlain(site Site, name string) (*os.File, int64, error) {
	if site.Kind == File && name != site.File {
		return nil, 0, ErrFileNotFound
	}
	root, err := s.openRoot(site)
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	info, err := root.Lstat(filepath.FromSlash(name))
	switch {
	case isMissing(err):
		return nil, 0, ErrFileNotFound
	case err != nil:
		return nil, 0, err
	case info.IsDir():
		return nil, 0, ErrIsFolder
	case !info.Mode().IsRegular():
		return nil, 0, ErrFileNotFound
	}
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, 0, err
	}
	return f, info.Size(), nil
}

func (s *Sites) openRoot(site Site) (*os.Root, error) {
	return os.OpenRoot(filepath.Join(s.dir, site.folder))
}

// changedIfMissing is for files that were in the list: only a replace or a
// delete of the Site removes them.
func changedIfMissing(err error) error {
	if isMissing(err) {
		return fmt.Errorf("%w: %w", ErrSiteChanged, err)
	}
	return err
}

// isMissing also covers "a.txt/b", where a parent is a file.
func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

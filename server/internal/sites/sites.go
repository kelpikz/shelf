// Package sites keeps the Site records in SQLite and the Site files on the
// disk. All the rules about Sites live here.
package sites

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/klauspost/compress/zstd"
)

type ArchiveFormat string

const (
	ArchiveGzip      ArchiveFormat = "gzip"
	ArchiveZstd      ArchiveFormat = "zstd"
	ArchiveDeltaZstd ArchiveFormat = "delta+zstd"
)

const (
	zstdMaxWindow = 8 << 20
	zstdMaxMemory = 16 << 20
)

type Kind string

const (
	File   Kind = "file"   // one file, served at /path
	Folder Kind = "folder" // a folder with index.html, served at /path/
)

type Visibility string

const (
	Public   Visibility = "public"
	Private  Visibility = "private"
	Unlisted Visibility = "unlisted" // open to anyone with the link, not on the Index page
)

type Site struct {
	ID         int64
	Path       string
	Kind       Kind
	File       string // the file name of a one-file Site
	Visibility Visibility
	Archived   bool
	UpdatedAt  time.Time // the last upload

	folder string
}

// Sites keeps each Site's files in its own folder in dir. An upload goes into
// a new folder, and one database change switches the Site to it.
type Sites struct {
	db *sql.DB
	// The directory to which the sites are uploaded
	dir string
	Now func() time.Time

	// Limits for one upload.
	MaxUpload    int64 // bytes of the compressed archive
	MaxUnpacked  int64 // bytes of all files after unpacking
	MaxFiles     int
	MinFreeSpace uint64 // free bytes to leave after staging
	MaxStorage   int64  // total Site file bytes, including staging; 0 means no quota
	freeSpace    func(string) (uint64, error)

	// channel to ensure only 1 sites is being uploaded at the moment
	upload chan struct{}

	hashes hashCache // bounded SHA-256 cache per Site version

	mu sync.Mutex // one Publish or Delete at a time
}

func New(db *sql.DB, dataDir string) *Sites {
	return &Sites{
		db: db, dir: filepath.Join(dataDir, "sites"), Now: time.Now,
		MaxUpload: 10 << 20, MaxUnpacked: 50 << 20, MaxFiles: 10_000,
		MinFreeSpace: 1 << 30, freeSpace: diskFree, upload: make(chan struct{}, 1),
	}
}

// Get gives the Site at path, if there is one.
func (s *Sites) Get(ctx context.Context, path string) (Site, bool, error) {
	var site Site
	var updated int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, path, kind, file, folder, visibility, archived, updated_at FROM sites WHERE path = ?`, path).
		Scan(&site.ID, &site.Path, &site.Kind, &site.File, &site.folder, &site.Visibility, &site.Archived, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Site{}, false, nil
	}
	if err != nil {
		return Site{}, false, err
	}
	site.UpdatedAt = time.Unix(updated, 0)
	return site, true, nil
}

// List gives all Sites, the newest upload first.
func (s *Sites) List(ctx context.Context) ([]Site, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, path, kind, file, folder, visibility, archived, updated_at FROM sites ORDER BY updated_at DESC, path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Site
	for rows.Next() {
		var site Site
		var updated int64
		if err := rows.Scan(&site.ID, &site.Path, &site.Kind, &site.File, &site.folder, &site.Visibility, &site.Archived, &updated); err != nil {
			return nil, err
		}
		site.UpdatedAt = time.Unix(updated, 0)
		list = append(list, site)
	}
	return list, rows.Err()
}

// Version changes with each upload. Serving uses it as the ETag.
func (site Site) Version() string { return site.folder }

// URL gives the address of the Site relative to the Sites host.
func (site Site) URL() string {
	if site.Kind == File {
		return "/" + site.Path
	}
	return "/" + site.Path + "/"
}

// SetVisibility makes the Site at path Public, Unlisted, or Private.
func (s *Sites) SetVisibility(ctx context.Context, path string, v Visibility) error {
	_, err := s.Change(ctx, path, Changes{Visibility: &v})
	return err
}

// SetArchived takes the Site at path offline for Visitors, or puts it back.
// The signed-in Owner can still open it.
func (s *Sites) SetArchived(ctx context.Context, path string, archived bool) error {
	_, err := s.Change(ctx, path, Changes{Archived: &archived})
	return err
}

// Delete removes the Site at path and its files for ever. The path is then
// free. It removes the database row first: if the server stops before the
// folder is gone, Cleanup removes the folder at the next start.
func (s *Sites) Delete(ctx context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	site, ok, err := s.Get(ctx, path)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sites WHERE id = ?`, site.ID); err != nil {
		return err
	}
	s.removeFolder(site.folder)
	s.hashes.delete(site.folder)
	return nil
}

var ErrNotFound = errors.New("no Site at this path")

// Open opens a file of the Site. name uses "/" and has no leading "/". The
// file can never be outside the folder of the Site.
func (s *Sites) Open(site Site, name string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Join(s.dir, site.folder))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(filepath.FromSlash(name))
}

// Cleanup deletes the folders that no Site uses: an upload that stopped
// before the end, or a delete that stopped between its two steps. Run it at
// start-up, before any upload can be in progress.
func (s *Sites) Cleanup(ctx context.Context) error {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, site := range all {
		used[site.folder] = true
	}
	for _, e := range entries {
		if !used[e.Name()] {
			log.Printf("sites: cleanup: remove %s", e.Name())
			s.removeFolder(e.Name())
		}
	}
	return nil
}

func (s *Sites) removeFolder(folder string) {
	if err := os.RemoveAll(filepath.Join(s.dir, folder)); err != nil {
		log.Printf("sites: remove %s: %v", folder, err)
	}
}

// unpack writes the files of a .tar.gz into dir.
func (s *Sites) unpack(ctx context.Context, dir string, kind Kind, tarGz io.Reader) (string, error) {
	return s.unpackArchive(ctx, dir, kind, ArchiveGzip, tarGz)
}

// unpackArchive writes the files of a .tar.gz or .tar.zst into dir. It refuses
// an entry that can write outside dir (a link, "..", or an absolute path), a
// dotfile, and an upload over the limits. For a one-file Site, it gives the
// file name.
func (s *Sites) unpackArchive(ctx context.Context, dir string, kind Kind, format ArchiveFormat, archive io.Reader) (string, error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()

	limited := &limitReader{r: archive, n: s.MaxUpload, msg: "the upload is too large", err: ErrUploadTooLarge}
	var stream io.Reader
	var archiveLabel string
	switch format {
	case ArchiveGzip:
		gz, err := gzip.NewReader(limited)
		if err != nil {
			if errors.Is(err, ErrBadUpload) {
				return "", err
			}
			return "", fmt.Errorf("%w: not a .tar.gz: %w", ErrBadUpload, err)
		}
		defer gz.Close()
		stream = gz
		archiveLabel = ".tar.gz"
	case ArchiveZstd:
		dec, err := zstd.NewReader(limited,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(zstdMaxWindow),
			zstd.WithDecoderMaxMemory(zstdMaxMemory),
		)
		if err != nil {
			if errors.Is(err, ErrBadUpload) {
				return "", err
			}
			return "", fmt.Errorf("%w: not a .tar.zst: %w", ErrBadUpload, err)
		}
		defer dec.Close()
		stream = dec
		archiveLabel = ".tar.zst"
	default:
		return "", badUpload("unknown archive format %q", format)
	}

	// A small upload can unpack to a very large stream. Limit all of it: the
	// files, the tar headers and padding, and the data after the tar end.
	unpackedStream := &limitReader{
		r: stream, n: s.MaxUnpacked + int64(s.MaxFiles+1)*tarOverhead,
		msg: fmt.Sprintf("more than %d MB after unpacking", s.MaxUnpacked>>20),
	}
	checkedStream := contextReader{ctx, unpackedStream}
	tr := tar.NewReader(checkedStream)
	var names []string
	var unpacked int64
	// dirs holds each folder that the upload makes, also the parents that a
	// file name like "a/b/c.txt" makes. Folders use disk space, so they
	// count toward MaxFiles.
	dirs := map[string]bool{}
	files := map[string]bool{}
	tooMany := badUpload("more than %d files and folders", s.MaxFiles)
	addDirs := func(dir string) error {
		// Each "/" makes one more folder. Check the depth first, so that a
		// very deep name fails fast.
		if dir != "." && len(names)+strings.Count(dir, "/")+1 > s.MaxFiles {
			return tooMany
		}
		// The name is clean, so each parent is the part before a "/". When a
		// folder is in dirs, its parents are in dirs too.
		for dir != "." && !dirs[dir] {
			if files[dir] {
				return badUpload("file and folder conflict at %q", dir)
			}
			dirs[dir] = true
			i := strings.LastIndexByte(dir, '/')
			if i < 0 {
				break
			}
			dir = dir[:i]
		}
		if len(names)+len(dirs) > s.MaxFiles {
			return tooMany
		}
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if limited.n < 0 {
				return "", limited.err
			}
			if errors.Is(err, ErrBadUpload) {
				return "", err
			}
			return "", fmt.Errorf("%w: broken %s: %w", ErrBadUpload, archiveLabel, err)
		}

		name := strings.TrimSuffix(h.Name, "/")
		if err := checkName(name); err != nil {
			return "", err
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") || key == "SCHILY.realsize" {
				return "", badUpload("sparse files are not allowed")
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if kind == File {
				return "", badUpload("a one-file Site has no folders")
			}
			if err := addDirs(name); err != nil {
				return "", err
			}
			if err := root.MkdirAll(filepath.FromSlash(name), 0o755); err != nil {
				return "", err
			}
			continue
		case tar.TypeReg:
			if files[name] || dirs[name] {
				return "", badUpload("duplicate file or folder conflict at %q", name)
			}
			files[name] = true
		default:
			return "", badUpload("%q is not a plain file or folder", h.Name)
		}

		names = append(names, name)
		if err := addDirs(pathpkg.Dir(name)); err != nil {
			return "", err
		}
		// Compare with what is left, not the sum: a huge size makes the sum
		// overflow and go negative.
		if h.Size < 0 || h.Size > s.MaxUnpacked-unpacked {
			return "", badUpload("more than %d MB after unpacking", s.MaxUnpacked>>20)
		}
		unpacked += h.Size
		if err := writeFile(root, name, tr); err != nil {
			if limited.n < 0 {
				return "", limited.err
			}
			if errors.Is(err, ErrBadUpload) {
				return "", err
			}
			return "", fmt.Errorf("cannot write %q: %w", name, err)
		}
	}

	// The tar end is not the stream end. Read the rest, so that the archive
	// checksum is checked and data after the end counts toward the limits.
	if _, err := io.Copy(io.Discard, checkedStream); err != nil {
		if limited.n < 0 {
			return "", limited.err
		}
		if errors.Is(err, ErrBadUpload) {
			return "", err
		}
		return "", fmt.Errorf("%w: broken %s: %w", ErrBadUpload, archiveLabel, err)
	}

	switch {
	case kind == File && (len(names) != 1 || strings.Contains(names[0], "/")):
		return "", badUpload("a one-file Site has exactly one file")
	case kind == File:
		return names[0], nil
	case !slices.Contains(names, "index.html"):
		return "", badUpload("a folder needs index.html at its top")
	}
	return "", nil
}

// checkName refuses names that can leave the folder of the Site, and
// dotfiles like .env and .git, which must never go online.
func checkName(name string) error {
	if len(name) > 1024 || strings.Count(name, "/") >= 16 || !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") || !filepath.IsLocal(filepath.FromSlash(name)) {
		return badUpload("bad file name %q", name)
	}
	for _, c := range name {
		if unicode.IsControl(c) {
			return badUpload("control character in file name %q", name)
		}
	}
	for _, part := range strings.Split(name, "/") {
		if len(part) > 255 || strings.HasPrefix(part, ".") || part == "node_modules" {
			return badUpload("file name is not allowed: %q", name)
		}
	}
	return nil
}

func writeFile(root *os.Root, name string, r io.Reader) error {
	p := filepath.FromSlash(name)
	if err := root.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, archiveReader{r})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

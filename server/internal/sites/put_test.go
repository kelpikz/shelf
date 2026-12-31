package sites

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// contents gives the plain files of the Site at path, name to content.
func contents(t *testing.T, s *Sites, path string) map[string]string {
	t.Helper()
	site, entries, err := s.Files(context.Background(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range entries {
		f, err := s.Open(site, e.Name)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		got[e.Name] = string(b)
	}
	return got
}

// onlyFolder checks that no staged or old folder is left on the disk.
func onlyFolder(t *testing.T, dir string, want ...string) {
	t.Helper()
	folders, err := os.ReadDir(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	if len(folders) != len(want) || len(want) == 1 && folders[0].Name() != want[0] {
		t.Fatalf("folders = %v, want %v", folders, want)
	}
}

func fileInfo(t *testing.T, s *Sites, site Site, name string) fs.FileInfo {
	t.Helper()
	f, err := s.Open(site, name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestPutFileChangesOneFileOnly(t *testing.T) {
	s, dir := newSites(t)
	ctx := context.Background()
	_, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "old"}, entry{name: "css/a.css", body: "css"}))
	if err != nil {
		t.Fatal(err)
	}
	name, description, archived, public := "My notes", "About things", true, Public
	if _, err := s.Change(ctx, "notes", Changes{Visibility: &public, Name: &name, Description: &description}); err != nil {
		t.Fatal(err)
	}
	old, err := s.Change(ctx, "notes", Changes{Archived: &archived})
	if err != nil {
		t.Fatal(err)
	}
	css := fileInfo(t, s, old, "css/a.css")

	added, replaced, err := s.PutFile(ctx, "notes", "data/2026-12-30.json", strings.NewReader("{}"))
	if err != nil || replaced {
		t.Fatalf("add: replaced = %v, %v", replaced, err)
	}
	if added.Version() == old.Version() {
		t.Fatal("the version did not change")
	}
	onlyFolder(t, dir, added.folder)
	want := map[string]string{"index.html": "old", "css/a.css": "css", "data/2026-12-30.json": "{}"}
	if got := contents(t, s, "notes"); !maps.Equal(got, want) {
		t.Fatalf("after add: %v", got)
	}
	if !os.SameFile(css, fileInfo(t, s, added, "css/a.css")) {
		t.Fatal("an unchanged file was copied, not linked")
	}

	site, replaced, err := s.PutFile(ctx, "notes", "index.html", strings.NewReader("new"))
	if err != nil || !replaced {
		t.Fatalf("replace: replaced = %v, %v", replaced, err)
	}
	onlyFolder(t, dir, site.folder)
	want["index.html"] = "new"
	if got := contents(t, s, "notes"); !maps.Equal(got, want) {
		t.Fatalf("after replace: %v", got)
	}
	if site.ID != old.ID || site.Kind != Folder || site.Visibility != Public || !site.Archived || site.Name != name || site.Description != description {
		t.Fatalf("settings changed: %+v", site)
	}
}

func TestPutNewFileNeverReplaces(t *testing.T) {
	s, dir := newSites(t)
	ctx := context.Background()
	old, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "old"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutNewFile(ctx, "notes", "index.html", strings.NewReader("new")); !errors.Is(err, ErrFileExists) {
		t.Fatalf("got %v, want ErrFileExists", err)
	}
	onlyFolder(t, dir, old.folder)
	if _, replaced, err := s.PutNewFile(ctx, "notes", "a.txt", strings.NewReader("a")); err != nil || replaced {
		t.Fatalf("new file: replaced = %v, %v", replaced, err)
	}
	if got := contents(t, s, "notes"); !maps.Equal(got, map[string]string{"index.html": "old", "a.txt": "a"}) {
		t.Fatalf("files: %v", got)
	}
}

func TestPutFileRefusalKeepsTheSite(t *testing.T) {
	// The Site has 3 files and 2 folders, 8 bytes in all.
	for name, tc := range map[string]struct {
		file, body string
		limit      func(*Sites)
		want       error // nil: the limit is reached, not exceeded
	}{
		"file at a folder":       {"a", "x", nil, ErrFileConflict},
		"folder at a file":       {"a/b/c.txt/d", "x", nil, ErrFileConflict},
		"shared prefix":          {"a/b/c", "x", nil, nil},
		"dotfile":                {".env", "x", nil, ErrBadFile},
		"staged file name":       {stagedFile, "x", nil, ErrBadFile},
		"parent folder":          {"../x", "x", nil, ErrBadFile},
		"file size":              {"b.txt", "12345", func(s *Sites) { s.MaxUpload = 4 }, ErrUploadTooLarge},
		"exact file size":        {"b.txt", "1234", func(s *Sites) { s.MaxUpload = 4 }, nil},
		"file over Site size":    {"b.txt", "12345678901", func(s *Sites) { s.MaxUnpacked = 10 }, ErrUploadTooLarge},
		"file case":              {"Z.txt", "x", nil, ErrFileConflict},
		"folder case":            {"A/d.txt", "x", nil, ErrFileConflict},
		"subfolder case":         {"a/B/d.txt", "x", nil, ErrFileConflict},
		"file at a folder, case": {"A", "x", nil, ErrFileConflict},
		"folder at a file, case": {"Z.TXT/d", "x", nil, ErrFileConflict},
		"exact case":             {"a/b/c.txt", "x", nil, nil},
		"Site size":              {"b.txt", "123", func(s *Sites) { s.MaxUnpacked = 10 }, ErrSiteFull},
		"exact Site size":        {"b.txt", "12", func(s *Sites) { s.MaxUnpacked = 10 }, nil},
		"replace in a full Site": {"index.html", "xxx", func(s *Sites) { s.MaxUnpacked, s.MaxFiles = 8, 5 }, nil},
		"file count":             {"b.txt", "x", func(s *Sites) { s.MaxFiles = 5 }, ErrSiteFull},
		"new folders count":      {"x/y/b.txt", "x", func(s *Sites) { s.MaxFiles = 7 }, ErrSiteFull},
		"exact file count":       {"x/y/b.txt", "x", func(s *Sites) { s.MaxFiles = 8 }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := newSites(t)
			ctx := context.Background()
			site, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "old"},
				entry{name: "a/b/c.txt", body: "css"}, entry{name: "z.txt", body: "zz"}))
			if err != nil {
				t.Fatal(err)
			}
			if tc.limit != nil {
				tc.limit(s)
			}
			got, _, err := s.PutFile(ctx, "notes", tc.file, strings.NewReader(tc.body))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want == nil {
				site = got
			}
			onlyFolder(t, dir, site.folder)
			if current, _, err := s.Get(ctx, "notes"); err != nil || current.Version() != site.Version() {
				t.Fatalf("version: %q, want %q (%v)", current.Version(), site.Version(), err)
			}
		})
	}
}

func TestPutFileKeepsEmptyFolders(t *testing.T) {
	s, dir := newSites(t)
	ctx := context.Background()
	_, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "old"}, entry{name: "Empty/sub/", typ: tar.TypeDir}))
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string, want error) {
		t.Helper()
		if _, _, err := s.PutFile(ctx, "notes", name, strings.NewReader("x")); !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", name, err, want)
		}
		site, _, err := s.Get(ctx, "notes")
		if err != nil {
			t.Fatal(err)
		}
		onlyFolder(t, dir, site.folder)
		if !fileInfo(t, s, site, "Empty/sub").IsDir() {
			t.Fatalf("%s: the empty folder is not a folder", name)
		}
	}
	for _, name := range []string{"Empty", "empty", "Empty/sub", "empty/a.txt", "Empty/Sub/a.txt"} {
		put(name, ErrFileConflict)
	}
	s.MaxFiles = 3 // index.html, Empty, Empty/sub
	put("a.txt", ErrSiteFull)
	put("index.html", nil)
	s.MaxFiles = 4
	put("a.txt", nil)
	s.MaxFiles = 5
	put("Empty/sub/a.txt", nil) // makes no new folder
}

// A full upload on Linux can already hold names that differ only in case. An
// exact name in such a Site adds no new conflict.
func TestKeptFilesAllowsExactNamesInAMixedCaseSite(t *testing.T) {
	s, _ := newSites(t)
	files := []Entry{{Name: "Notes.txt"}, {Name: "notes.txt"}, {Name: "Data/a.json"}, {Name: "data/b.json"}, {Name: "ΟΣ.txt"}, {Name: "İ.txt"}}
	dirs := []string{"Data", "data"}
	for name, want := range map[string]error{
		"Notes.txt": nil, "notes.txt": nil, "Data/c.json": nil, "data/c.json": nil, "ΟΣ.txt": nil, "İ.txt": nil,
		"NOTES.txt": ErrFileConflict, "DATA/c.json": ErrFileConflict,
		"ος.txt": ErrFileConflict, "οσ.txt": ErrFileConflict, "i\u0307.txt": ErrFileConflict,
	} {
		if _, err := s.keptFiles(files, dirs, Entry{Name: name}); !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", name, err, want)
		}
	}
}

// hookReader runs hook once, before the first read.
type hookReader struct {
	io.Reader
	hook func()
}

func (r *hookReader) Read(p []byte) (int, error) {
	if r.hook != nil {
		r.hook()
		r.hook = nil
	}
	return r.Reader.Read(p)
}

// A slow body must not hold the lock: Delete works while PutFile reads. The
// deleted Site then stays deleted.
func TestDeleteDuringPutFile(t *testing.T) {
	s, dir := newSites(t)
	ctx := context.Background()
	if _, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "old"})); err != nil {
		t.Fatal(err)
	}
	body := &hookReader{Reader: strings.NewReader("x"), hook: func() {
		if err := s.Delete(ctx, "notes"); err != nil {
			t.Error(err)
		}
	}}
	if _, _, err := s.PutFile(ctx, "notes", "a.txt", body); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
	if _, found, err := s.Get(ctx, "notes"); found || err != nil {
		t.Fatalf("the Site came back: %v, %v", found, err)
	}
	onlyFolder(t, dir)
}

func TestCancelBeforeCommitKeepsTheSite(t *testing.T) {
	s, dir := newSites(t)
	old, err := s.Publish(context.Background(), "notes", Folder, tarGz(t, entry{name: "index.html", body: "old"}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := &cancelReader{Reader: strings.NewReader("new"), cancel: cancel}
	if _, _, err := s.PutFile(ctx, "notes", "index.html", body); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
	onlyFolder(t, dir, old.folder)
	if got := contents(t, s, "notes"); got["index.html"] != "old" {
		t.Fatalf("files: %v", got)
	}
}

// A cancel during the database write must not remove the files that the
// record already points to. Now runs just before the write.
func TestCancelDuringCommitKeepsTheNewFiles(t *testing.T) {
	for name, write := range map[string]func(context.Context, *testing.T, *Sites) (Site, error){
		"Publish": func(ctx context.Context, t *testing.T, s *Sites) (Site, error) {
			return s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "new"}))
		},
		"PutFile": func(ctx context.Context, t *testing.T, s *Sites) (Site, error) {
			site, _, err := s.PutFile(ctx, "notes", "index.html", strings.NewReader("new"))
			return site, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := newSites(t)
			if _, err := s.Publish(context.Background(), "notes", Folder, tarGz(t, entry{name: "index.html", body: "old"})); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			now := s.Now
			s.Now = func() time.Time { cancel(); return now() }
			site, err := write(ctx, t, s)
			if err != nil {
				t.Fatal(err)
			}
			onlyFolder(t, dir, site.folder)
			if got := contents(t, s, "notes"); got["index.html"] != "new" {
				t.Fatalf("files: %v", got)
			}
		})
	}
}

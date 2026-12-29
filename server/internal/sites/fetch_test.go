package sites

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestFilesUsesOneVersionWhenTheSiteIsReplaced(t *testing.T) {
	s, _ := newSites(t)
	ctx := context.Background()
	publish := func(extra string) Site {
		site, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "x"}, entry{name: extra, body: "x"}))
		if err != nil {
			t.Fatal(err)
		}
		return site
	}
	publish("old.txt")
	var want Site
	var got []Entry
	tries := 0
	site, err := s.readStable(ctx, "notes", func(site Site) (err error) {
		got, err = s.walk(ctx, site, nil)
		if tries++; tries == 1 {
			want = publish("new.txt")
		}
		return err
	})
	if err != nil || tries != 2 || site.Version() != want.Version() {
		t.Fatalf("tries %d, version %q, want %q: %v", tries, site.Version(), want.Version(), err)
	}
	if len(got) != 2 || got[1].Name != "new.txt" {
		t.Fatalf("files: %+v", got)
	}

	// An error from a version that is gone does not count.
	tries = 0
	_, err = s.readStable(ctx, "notes", func(Site) error {
		if tries++; tries == 1 {
			publish("newer.txt")
			return ErrFileNotFound
		}
		return nil
	})
	if err != nil || tries != 2 {
		t.Fatalf("error during a replace: tries %d, %v", tries, err)
	}

	_, err = s.readStable(ctx, "notes", func(Site) error { publish("again.txt"); return nil })
	if !errors.Is(err, ErrSiteChanged) {
		t.Fatalf("Site that always changes: %v", err)
	}
}

func TestStoppedArchiveHasNoValidEnd(t *testing.T) {
	s, _ := newSites(t)
	ctx := context.Background()
	if _, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "x"}, entry{name: "z.txt", body: "last"})); err != nil {
		t.Fatal(err)
	}
	site, files, err := s.Files(ctx, "notes", nil)
	if err != nil {
		t.Fatal(err)
	}
	last := filepath.Join(s.dir, site.folder, "z.txt")
	for name, breakIt := range map[string]func() error{
		"other size": func() error { return os.WriteFile(last, []byte("la"), 0o644) },
		"missing":    func() error { return os.Remove(last) },
	} {
		if err := breakIt(); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := s.WriteArchive(&buf, site, files); err == nil {
			t.Fatalf("%s: no error", name)
		}
		if gz, err := gzip.NewReader(&buf); err == nil {
			if _, err := io.Copy(io.Discard, gz); err == nil {
				t.Fatalf("%s: the partial archive is a valid gzip", name)
			}
		}
		if err := os.WriteFile(last, []byte("last"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFetchNeverFollowsLinks(t *testing.T) {
	s, dir := newSites(t)
	ctx := context.Background()
	site, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "x"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(s.dir, site.folder, "link.txt")); err != nil {
		t.Skipf("cannot make a symlink: %v", err)
	}
	if _, files, err := s.Files(ctx, "notes", nil); err != nil || len(files) != 1 {
		t.Fatalf("files: %+v, %v", files, err)
	}
	if _, _, _, err := s.OpenFile(ctx, "notes", "link.txt"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("open link: %v", err)
	}
}

// Before the first byte, a caller can still answer with an error.
func TestArchiveOfAReplacedVersionWritesNothing(t *testing.T) {
	s, _ := newSites(t)
	ctx := context.Background()
	publish := func() {
		if _, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "x"})); err != nil {
			t.Fatal(err)
		}
	}
	for name, change := range map[string]func(Site) error{
		"folder is gone": func(Site) error { publish(); return nil },
		"file is gone":   func(site Site) error { return os.Remove(filepath.Join(s.dir, site.folder, "index.html")) },
	} {
		publish()
		site, files, err := s.Files(ctx, "notes", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := change(site); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := s.WriteArchive(&buf, site, files); !errors.Is(err, ErrSiteChanged) || buf.Len() != 0 {
			t.Errorf("%s: %d bytes, %v", name, buf.Len(), err)
		}
	}
}

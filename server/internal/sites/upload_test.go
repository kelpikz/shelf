package sites

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kelpikz/shelf/server/internal/store"
	"github.com/klauspost/compress/zstd"
)

func TestRefusedReplacementKeepsOldFiles(t *testing.T) {
	index := entry{name: "index.html", body: "new"}
	for name, entries := range map[string][]entry{
		"duplicate file":               {index, index},
		"file then directory":          {index, {name: "a", body: "x"}, {name: "a/", typ: tar.TypeDir}},
		"directory then file":          {index, {name: "a/", typ: tar.TypeDir}, {name: "a", body: "x"}},
		"file parent":                  {index, {name: "a", body: "x"}, {name: "a/b", body: "x"}},
		"implicit directory then file": {index, {name: "a/b", body: "x"}, {name: "a", body: "x"}},
		"node modules":                 {index, {name: "js/node_modules/a.js", body: "x"}},
		"control character":            {index, {name: "a\nb", body: "x"}},
		"long component":               {index, {name: strings.Repeat("a", 256), body: "x"}},
		"deep path":                    {index, {name: strings.Repeat("a/", 16) + "b", body: "x"}},
		"long path":                    {index, {name: strings.Repeat(strings.Repeat("a", 250)+"/", 5) + "b", body: "x"}},
		"sparse metadata":              {index, {name: "sparse.txt", pax: map[string]string{"SCHILY.realsize": "0"}}},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := newSites(t)
			old, err := s.Publish(context.Background(), "notes", Folder, tarGz(t, entry{name: "index.html", body: "old"}))
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Publish(context.Background(), "notes", Folder, tarGz(t, entries...))
			if !errors.Is(err, ErrBadUpload) {
				t.Fatalf("got %v, want bad upload", err)
			}
			current, _, err := s.Get(context.Background(), "notes")
			if err != nil || current.Version() != old.Version() {
				t.Fatalf("old Site changed: %v", err)
			}
			f, err := s.Open(current, "index.html")
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(f)
			f.Close()
			if err != nil || string(b) != "old" {
				t.Fatalf("old content = %q: %v", b, err)
			}
			folders, err := os.ReadDir(filepath.Join(dir, "sites"))
			if err != nil || len(folders) != 1 {
				t.Fatalf("staging folder remains: %v, %v", folders, err)
			}
		})
	}
}

type cancelReader struct {
	io.Reader
	cancel context.CancelFunc
}

func (r *cancelReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.cancel()
	return n, err
}

func TestPublishCancellationKeepsOldSite(t *testing.T) {
	s, dir := newSites(t)
	old, err := s.Publish(context.Background(), "notes", File, tarGz(t, entry{name: "a.txt", body: "old"}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	archive := tarGz(t, entry{name: "b.txt", body: strings.Repeat("new", 10000)})
	_, err = s.Publish(ctx, "notes", File, &cancelReader{Reader: bytes.NewReader(archive.Bytes()), cancel: cancel})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
	current, _, _ := s.Get(context.Background(), "notes")
	if current.Version() != old.Version() {
		t.Fatal("cancelled upload replaced the old Site")
	}
	folders, _ := os.ReadDir(filepath.Join(dir, "sites"))
	if len(folders) != 1 {
		t.Fatal("cancelled upload left a folder")
	}
	if _, err := s.Publish(context.Background(), "notes", File, tarGz(t, entry{name: "c.txt", body: "ok"})); err != nil {
		t.Fatalf("slot after cancellation: %v", err)
	}
}

func TestStorageQuotaIncludesOldAndUnusedFolders(t *testing.T) {
	s, dir := newSites(t)
	s.MaxUnpacked = 8
	old, err := s.Publish(context.Background(), "notes", File, tarGz(t, entry{name: "a.txt", body: "12345678"}))
	if err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(dir, "sites", "unused")
	if err := os.Mkdir(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "unused.txt"), []byte("123"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.MaxStorage = 18 // 8 old + 3 unused + 8 reserved does not fit.
	if _, err := s.Publish(context.Background(), "notes", File, mustNotRead{}); !errors.Is(err, ErrStorageFull) {
		t.Fatalf("quota: %v", err)
	}
	current, _, _ := s.Get(context.Background(), "notes")
	if current.Version() != old.Version() {
		t.Fatal("quota refusal changed the Site")
	}
	s.MaxStorage = 19
	if _, err := s.Publish(context.Background(), "notes", File, tarGz(t, entry{name: "b.txt", body: "ok"})); err != nil {
		t.Fatalf("exact quota: %v", err)
	}
}

func TestPublishChecksDiskBeforeReading(t *testing.T) {
	for _, reason := range []string{"free space", "quota", "disk error"} {
		t.Run(reason, func(t *testing.T) {
			s, _ := newSites(t)
			s.freeSpace = func(string) (uint64, error) { return 1 << 40, nil }
			if reason == "free space" {
				s.freeSpace = func(string) (uint64, error) { return 0, nil }
			}
			if reason == "quota" {
				s.MaxStorage = 1
			}
			if reason == "disk error" {
				s.freeSpace = func(string) (uint64, error) { return 0, errors.New("disk unavailable") }
			}
			_, err := s.Publish(context.Background(), "notes", File, mustNotRead{})
			if err == nil {
				t.Fatal("disk check passed")
			}
			if reason != "disk error" && !errors.Is(err, ErrStorageFull) {
				t.Fatalf("got %v, want storage refusal", err)
			}
		})
	}
}

type mustNotRead struct{}

func (mustNotRead) Read([]byte) (int, error) { panic("archive read before disk check") }

type databaseFailureReader struct {
	io.Reader
	fail func()
}

func (r *databaseFailureReader) Read(p []byte) (int, error) {
	if r.fail != nil {
		r.fail()
		r.fail = nil
	}
	return r.Reader.Read(p)
}

func TestFailedSiteInstallKeepsOldFilesAndReleasesSlot(t *testing.T) {
	s, dir := newSites(t)
	ctx := context.Background()
	old, err := s.Publish(ctx, "notes", File, tarGz(t, entry{name: "old.txt", body: "old"}))
	if err != nil {
		t.Fatal(err)
	}
	archive := &databaseFailureReader{
		Reader: tarGz(t, entry{name: "new.txt", body: "new"}),
		fail: func() {
			if err := s.db.Close(); err != nil {
				t.Fatal(err)
			}
		},
	}
	if _, err := s.Publish(ctx, "notes", File, archive); err == nil {
		t.Fatal("upload succeeded after the database closed")
	}
	folders, err := os.ReadDir(filepath.Join(dir, "sites"))
	if err != nil || len(folders) != 1 || folders[0].Name() != old.folder {
		t.Fatalf("failed install changed the folders: %v, %v", folders, err)
	}
	f, err := s.Open(old, "old.txt")
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(content) != "old" {
		t.Fatalf("old content: %q, %v", content, err)
	}
	s.db, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	if _, err := s.Publish(ctx, "notes", File, tarGz(t, entry{name: "retry.txt", body: "ok"})); err != nil {
		t.Fatalf("slot after failed install: %v", err)
	}
}

func tarZst(t *testing.T, entries ...entry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf, zstd.WithEncoderCRC(true))
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: e.typ, Linkname: e.link, PAXRecords: e.pax}
		if e.typ == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func TestPublishArchiveZstdFileAndFolder(t *testing.T) {
	s, _ := newSites(t)
	ctx := context.Background()

	fileSite, err := s.PublishArchive(ctx, "note", File, ArchiveZstd, tarZst(t, entry{name: "hello.txt", body: "hello zstd"}))
	if err != nil {
		t.Fatal(err)
	}
	if fileSite.Kind != File || fileSite.File != "hello.txt" {
		t.Fatalf("file Site: %+v", fileSite)
	}
	f, err := s.Open(fileSite, "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(got) != "hello zstd" {
		t.Fatalf("file content = %q, %v", got, err)
	}

	if err := s.SetVisibility(ctx, "note", Public); err != nil {
		t.Fatal(err)
	}
	folderSite, err := s.PublishArchive(ctx, "note", Folder, ArchiveZstd, tarZst(t,
		entry{name: "css/site.css", body: "body{color:green}"},
		entry{name: "index.html", body: "<h1>zstd</h1>"},
	))
	if err != nil {
		t.Fatal(err)
	}
	if folderSite.Kind != Folder || folderSite.Visibility != Public {
		t.Fatalf("replaced Site: %+v", folderSite)
	}
	f, err = s.Open(folderSite, "css/site.css")
	if err != nil {
		t.Fatal(err)
	}
	got, err = io.ReadAll(f)
	f.Close()
	if err != nil || string(got) != "body{color:green}" {
		t.Fatalf("css content = %q, %v", got, err)
	}
}

func TestPublishArchiveZstdChecksAndLimits(t *testing.T) {
	ctx := context.Background()
	index := entry{name: "index.html", body: "ok"}

	t.Run("unknown format", func(t *testing.T) {
		s, _ := newSites(t)
		if _, err := s.PublishArchive(ctx, "notes", File, ArchiveFormat("lz4"), mustNotRead{}); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("unknown format: got %v", err)
		}
	})

	t.Run("corrupt checksum", func(t *testing.T) {
		s, _ := newSites(t)
		bad := bytes.Clone(tarZst(t, index).Bytes())
		bad[len(bad)-1] ^= 0xff // xxHash32 checksum is in the last 4 bytes
		if _, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, bytes.NewReader(bad)); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("corrupt checksum: got %v", err)
		}
	})

	t.Run("trailing junk", func(t *testing.T) {
		s, _ := newSites(t)
		tail := append(bytes.Clone(tarZst(t, index).Bytes()), bytes.Repeat([]byte{0}, 64)...)
		if _, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, bytes.NewReader(tail)); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("trailing junk: got %v", err)
		}
	})

	t.Run("oversized compressed", func(t *testing.T) {
		s, _ := newSites(t)
		s.MaxUpload = 20
		if _, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t, index)); !errors.Is(err, ErrUploadTooLarge) {
			t.Fatalf("oversized compressed: got %v", err)
		}
	})

	t.Run("oversized unpacked", func(t *testing.T) {
		s, _ := newSites(t)
		s.MaxUnpacked = 16
		big := entry{name: "big.txt", body: strings.Repeat("a", 64)}
		if _, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t, index, big)); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("oversized unpacked: got %v", err)
		}
	})

	t.Run("zstd bomb after tar end", func(t *testing.T) {
		s, _ := newSites(t)
		s.MaxUnpacked, s.MaxFiles = 16, 10
		var buf bytes.Buffer
		zw, err := zstd.NewWriter(&buf, zstd.WithEncoderCRC(true))
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(zw)
		if err := tw.WriteHeader(&tar.Header{Name: "index.html", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := zw.Write(make([]byte, 2<<20)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, &buf); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("zstd bomb: got %v", err)
		}
	})

	t.Run("window above 8 MiB refused", func(t *testing.T) {
		s, _ := newSites(t)
		var buf bytes.Buffer
		// Force a 16 MiB window (above zstdMaxWindow = 8 MiB).
		zw, err := zstd.NewWriter(&buf, zstd.WithWindowSize(16<<20))
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(zw)
		// Write > 8 MiB of zeros so the frame advertises the 16 MiB window.
		body := make([]byte, 9<<20)
		if err := tw.WriteHeader(&tar.Header{Name: "index.html", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, &buf); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("oversized window: got %v", err)
		}
	})

	t.Run("cancellation keeps old site", func(t *testing.T) {
		s, _ := newSites(t)
		old, err := s.PublishArchive(ctx, "notes", File, ArchiveZstd, tarZst(t, entry{name: "old.txt", body: "old"}))
		if err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		archive := tarZst(t, entry{name: "new.txt", body: strings.Repeat("new", 10000)})
		_, err = s.PublishArchive(cctx, "notes", File, ArchiveZstd, &cancelReader{Reader: bytes.NewReader(archive.Bytes()), cancel: cancel})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want cancellation", err)
		}
		current, _, _ := s.Get(ctx, "notes")
		if current.Version() != old.Version() {
			t.Fatal("cancelled zstd upload replaced old Site")
		}
	})
}

package sites

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func deltaTarZst(t *testing.T, baseVersion string, reuse map[string]string, entries ...entry) *bytes.Buffer {
	t.Helper()
	raw, err := json.Marshal(deltaManifest{BaseVersion: baseVersion, Reuse: reuse})
	if err != nil {
		t.Fatal(err)
	}
	all := make([]entry, 0, len(entries)+1)
	all = append(all, entry{name: deltaManifestName, body: string(raw)})
	all = append(all, entries...)
	return tarZst(t, all...)
}

func readSiteFile(t *testing.T, s *Sites, site Site, name string) string {
	t.Helper()
	f, err := s.Open(site, name)
	if err != nil {
		t.Fatalf("open %q: %v", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read %q: %v", name, err)
	}
	return string(b)
}

func TestFileHashesAndBoundedCache(t *testing.T) {
	s, dir := newSites(t)
	ctx := context.Background()

	site, err := s.PublishArchive(ctx, "docs", Folder, ArchiveZstd, tarZst(t,
		entry{name: "index.html", body: "<h1>home</h1>"},
		entry{name: "css/style.css", body: "body{margin:0}"},
		entry{name: "empty.txt", body: ""},
	))
	if err != nil {
		t.Fatal(err)
	}

	hashes, err := s.FileHashes(ctx, site)
	if err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 3 ||
		hashes["index.html"] != sha256Hex("<h1>home</h1>") ||
		hashes["css/style.css"] != sha256Hex("body{margin:0}") ||
		hashes["empty.txt"] != sha256Hex("") {
		t.Fatalf("unexpected hashes: %+v", hashes)
	}

	// No extra metadata files may be created inside the Site folder.
	topEntries, err := os.ReadDir(filepath.Join(dir, "sites", site.folder))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range topEntries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("unexpected hidden file in Site folder: %s", e.Name())
		}
	}

	// Mutating the returned map must not mutate the cache.
	hashes["index.html"] = "mutated"
	cached, err := s.FileHashes(ctx, site)
	if err != nil {
		t.Fatal(err)
	}
	if cached["index.html"] != sha256Hex("<h1>home</h1>") {
		t.Fatalf("cache was mutated: %q", cached["index.html"])
	}

	// Delete must evict the Site version from cache.
	if err := s.Delete(ctx, "docs"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.hashes.get(site.Version()); ok {
		t.Fatal("deleted Site remained in hash cache")
	}

	// Cache must stay bounded at maxHashCacheEntries.
	for i := 0; i < maxHashCacheEntries+25; i++ {
		s.hashes.put(fmt.Sprintf("v-%d", i), map[string]string{"a.txt": "hash"})
	}
	s.hashes.mu.Lock()
	size := len(s.hashes.entries)
	orderLen := len(s.hashes.order)
	s.hashes.mu.Unlock()
	if size != maxHashCacheEntries || orderLen != maxHashCacheEntries {
		t.Fatalf("cache size=%d order=%d, want %d", size, orderLen, maxHashCacheEntries)
	}
	if _, ok := s.hashes.get("v-0"); ok {
		t.Fatal("oldest entry was not evicted")
	}
	if _, ok := s.hashes.get(fmt.Sprintf("v-%d", maxHashCacheEntries+24)); !ok {
		t.Fatal("newest entry missing from cache")
	}
}

func TestPublishDeltaReplacesOneFileAndPreservesState(t *testing.T) {
	s, dir := newSites(t)
	ctx := context.Background()

	old, err := s.PublishArchive(ctx, "blog", Folder, ArchiveZstd, tarZst(t,
		entry{name: "index.html", body: "<h1>v1</h1>"},
		entry{name: "css/style.css", body: "body{color:black}"},
		entry{name: "js/app.js", body: "console.log('v1')"},
		entry{name: "img/photo.png", body: "\x89PNG\r\n\x1a\nfake-png-bytes"},
	))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetVisibility(ctx, "blog", Public); err != nil {
		t.Fatal(err)
	}
	if err := s.SetArchived(ctx, "blog", true); err != nil {
		t.Fatal(err)
	}

	hashes, err := s.FileHashes(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	reuse := map[string]string{
		"css/style.css": hashes["css/style.css"],
		"js/app.js":     hashes["js/app.js"],
		"img/photo.png": hashes["img/photo.png"],
	}
	delta := deltaTarZst(t, old.Version(), reuse, entry{name: "index.html", body: "<h1>v2</h1>"})

	updated, err := s.PublishDelta(ctx, "blog", Folder, delta)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version() == old.Version() {
		t.Fatal("Site version did not change")
	}
	if updated.Visibility != Public || !updated.Archived || updated.Kind != Folder {
		t.Fatalf("state not preserved: %+v", updated)
	}
	if got := readSiteFile(t, s, updated, "index.html"); got != "<h1>v2</h1>" {
		t.Fatalf("index.html = %q", got)
	}
	if got := readSiteFile(t, s, updated, "css/style.css"); got != "body{color:black}" {
		t.Fatalf("css/style.css = %q", got)
	}
	if got := readSiteFile(t, s, updated, "js/app.js"); got != "console.log('v1')" {
		t.Fatalf("js/app.js = %q", got)
	}
	if got := readSiteFile(t, s, updated, "img/photo.png"); got != "\x89PNG\r\n\x1a\nfake-png-bytes" {
		t.Fatalf("img/photo.png = %q", got)
	}

	folders, err := os.ReadDir(filepath.Join(dir, "sites"))
	if err != nil || len(folders) != 1 || folders[0].Name() != updated.folder {
		t.Fatalf("expected only updated folder on disk, got %v (%v)", folders, err)
	}
}

func TestPublishDeltaRenamedAndDuplicatedFiles(t *testing.T) {
	s, _ := newSites(t)
	ctx := context.Background()

	old, err := s.PublishArchive(ctx, "site", Folder, ArchiveZstd, tarZst(t,
		entry{name: "index.html", body: "<h1>v1</h1>"},
		entry{name: "old/asset.js", body: "export const x = 42;"},
	))
	if err != nil {
		t.Fatal(err)
	}
	assetHash := sha256Hex("export const x = 42;")
	delta := deltaTarZst(t, old.Version(), map[string]string{
		"index.html":    sha256Hex("<h1>v1</h1>"),
		"new/bundle.js": assetHash,
		"copy/extra.js": assetHash,
	})
	updated, err := s.PublishDelta(ctx, "site", Folder, delta)
	if err != nil {
		t.Fatal(err)
	}
	if got := readSiteFile(t, s, updated, "new/bundle.js"); got != "export const x = 42;" {
		t.Fatalf("renamed file = %q", got)
	}
	if got := readSiteFile(t, s, updated, "copy/extra.js"); got != "export const x = 42;" {
		t.Fatalf("duplicated file = %q", got)
	}
	if _, err := s.Open(updated, "old/asset.js"); err == nil {
		t.Fatal("removed old path still present")
	}
}

func TestPublishDeltaZeroChangeReupload(t *testing.T) {
	s, _ := newSites(t)
	ctx := context.Background()

	// Folder Site zero-change re-upload.
	oldFolder, err := s.PublishArchive(ctx, "folder", Folder, ArchiveZstd, tarZst(t,
		entry{name: "index.html", body: "<h1>same</h1>"},
		entry{name: "a.css", body: "h1{}"},
	))
	if err != nil {
		t.Fatal(err)
	}
	hashes, err := s.FileHashes(ctx, oldFolder)
	if err != nil {
		t.Fatal(err)
	}
	newFolder, err := s.PublishDelta(ctx, "folder", Folder, deltaTarZst(t, oldFolder.Version(), hashes))
	if err != nil {
		t.Fatal(err)
	}
	if newFolder.Version() == oldFolder.Version() {
		t.Fatal("folder version did not rotate")
	}
	if got := readSiteFile(t, s, newFolder, "index.html"); got != "<h1>same</h1>" {
		t.Fatalf("folder index.html = %q", got)
	}

	// Single-file Site rename with zero new bytes.
	oldFile, err := s.PublishArchive(ctx, "onefile", File, ArchiveZstd, tarZst(t,
		entry{name: "v1.txt", body: "identical bytes"},
	))
	if err != nil {
		t.Fatal(err)
	}
	newFile, err := s.PublishDelta(ctx, "onefile", File, deltaTarZst(t, oldFile.Version(), map[string]string{
		"v2.txt": sha256Hex("identical bytes"),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if newFile.Kind != File || newFile.File != "v2.txt" {
		t.Fatalf("single-file Site = %+v", newFile)
	}
	if got := readSiteFile(t, s, newFile, "v2.txt"); got != "identical bytes" {
		t.Fatalf("single-file content = %q", got)
	}
}

func TestPublishDeltaBaseMismatchCases(t *testing.T) {
	ctx := context.Background()

	t.Run("missing site", func(t *testing.T) {
		s, _ := newSites(t)
		delta := deltaTarZst(t, "nonexistent-v1", map[string]string{"index.html": sha256Hex("x")})
		if _, err := s.PublishDelta(ctx, "notes", Folder, delta); !errors.Is(err, ErrBaseMismatch) {
			t.Fatalf("got %v, want ErrBaseMismatch", err)
		}
	})

	t.Run("stale base version", func(t *testing.T) {
		s, dir := newSites(t)
		v1, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t, entry{name: "index.html", body: "v1"}))
		if err != nil {
			t.Fatal(err)
		}
		v2, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t, entry{name: "index.html", body: "v2"}))
		if err != nil {
			t.Fatal(err)
		}
		delta := deltaTarZst(t, v1.Version(), map[string]string{"index.html": sha256Hex("v1")})
		if _, err := s.PublishDelta(ctx, "notes", Folder, delta); !errors.Is(err, ErrBaseMismatch) {
			t.Fatalf("got %v, want ErrBaseMismatch", err)
		}
		cur, _, _ := s.Get(ctx, "notes")
		if cur.Version() != v2.Version() {
			t.Fatal("stale delta modified live Site")
		}
		folders, _ := os.ReadDir(filepath.Join(dir, "sites"))
		if len(folders) != 1 {
			t.Fatalf("leftover folders: %v", folders)
		}
	})

	t.Run("unknown hash in reuse", func(t *testing.T) {
		s, _ := newSites(t)
		v1, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t, entry{name: "index.html", body: "v1"}))
		if err != nil {
			t.Fatal(err)
		}
		delta := deltaTarZst(t, v1.Version(), map[string]string{"index.html": sha256Hex("not-present")})
		if _, err := s.PublishDelta(ctx, "notes", Folder, delta); !errors.Is(err, ErrBaseMismatch) {
			t.Fatalf("got %v, want ErrBaseMismatch", err)
		}
	})

	t.Run("tampered file fails sha256 check during copy", func(t *testing.T) {
		s, dir := newSites(t)
		v1, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t, entry{name: "index.html", body: "v1"}))
		if err != nil {
			t.Fatal(err)
		}
		// Prime hash cache first, then corrupt file on disk.
		hashes, err := s.FileHashes(ctx, v1)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sites", v1.folder, "index.html"), []byte("tampered"), 0o644); err != nil {
			t.Fatal(err)
		}
		delta := deltaTarZst(t, v1.Version(), hashes)
		if _, err := s.PublishDelta(ctx, "notes", Folder, delta); !errors.Is(err, ErrBaseMismatch) {
			t.Fatalf("got %v, want ErrBaseMismatch", err)
		}
		if _, ok := s.hashes.get(v1.Version()); ok {
			t.Fatal("hash cache was not evicted after hash mismatch")
		}
	})
}

func TestPublishDeltaLimitsAndValidation(t *testing.T) {
	ctx := context.Background()

	t.Run("max unpacked counts reused plus new bytes", func(t *testing.T) {
		s, _ := newSites(t)
		s.MaxUnpacked = 30
		old, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t,
			entry{name: "index.html", body: "1234567890"}, // 10 bytes
			entry{name: "a.txt", body: "abcdefghij"},      // 10 bytes
		))
		if err != nil {
			t.Fatal(err)
		}
		// 10 reused + 21 new = 31 > 30
		delta := deltaTarZst(t, old.Version(),
			map[string]string{"a.txt": sha256Hex("abcdefghij")},
			entry{name: "index.html", body: strings.Repeat("x", 21)},
		)
		if _, err := s.PublishDelta(ctx, "notes", Folder, delta); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("got %v, want ErrBadUpload", err)
		}
		// Reuse amplification: 4 copies of 10-byte file = 40 > 30
		amp := deltaTarZst(t, old.Version(), map[string]string{
			"index.html": sha256Hex("1234567890"),
			"c1.txt":     sha256Hex("abcdefghij"),
			"c2.txt":     sha256Hex("abcdefghij"),
			"c3.txt":     sha256Hex("abcdefghij"),
		})
		if _, err := s.PublishDelta(ctx, "notes", Folder, amp); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("reuse amplification: got %v, want ErrBadUpload", err)
		}
	})

	t.Run("max files counts reused plus new plus dirs", func(t *testing.T) {
		s, _ := newSites(t)
		s.MaxFiles = 3
		old, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t,
			entry{name: "index.html", body: "hi"},
			entry{name: "a.txt", body: "a"},
		))
		if err != nil {
			t.Fatal(err)
		}
		// index.html (1) + sub/b.txt (1) + sub dir (1) + a.txt (1) = 4 > 3
		delta := deltaTarZst(t, old.Version(),
			map[string]string{"a.txt": sha256Hex("a")},
			entry{name: "index.html", body: "new"},
			entry{name: "sub/b.txt", body: "b"},
		)
		if _, err := s.PublishDelta(ctx, "notes", Folder, delta); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("got %v, want ErrBadUpload", err)
		}
	})

	t.Run("bad names and conflicts refused as bad upload", func(t *testing.T) {
		s, _ := newSites(t)
		old, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t,
			entry{name: "index.html", body: "hi"},
			entry{name: "a.txt", body: "a"},
		))
		if err != nil {
			t.Fatal(err)
		}
		hIndex := sha256Hex("hi")
		hA := sha256Hex("a")

		cases := map[string]*bytes.Buffer{
			"traversal in reuse": deltaTarZst(t, old.Version(), map[string]string{"../evil.txt": hA}, entry{name: "index.html", body: "hi"}),
			"dotfile in reuse":   deltaTarZst(t, old.Version(), map[string]string{".env": hA}, entry{name: "index.html", body: "hi"}),
			"node_modules reuse": deltaTarZst(t, old.Version(), map[string]string{"node_modules/a.js": hA}, entry{name: "index.html", body: "hi"}),
			"dup reuse and tar":  deltaTarZst(t, old.Version(), map[string]string{"a.txt": hA}, entry{name: "index.html", body: "hi"}, entry{name: "a.txt", body: "b"}),
			"file vs dir":        deltaTarZst(t, old.Version(), map[string]string{"a": hA}, entry{name: "index.html", body: "hi"}, entry{name: "a/", typ: tar.TypeDir}),
			"dir vs file":        deltaTarZst(t, old.Version(), map[string]string{"a/b.txt": hA}, entry{name: "index.html", body: "hi"}, entry{name: "a", body: "x"}),
			"missing index.html": deltaTarZst(t, old.Version(), map[string]string{"a.txt": hA}, entry{name: "b.txt", body: "b"}),
			"second manifest":    deltaTarZst(t, old.Version(), map[string]string{"index.html": hIndex}, entry{name: deltaManifestName, body: "{}"}),
			"missing manifest":   tarZst(t, entry{name: "index.html", body: "hi"}),
			"unknown json field": tarZst(t, entry{name: deltaManifestName, body: `{"base_version":"` + old.Version() + `","reuse":{},"extra":1}`}, entry{name: "index.html", body: "hi"}),
			"empty base_version": tarZst(t, entry{name: deltaManifestName, body: `{"base_version":"","reuse":{}}`}, entry{name: "index.html", body: "hi"}),
		}
		for name, buf := range cases {
			t.Run(name, func(t *testing.T) {
				if _, err := s.PublishDelta(ctx, "notes", Folder, buf); !errors.Is(err, ErrBadUpload) {
					t.Fatalf("%s: got %v, want ErrBadUpload", name, err)
				}
			})
		}

		// File kind cannot contain a folder or >1 file.
		if _, err := s.PublishDelta(ctx, "notes", File, deltaTarZst(t, old.Version(), map[string]string{"sub/a.txt": hA})); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("file kind with folder: got %v", err)
		}
		if _, err := s.PublishDelta(ctx, "notes", File, deltaTarZst(t, old.Version(), map[string]string{"a.txt": hA}, entry{name: "b.txt", body: "b"})); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("file kind with two files: got %v", err)
		}
	})

	t.Run("corrupt zstd and trailing bomb keep old site intact", func(t *testing.T) {
		s, dir := newSites(t)
		old, err := s.PublishArchive(ctx, "notes", Folder, ArchiveZstd, tarZst(t,
			entry{name: "index.html", body: "old"},
			entry{name: "a.txt", body: "a"},
		))
		if err != nil {
			t.Fatal(err)
		}
		bad := bytes.Clone(deltaTarZst(t, old.Version(), map[string]string{"a.txt": sha256Hex("a")}, entry{name: "index.html", body: "new"}).Bytes())
		bad[len(bad)-1] ^= 0xff
		if _, err := s.PublishDelta(ctx, "notes", Folder, bytes.NewReader(bad)); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("corrupt checksum: got %v, want ErrBadUpload", err)
		}

		// Zstd bomb after tar end.
		s.MaxUnpacked, s.MaxFiles = 64, 10
		var bomb bytes.Buffer
		zw, err := zstd.NewWriter(&bomb, zstd.WithEncoderCRC(true))
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(zw)
		m, _ := json.Marshal(deltaManifest{BaseVersion: old.Version(), Reuse: map[string]string{"a.txt": sha256Hex("a")}})
		if err := tw.WriteHeader(&tar.Header{Name: deltaManifestName, Mode: 0o644, Size: int64(len(m)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(m); err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: "index.html", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte("new")); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := zw.Write(make([]byte, 256<<10)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PublishDelta(ctx, "notes", Folder, &bomb); !errors.Is(err, ErrBadUpload) {
			t.Fatalf("trailing zstd bomb: got %v, want ErrBadUpload", err)
		}

		cur, _, _ := s.Get(ctx, "notes")
		if cur.Version() != old.Version() {
			t.Fatal("failed delta upload changed live Site")
		}
		if got := readSiteFile(t, s, cur, "index.html"); got != "old" {
			t.Fatalf("old index.html changed to %q", got)
		}
		folders, _ := os.ReadDir(filepath.Join(dir, "sites"))
		if len(folders) != 1 {
			t.Fatalf("leftover staging folders: %v", folders)
		}
	})
}

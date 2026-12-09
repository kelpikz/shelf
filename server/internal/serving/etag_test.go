package serving

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
)

func writeTempFile(t *testing.T, dir, name, body string) *os.File {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestETagCacheContentHashAndRewind(t *testing.T) {
	dir := t.TempDir()
	c := newETagCache(16)

	f1 := writeTempFile(t, dir, "a1.css", "body{color:red}")
	f2 := writeTempFile(t, dir, "a2.css", "body{color:red}")
	f3 := writeTempFile(t, dir, "b.css", "body{color:blue}")

	e1, err := c.get("v1", "style.css", f1)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^"[0-9a-f]{32}"$`).MatchString(e1) {
		t.Fatalf("bad ETag format: %q", e1)
	}
	// File must be rewound to offset 0 after hashing.
	data, err := io.ReadAll(f1)
	if err != nil || string(data) != "body{color:red}" {
		t.Fatalf("file was not rewound: err=%v data=%q", err, data)
	}

	// Same content under a new site version produces the exact same ETag.
	e2, err := c.get("v2", "style.css", f2)
	if err != nil {
		t.Fatal(err)
	}
	if e2 != e1 {
		t.Errorf("unchanged content across versions: %q != %q", e2, e1)
	}

	// Changed content produces a different ETag.
	e3, err := c.get("v2", "other.css", f3)
	if err != nil {
		t.Fatal(err)
	}
	if e3 == e1 {
		t.Errorf("different content produced same ETag: %q", e3)
	}

	// Cache hit does not read the file handle.
	fHit := writeTempFile(t, dir, "hit.css", "ignored-on-cache-hit")
	eHit, err := c.get("v1", "style.css", fHit)
	if err != nil || eHit != e1 {
		t.Fatalf("cache hit: got %q err=%v, want %q", eHit, err, e1)
	}
	off, _ := fHit.Seek(0, io.SeekCurrent)
	if off != 0 {
		t.Errorf("cache hit moved file offset to %d", off)
	}
}

func TestETagCacheLRUEvictionAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	c := newETagCache(2)

	f1 := writeTempFile(t, dir, "1", "one")
	f2 := writeTempFile(t, dir, "2", "two")
	f3 := writeTempFile(t, dir, "3", "three")

	if _, err := c.get("v1", "1", f1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.get("v1", "2", f2); err != nil {
		t.Fatal(err)
	}
	// Touch key "1" so "2" becomes the LRU entry.
	if _, err := c.get("v1", "1", f1); err != nil {
		t.Fatal(err)
	}
	// Insert "3": should evict "2", keeping "1" and "3".
	if _, err := c.get("v1", "3", f3); err != nil {
		t.Fatal(err)
	}

	c.mu.Lock()
	_, has1 := c.items["v1\x001"]
	_, has2 := c.items["v1\x002"]
	_, has3 := c.items["v1\x003"]
	n := len(c.items)
	c.mu.Unlock()
	if n != 2 || !has1 || has2 || !has3 {
		t.Fatalf("LRU state wrong: len=%d has1=%v has2=%v has3=%v", n, has1, has2, has3)
	}

	// Concurrent reads and writes must not race.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for range 50 {
				f, err := os.Open(filepath.Join(dir, "1"))
				if err != nil {
					t.Error(err)
					return
				}
				_, err = c.get("v-concurrent", string(rune('a'+id%4)), f)
				f.Close()
				if err != nil {
					t.Error(err)
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

package server

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelpikz/shelf/server/internal/sites"
)

// setNews makes the Site news Public with its own name and description.
func (ts *testServer) setNews(t *testing.T) sites.Site {
	t.Helper()
	name, description, public := "Daily news", "One file a day", sites.Public
	site, err := ts.sites.Change(context.Background(), "news", sites.Changes{Name: &name, Description: &description, Visibility: &public})
	if err != nil {
		t.Fatal(err)
	}
	return site
}

// checkNews checks that Visitors get these files (name to content), and that
// the settings of the Site are still the ones in before.
func (ts *testServer) checkNews(t *testing.T, before sites.Site, files map[string]string) {
	t.Helper()
	now, found, err := ts.sites.Get(context.Background(), "news")
	if err != nil || !found || now.ID != before.ID || now.Kind != before.Kind || now.Visibility != before.Visibility ||
		now.Archived != before.Archived || now.Name != before.Name || now.Description != before.Description {
		t.Errorf("settings: %+v %v\nwant: %+v", now, err, before)
	}
	for name, want := range files {
		resp := ts.get(filesURL + "/news/" + strings.TrimSuffix(name, "index.html"))
		if got := body(resp); resp.StatusCode != 200 || got != want || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q %v, want %q", name, resp.StatusCode, got, resp.Header, want)
		}
	}
}

func TestRustCLIPut(t *testing.T) {
	binary := os.Getenv("SHELF_CLI_TEST_BIN")
	if binary == "" {
		t.Skip("set SHELF_CLI_TEST_BIN")
	}
	ts := newServer(t)
	key := ts.apiKey(t, "put")
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Host = "files-admin.example.com"; ts.h.ServeHTTP(w, r) }))
	defer fixture.Close()
	dir := t.TempDir()
	run := func(args ...string) (string, bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...) // no stdin, so not interactive
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "SHELF_URL="+fixture.URL, "SHELF_KEY="+key, "NO_COLOR=1", "NO_PROXY=*", "no_proxy=*", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=")
		out, err := cmd.CombinedOutput()
		return string(out), err == nil
	}
	ok := func(want string, args ...string) {
		t.Helper()
		if out, ok := run(args...); !ok || !strings.Contains(out, want) {
			t.Fatalf("%q: worked: %v, output: %s\nwant: %s", args, ok, out, want)
		}
	}
	version := func(path string) string {
		t.Helper()
		site, _, err := ts.sites.Get(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		return site.Version()
	}
	// refused is a command that must fail with this text and change no Site.
	refused := func(want string, args ...string) {
		t.Helper()
		news, one := version("news"), version("one")
		if out, ok := run(args...); ok || !strings.Contains(out, want) || strings.Contains(out, "panicked") {
			t.Errorf("%q: worked: %v, output: %s\nwant: %s", args, ok, out, want)
		}
		if version("news") != news || version("one") != one {
			t.Errorf("%q: the refused file changed a Site", args)
		}
	}

	const index, day1, day2, photo = "<h1>héllo</h1>", "{\"day\":1}\r\n", `{"day":2}`, "\x89PNG\x00\xff\r\n"
	writeTree(t, dir, map[string]string{
		"news/index.html": index, "today.json": day1, "changed.json": day2, "photo.png": photo, "one.txt": "one",
	})
	ok("Uploaded", "upload", "news", "news", "--yes")
	ok("Uploaded", "upload", "one.txt", "one", "--yes")
	before := ts.setNews(t)

	ok("Created "+filesURL+"/news/data/2026-12-31.json", "put", "today.json", "news/data/2026-12-31.json")
	ok("Created "+filesURL+"/news/data/photo.png", "put", "photo.png", "news/data/")
	want := map[string]string{"index.html": index, "data/2026-12-31.json": day1, "data/photo.png": photo}
	ts.checkNews(t, before, want)

	refused("news/data/2026-12-31.json already exists. Add --yes", "put", "changed.json", "news/data/2026-12-31.json")
	ts.checkNews(t, before, want)
	ok("Replaced "+filesURL+"/news/data/2026-12-31.json", "put", "changed.json", "news/data/2026-12-31.json", "--yes")
	want["data/2026-12-31.json"] = day2
	ts.checkNews(t, before, want)

	refused("This Site is one file.", "put", "today.json", "one/today.json", "--yes")
	refused("No Site at this path.", "put", "today.json", "missing/today.json", "--yes")
	refused("cannot share the same path", "put", "today.json", "news/data", "--yes")

	// The CLI and the server must agree on the escapes in a URL. The CLI prints
	// a link, and the link must open the file.
	const odd = "data/100%25 é+&#1.json"
	out, worked := run("put", "today.json", "news/"+odd, "--yes")
	_, link, _ := strings.Cut(out, "Created ")
	link, _, _ = strings.Cut(link, "\n")
	if !worked || link == "" {
		t.Fatalf("odd name: %s", out)
	}
	if resp := ts.get(strings.TrimSpace(link)); resp.StatusCode != 200 || body(resp) != day1 {
		t.Errorf("link %q: %d", link, resp.StatusCode)
	}
	want[odd] = day1

	ok("", "fetch", "news", "copy")
	if got := readTree(t, filepath.Join(dir, "copy")); !maps.Equal(got, want) {
		t.Errorf("fetch: %q\nwant:  %q", got, want)
	}
}

package server

import (
	"context"
	"io/fs"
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

// writeTree writes files (name to content) in dir. A name that ends with "/"
// makes an empty folder.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// readTree is the reverse of writeTree. It also finds staging files that
// the CLI left behind.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if d.IsDir() {
			inside, err := os.ReadDir(p)
			if len(inside) == 0 {
				files[name+"/"] = ""
			}
			return err
		}
		b, err := os.ReadFile(p)
		files[name] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestRustCLIFetch(t *testing.T) {
	binary := os.Getenv("SHELF_CLI_TEST_BIN")
	if binary == "" {
		t.Skip("set SHELF_CLI_TEST_BIN")
	}
	ts := newServer(t)
	key := ts.apiKey(t, "fetch")
	const index, css, deep, notes = "<h1>héllo</h1>", "h1 {color: green}\r\n", "deep\x00\xff", "one file\n"
	site := map[string]string{"index.html": index, "css/a.css": css, "docs/x/y.txt": deep}
	ts.publish(t, "site", site)
	ts.publish(t, "one", map[string]string{"notes.txt": notes})
	ts.publish(t, "hidden", site)
	ts.publish(t, "old", site)
	ctx := context.Background()
	if err := ts.sites.SetVisibility(ctx, "site", sites.Public); err != nil {
		t.Fatal(err)
	}
	if err := ts.sites.SetArchived(ctx, "old", true); err != nil {
		t.Fatal(err)
	}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Host = "files-admin.example.com"; ts.h.ServeHTTP(w, r) }))
	defer fixture.Close()
	run := func(t *testing.T, dir string, args ...string) (string, bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "SHELF_URL="+fixture.URL, "SHELF_KEY="+key, "NO_COLOR=1", "NO_PROXY=*", "no_proxy=*", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=")
		out, err := cmd.CombinedOutput()
		return string(out), err == nil
	}
	under := func(dir string) map[string]string {
		files := map[string]string{}
		for name, content := range site {
			files[dir+"/"+name] = content
		}
		return files
	}
	kept := map[string]string{"site/keep.txt": "mine", "site/index.html": "stale"}

	for _, tc := range []struct {
		name   string
		args   string
		before map[string]string
		after  map[string]string // all the files after the command
		fails  string            // text of the error; "" if the command must work
	}{
		{name: "folder Site", args: "site", after: under("site")},
		{name: "subfolder", args: "site/docs", after: map[string]string{"docs/x/y.txt": deep}},
		{name: "deep subfolder", args: "site/docs/x", after: map[string]string{"x/y.txt": deep}},
		{name: "one file of a folder", args: "site/docs/x/y.txt", after: map[string]string{"y.txt": deep}},
		{name: "folder destination", args: "site out", after: under("out")},
		{name: "file destination", args: "site/index.html copy.html", after: map[string]string{"copy.html": index}},
		{name: "one-file Site", args: "one", after: map[string]string{"notes.txt": notes}},
		{name: "Private Site", args: "hidden", after: under("hidden")},
		{name: "Archived Site", args: "old", after: under("old")},
		{name: "file of an Archived Site", args: "old/css/a.css", after: map[string]string{"a.css": css}},

		{name: "empty folder is there", args: "site", before: map[string]string{"site/": ""}, after: under("site")},
		{name: "folder is not empty", args: "site", before: kept, after: kept, fails: "--force"},
		{name: "file is there", args: "one", before: map[string]string{"notes.txt": "mine"},
			after: map[string]string{"notes.txt": "mine"}, fails: "--force"},
		{name: "file of a folder is there", args: "site/index.html", before: map[string]string{"index.html": "mine"},
			after: map[string]string{"index.html": "mine"}, fails: "--force"},
		{name: "force keeps other files", args: "site dest --force",
			before: map[string]string{"dest/keep.txt": "mine", "dest/index.html": "stale"},
			after:  map[string]string{"dest/keep.txt": "mine", "dest/index.html": index, "dest/css/a.css": css, "dest/docs/x/y.txt": deep}},
		{name: "force replaces a file", args: "one --force", before: map[string]string{"notes.txt": "mine"},
			after: map[string]string{"notes.txt": notes}},

		{name: "missing Site", args: "missing", fails: "No Site at this path."},
		{name: "missing file", args: "site/nope", fails: "File not found."},
		{name: "other file of a one-file Site", args: "one/nope", fails: "File not found."},
		{name: "parent folder", args: "site/../x", fails: "Use a file or folder name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The command runs one level down, so a file outside of its folder shows too.
			top := t.TempDir()
			work := filepath.Join(top, "work")
			writeTree(t, top, map[string]string{"work/": ""})
			writeTree(t, work, tc.before)
			out, ok := run(t, work, append([]string{"fetch"}, strings.Fields(tc.args)...)...)
			if ok != (tc.fails == "") || !strings.Contains(out, tc.fails) || strings.Contains(out, "panicked") {
				t.Errorf("worked: %v, output: %s", ok, out)
			}
			if got := readTree(t, work); !maps.Equal(got, tc.after) {
				t.Errorf("files: %q\nwant:  %q", got, tc.after)
			}
			if inside, err := os.ReadDir(top); err != nil || len(inside) != 1 {
				t.Errorf("files outside the folder: %v %v", inside, err)
			}
		})
	}

	const all = "19 bytes  css/a.css|6 bytes  docs/x/y.txt|15 bytes  index.html|3 files"
	for args, want := range map[string]string{
		"site":      all,
		"hidden":    all,
		"old":       all,
		"site/docs": "6 bytes  docs/x/y.txt|1 file",
		"one":       "9 bytes  notes.txt|1 file",
	} {
		t.Run("files "+args, func(t *testing.T) {
			dir := t.TempDir()
			out, ok := run(t, dir, "files", args)
			var lines []string
			for line := range strings.Lines(out) {
				lines = append(lines, strings.TrimSpace(line))
			}
			if got := strings.Join(lines, "|"); !ok || got != want {
				t.Errorf("worked: %v, got %q, want %q", ok, got, want)
			}
			if got := readTree(t, dir); len(got) != 0 {
				t.Errorf("the list wrote files: %q", got)
			}
		})
	}
	for args, want := range map[string]string{"missing": "No Site at this path.", "site/nope": "Folder not found.", "one/docs": "It has no folders."} {
		if out, ok := run(t, t.TempDir(), "files", args); ok || !strings.Contains(out, want) {
			t.Errorf("files %s: worked: %v, output: %s", args, ok, out)
		}
	}
}

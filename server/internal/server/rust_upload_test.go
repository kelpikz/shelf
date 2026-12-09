package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kelpikz/shelf/server/internal/sites"
)

// Build the CLI first, then set SHELF_CLI_TEST_BIN to its absolute path.
// This checks the real Rust archive and JSON client against the Go API.
func TestRustCLIUpload(t *testing.T) {
	binary := os.Getenv("SHELF_CLI_TEST_BIN")
	if binary == "" {
		t.Skip("set SHELF_CLI_TEST_BIN to the built shelf binary")
	}
	ts := newServer(t)
	key := ts.apiKey(t, "Rust upload test")
	var mu sync.Mutex
	var uploadContentTypes []string
	var acceptEncodings []string
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		acceptEncodings = append(acceptEncodings, r.Header.Get("Accept-Encoding"))
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/sites/") {
			uploadContentTypes = append(uploadContentTypes, r.Header.Get("Content-Type"))
		}
		mu.Unlock()
		r.Host = "files-admin.example.com"
		ts.h.ServeHTTP(w, r)
	}))
	defer fixture.Close()
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(file, []byte("Rust file"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(source string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "upload", source, "rust-upload", "--yes")
		cmd.Env = append(os.Environ(), "SHELF_URL="+fixture.URL, "SHELF_KEY="+key,
			"NO_COLOR=1", "NO_PROXY=*", "no_proxy=*", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Rust CLI: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "Uploaded "+filesURL+"/rust-upload") {
			t.Fatalf("missing success: %s", out)
		}
	}
	run(file)
	first, found, err := ts.sites.Get(context.Background(), "rust-upload")
	if err != nil || !found || first.Kind != sites.File || first.Visibility != sites.Private {
		t.Fatalf("new Site: %+v %v", first, err)
	}
	f, err := ts.sites.Open(first, "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := ts.sites.SetVisibility(context.Background(), "rust-upload", sites.Public); err != nil {
		t.Fatal(err)
	}
	if err := ts.sites.SetArchived(context.Background(), "rust-upload", true); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "folder")
	if err := os.MkdirAll(filepath.Join(folder, "css"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "index.html"), []byte("<link href='css/site.css' rel='stylesheet'><h1>Rust folder</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "css", "site.css"), []byte("h1 {color: green}"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(folder)
	current, _, err := ts.sites.Get(context.Background(), "rust-upload")
	if err != nil || current.Kind != sites.Folder || current.Visibility != sites.Public || !current.Archived {
		t.Fatalf("replacement: %+v %v", current, err)
	}
	if current.Version() == first.Version() {
		t.Fatal("archive was not replaced")
	}
	if f, err := ts.sites.Open(current, "notes.txt"); err == nil {
		f.Close()
		t.Fatal("old file remains")
	}
	if err := ts.sites.SetArchived(context.Background(), "rust-upload", false); err != nil {
		t.Fatal(err)
	}
	if got := body(ts.get(filesURL + "/rust-upload/css/site.css")); got != "h1 {color: green}" {
		t.Fatalf("folder asset: %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(uploadContentTypes) != 2 || uploadContentTypes[0] != "application/zstd" || uploadContentTypes[1] != "application/zstd" {
		t.Fatalf("expected Rust CLI to negotiate application/zstd uploads, got %v", uploadContentTypes)
	}
	for _, ae := range acceptEncodings {
		if !strings.Contains(ae, "zstd") || !strings.Contains(ae, "br") || !strings.Contains(ae, "gzip") {
			t.Fatalf("expected Accept-Encoding to include zstd, br, gzip; got %q", ae)
		}
	}
}

type uploadCapture struct {
	contentType string
	bodyBytes   int64
}

type countingReadCloser struct {
	io.ReadCloser
	n int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n += int64(n)
	return n, err
}

func TestRustCLIDeltaUpload(t *testing.T) {
	binary := os.Getenv("SHELF_CLI_TEST_BIN")
	if binary == "" {
		t.Skip("set SHELF_CLI_TEST_BIN to the built shelf binary")
	}
	ts := newServer(t)
	key := ts.apiKey(t, "Rust delta test")

	var mu sync.Mutex
	var uploads []uploadCapture
	var injectConcurrentChange bool

	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "files-admin.example.com"
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/sites/") {
			mu.Lock()
			doInject := injectConcurrentChange && r.Header.Get("Content-Type") == "application/vnd.shelf.delta+zstd"
			if doInject {
				injectConcurrentChange = false
			}
			mu.Unlock()
			if doInject {
				// Simulate another upload replacing the Site between check and delta PUT.
				ts.publish(t, "rust-delta", map[string]string{"index.html": "<h1>concurrent</h1>"})
			}
			counter := &countingReadCloser{ReadCloser: r.Body}
			r.Body = counter
			ts.h.ServeHTTP(w, r)
			mu.Lock()
			uploads = append(uploads, uploadCapture{
				contentType: r.Header.Get("Content-Type"),
				bodyBytes:   counter.n,
			})
			mu.Unlock()
			return
		}
		ts.h.ServeHTTP(w, r)
	}))
	defer fixture.Close()

	dir := t.TempDir()
	for _, sub := range []string{"about", "css", "js", "data", "img"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var indexBuf strings.Builder
	indexBuf.WriteString("<!doctype html><html><head><link rel=\"stylesheet\" href=\"css/style.css\"></head><body><p id=\"lead\">Version 1 intro paragraph.</p>")
	for i := 0; i < 180; i++ {
		fmt.Fprintf(&indexBuf, "<article id=\"post-%d\"><h2>Note %d: Static hosting with shelf</h2><p>Each Site keeps its files under one clean path and serves HTML, CSS, JS, JSON, and SVG directly.</p></article>\n", i, i)
	}
	indexBuf.WriteString("<script src=\"js/app.js\"></script></body></html>")

	var aboutBuf strings.Builder
	aboutBuf.WriteString("<!doctype html><html><head><link rel=\"stylesheet\" href=\"../css/style.css\"></head><body>")
	for i := 0; i < 120; i++ {
		fmt.Fprintf(&aboutBuf, "<section id=\"sec-%d\"><h2>Detail %d</h2><p>Personal static Sites hosted cleanly.</p></section>\n", i, i)
	}
	aboutBuf.WriteString("</body></html>")

	var cssBuf strings.Builder
	for i := 0; i < 220; i++ {
		fmt.Fprintf(&cssBuf, ".card-%d { display: flex; gap: 1rem; padding: 1.25rem; border: 1px solid #d4d4d8; border-radius: 8px; background: #ffffff; color: #18181b; }\n", i)
	}

	var jsBuf strings.Builder
	for i := 0; i < 320; i++ {
		fmt.Fprintf(&jsBuf, "export function renderCard%d(root, item) { const el = document.createElement('section'); el.className = 'card-%d'; el.textContent = item.title; root.appendChild(el); }\n", i, i)
	}

	var jsonBuf strings.Builder
	jsonBuf.WriteString("[\n")
	for i := 0; i < 260; i++ {
		if i > 0 {
			jsonBuf.WriteString(",\n")
		}
		fmt.Fprintf(&jsonBuf, `  {"id":%d,"slug":"note-%d","title":"Static Site Note %d","visibility":"public"}`, i, i, i)
	}
	jsonBuf.WriteString("\n]\n")

	var svgBuf strings.Builder
	svgBuf.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 800 600">` + "\n")
	for i := 0; i < 160; i++ {
		fmt.Fprintf(&svgBuf, `  <rect x="%d" y="%d" width="24" height="18" rx="3" fill="#2563eb"/>`+"\n", (i*19)%760, (i*23)%560)
	}
	svgBuf.WriteString("</svg>\n")

	png := make([]byte, 0, 25_000)
	png = append(png, 0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a)
	var state uint64 = 0x9e3779b97f4a7c15
	for len(png) < 25_000 {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		png = append(png, byte(state), byte(state>>8), byte(state>>16), byte(state>>24),
			byte(state>>32), byte(state>>40), byte(state>>48), byte(state>>56))
	}
	png = png[:25_000]

	files := map[string][]byte{
		"index.html":       []byte(indexBuf.String()),
		"about/index.html": []byte(aboutBuf.String()),
		"css/style.css":    []byte(cssBuf.String()),
		"js/app.js":        []byte(jsBuf.String()),
		"data/posts.json":  []byte(jsonBuf.String()),
		"img/diagram.svg":  []byte(svgBuf.String()),
		"img/photo.png":    png,
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runUpload := func() string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "upload", dir, "rust-delta", "--yes")
		cmd.Env = append(os.Environ(), "SHELF_URL="+fixture.URL, "SHELF_KEY="+key,
			"NO_COLOR=1", "NO_PROXY=*", "no_proxy=*", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Rust CLI: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "Uploaded "+filesURL+"/rust-delta/") {
			t.Fatalf("missing success: %s", out)
		}
		return string(out)
	}

	// 1. Initial upload: full zstd archive.
	runUpload()
	if err := ts.sites.SetVisibility(context.Background(), "rust-delta", sites.Public); err != nil {
		t.Fatal(err)
	}

	// 2. Edit ONLY index.html (1 paragraph) and re-upload: delta+zstd archive.
	editedIndex := strings.Replace(indexBuf.String(), "Version 1 intro paragraph.", "Version 2 updated paragraph.", 1)
	files["index.html"] = []byte(editedIndex)
	if err := os.WriteFile(filepath.Join(dir, "index.html"), files["index.html"], 0o644); err != nil {
		t.Fatal(err)
	}
	runUpload()

	for rel, want := range files {
		urlPath := "/rust-delta/" + rel
		if rel == "index.html" {
			urlPath = "/rust-delta/"
		}
		resp := ts.get(filesURL + urlPath)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", urlPath, resp.StatusCode)
		}
		got, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("GET %s: content mismatch (got %d bytes, want %d bytes)", urlPath, len(got), len(want))
		}
	}

	// 3. Rename img/diagram.svg -> img/architecture.svg with zero modified bytes.
	if err := os.Rename(filepath.Join(dir, "img", "diagram.svg"), filepath.Join(dir, "img", "architecture.svg")); err != nil {
		t.Fatal(err)
	}
	files["img/architecture.svg"] = files["img/diagram.svg"]
	delete(files, "img/diagram.svg")
	runUpload()

	if resp := ts.get(filesURL + "/rust-delta/img/diagram.svg"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("removed file status = %d, want 404", resp.StatusCode)
	}
	if got := body(ts.get(filesURL + "/rust-delta/img/architecture.svg")); got != string(files["img/architecture.svg"]) {
		t.Fatalf("renamed svg mismatch")
	}

	// 4. Concurrent replacement between check and PUT triggers 409 base_mismatch
	//    and automatic single fallback to full application/zstd upload.
	editedIndexV3 := strings.Replace(editedIndex, "Version 2 updated paragraph.", "Version 3 after conflict.", 1)
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(editedIndexV3), 0o644); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	injectConcurrentChange = true
	mu.Unlock()
	runUpload()

	if got := body(ts.get(filesURL + "/rust-delta/")); got != editedIndexV3 {
		t.Fatalf("post-fallback index.html mismatch")
	}

	mu.Lock()
	defer mu.Unlock()
	// Expected PUTs:
	// [0] initial full zstd
	// [1] 1-file edit delta+zstd
	// [2] rename-only delta+zstd
	// [3] conflicted delta+zstd (409)
	// [4] automatic fallback full zstd (200)
	if len(uploads) != 5 {
		t.Fatalf("expected 5 PUT uploads, got %d: %+v", len(uploads), uploads)
	}
	wantTypes := []string{
		"application/zstd",
		"application/vnd.shelf.delta+zstd",
		"application/vnd.shelf.delta+zstd",
		"application/vnd.shelf.delta+zstd",
		"application/zstd",
	}
	for i, want := range wantTypes {
		if uploads[i].contentType != want {
			t.Fatalf("upload[%d] content-type = %q, want %q", i, uploads[i].contentType, want)
		}
	}
	initialBytes := uploads[0].bodyBytes
	deltaBytes := uploads[1].bodyBytes
	renameBytes := uploads[2].bodyBytes
	reduction := 100.0 * (1.0 - float64(deltaBytes)/float64(initialBytes))
	renameReduction := 100.0 * (1.0 - float64(renameBytes)/float64(initialBytes))
	t.Logf("Rust->Go E2E wire body bytes: initial=%d B, 1-file-edit delta=%d B (%.1f%% reduction), rename-only delta=%d B (%.1f%% reduction)",
		initialBytes, deltaBytes, reduction, renameBytes, renameReduction)
	if reduction < 80.0 {
		t.Fatalf("expected >=80%% delta reduction, got %.1f%% (initial=%d, delta=%d)", reduction, initialBytes, deltaBytes)
	}
	if renameReduction < 95.0 {
		t.Fatalf("expected >=95%% rename delta reduction, got %.1f%% (initial=%d, rename=%d)", renameReduction, initialBytes, renameBytes)
	}
}

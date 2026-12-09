package server

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kelpikz/shelf/server/internal/sites"
	"github.com/klauspost/compress/zstd"
)

func sha256HexStr(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func deltaZst(t *testing.T, baseVersion string, reuse map[string]string, files map[string]string) *bytes.Buffer {
	t.Helper()
	manifest, err := json.Marshal(struct {
		BaseVersion string            `json:"base_version"`
		Reuse       map[string]string `json:"reuse"`
	}{baseVersion, reuse})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf, zstd.WithEncoderCRC(true))
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: ".shelf-delta.json", Mode: 0o644, Size: int64(len(manifest)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(manifest); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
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

func (ts *testServer) checkPathManifest(path, key string, includeManifest bool) *http.Response {
	r := httptest.NewRequest("GET", adminURL+"/api/v1/sites/"+path, nil)
	r.Header.Set("Authorization", "Bearer "+key)
	if includeManifest {
		r.Header.Set("X-Shelf-Include-Manifest", "1")
	}
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	return w.Result()
}

func TestCheckPathOptInManifest(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")

	// Free path with opt-in header still omits version and files.
	resp := ts.checkPathManifest("delta-site", key, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("free path: %d %s", resp.StatusCode, body(resp))
	}
	if got := resp.Header.Get("X-Shelf-Upload-Encodings"); got != "delta+zstd,zstd,gzip" {
		t.Fatalf("X-Shelf-Upload-Encodings = %q", got)
	}
	raw := body(resp)
	if strings.Contains(raw, `"version"`) || strings.Contains(raw, `"files"`) {
		t.Fatalf("free path should omit manifest fields: %s", raw)
	}

	site := ts.publish(t, "delta-site", map[string]string{
		"index.html":    "<h1>v1</h1>",
		"css/style.css": "body{margin:0}",
	})

	// Taken path WITHOUT opt-in header omits version and files (zero extra bytes).
	resp = ts.checkPathManifest("delta-site", key, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("taken no-manifest: %d", resp.StatusCode)
	}
	raw = body(resp)
	if strings.Contains(raw, `"version"`) || strings.Contains(raw, `"files"`) {
		t.Fatalf("without opt-in header must omit manifest: %s", raw)
	}

	// Taken path WITH opt-in header returns version and file hashes.
	resp = ts.checkPathManifest("delta-site", key, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("taken manifest: %d", resp.StatusCode)
	}
	var check struct {
		Taken   bool              `json:"taken"`
		Version string            `json:"version"`
		Files   map[string]string `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&check); err != nil {
		t.Fatal(err)
	}
	if !check.Taken || check.Version != site.Version() {
		t.Fatalf("manifest check = %+v, want version %q", check, site.Version())
	}
	if len(check.Files) != 2 ||
		check.Files["index.html"] != sha256HexStr("<h1>v1</h1>") ||
		check.Files["css/style.css"] != sha256HexStr("body{margin:0}") {
		t.Fatalf("unexpected files map: %+v", check.Files)
	}
}

func TestDeltaUploadHTTPFlowAndConflict(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ctx := context.Background()

	v1 := ts.publish(t, "docs", map[string]string{
		"index.html":    "<h1>v1</h1>",
		"css/style.css": "body{color:navy}",
		"js/app.js":     "console.log(1);",
	})
	if err := ts.sites.SetVisibility(ctx, "docs", sites.Public); err != nil {
		t.Fatal(err)
	}

	// Fetch manifest and upload delta changing only index.html.
	resp := ts.checkPathManifest("docs", key, true)
	var check struct {
		Version string            `json:"version"`
		Files   map[string]string `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&check); err != nil {
		t.Fatal(err)
	}
	reuse := map[string]string{
		"css/style.css": check.Files["css/style.css"],
		"js/app.js":     check.Files["js/app.js"],
	}
	delta := deltaZst(t, check.Version, reuse, map[string]string{
		"index.html": "<h1>v2</h1>",
	})
	resp = ts.uploadAs("docs", key, "folder", "application/vnd.shelf.delta+zstd", delta)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delta upload: %d %s", resp.StatusCode, body(resp))
	}
	if got := body(ts.get(filesURL + "/docs/")); got != "<h1>v2</h1>" {
		t.Fatalf("served index.html = %q", got)
	}
	if got := body(ts.get(filesURL + "/docs/css/style.css")); got != "body{color:navy}" {
		t.Fatalf("served css = %q", got)
	}
	if got := body(ts.get(filesURL + "/docs/js/app.js")); got != "console.log(1);" {
		t.Fatalf("served js = %q", got)
	}

	// Re-sending a delta built against stale v1 must return 409 base_mismatch.
	stale := deltaZst(t, v1.Version(), reuse, map[string]string{
		"index.html": "<h1>stale</h1>",
	})
	resp = ts.uploadAs("docs", key, "folder", "application/vnd.shelf.delta+zstd", stale)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale delta: got %d %s, want 409", resp.StatusCode, body(resp))
	}
	var errResp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Error.Code != "base_mismatch" {
		t.Fatalf("error code = %q, want base_mismatch", errResp.Error.Code)
	}
	if got := body(ts.get(filesURL + "/docs/")); got != "<h1>v2</h1>" {
		t.Fatalf("stale delta changed live Site: %q", got)
	}

	// Reject Content-Encoding on delta upload.
	r := httptest.NewRequest("PUT", adminURL+"/api/v1/sites/docs?kind=folder",
		deltaZst(t, v1.Version(), reuse, map[string]string{"index.html": "bad"}))
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("Content-Type", "application/vnd.shelf.delta+zstd")
	r.Header.Set("Content-Encoding", "zstd")
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("Content-Encoding on delta: got %d %s", w.Code, w.Body)
	}

	// Corrupt delta payload returns 400 and leaves live Site intact.
	cur, _, _ := ts.sites.Get(ctx, "docs")
	corrupt := bytes.Clone(deltaZst(t, cur.Version(), reuse, map[string]string{"index.html": "<h1>v3</h1>"}).Bytes())
	corrupt[len(corrupt)-1] ^= 0xff
	resp = ts.uploadAs("docs", key, "folder", "application/vnd.shelf.delta+zstd", bytes.NewReader(corrupt))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("corrupt delta: got %d %s", resp.StatusCode, body(resp))
	}
	if got := body(ts.get(filesURL + "/docs/")); got != "<h1>v2</h1>" {
		t.Fatalf("corrupt delta changed live Site: %q", got)
	}
}

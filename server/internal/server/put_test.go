package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kelpikz/shelf/server/internal/api"
	"github.com/kelpikz/shelf/server/internal/auth"
	"github.com/kelpikz/shelf/server/internal/sites"
)

// putFile sends one file. Each change edits the request before it goes out.
func (ts *testServer) putFile(target, key string, content io.Reader, changes ...func(*http.Request)) *http.Response {
	r := httptest.NewRequest("PUT", adminURL+"/api/v1/sites/"+target, content)
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("Authorization", "Bearer "+key)
	for _, change := range changes {
		change(r)
	}
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	return w.Result()
}

func setHeader(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(name, value) }
}

type putAnswer struct {
	Site struct {
		Path, Kind, Visibility, URL, Name string
	}
	Replaced *bool
}

type apiError struct {
	Error struct{ Code, Message string }
}

func TestPutFileIsServedAtOnce(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", map[string]string{"index.html": "old", "css/a.css": "css"})
	if err := ts.sites.SetVisibility(context.Background(), "notes", sites.Public); err != nil {
		t.Fatal(err)
	}
	before := ts.get(filesURL + "/notes/")
	if before.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("Cache-Control = %q", before.Header.Get("Cache-Control"))
	}

	put := func(name, content string, replaced bool) {
		t.Helper()
		resp := ts.putFile("notes/files/"+name, key, strings.NewReader(content))
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, body(resp))
		}
		got := decode[putAnswer](t, resp)
		if got.Replaced == nil || *got.Replaced != replaced {
			t.Fatalf("%s: replaced = %v, want %v", name, got.Replaced, replaced)
		}
		if got.Site.Path != "notes" || got.Site.Kind != "folder" || got.Site.Visibility != "public" || got.Site.URL != filesURL+"/notes/" {
			t.Fatalf("%s: %+v", name, got.Site)
		}
	}
	put("data/2026-12-30.json", `{"a":1}`, false)
	put("index.html", "new", true)

	for name, want := range map[string]string{"data/2026-12-30.json": `{"a":1}`, "": "new", "css/a.css": "css"} {
		resp := ts.get(filesURL + "/notes/" + name)
		if got := body(resp); resp.StatusCode != 200 || got != want {
			t.Errorf("%q: %d %q, want %q", name, resp.StatusCode, got, want)
		}
		if resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("ETag") == before.Header.Get("ETag") {
			t.Errorf("%q: a browser can keep the old copy: %v", name, resp.Header)
		}
	}
}

func TestPutNewOnlyFileNeverReplaces(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	old := ts.publish(t, "notes", map[string]string{"index.html": "old"})
	newOnly := setHeader("If-None-Match", "*")

	resp := ts.putFile("notes/files/index.html", key, strings.NewReader("new"), newOnly)
	if got := decode[apiError](t, resp).Error; resp.StatusCode != 412 || got.Code != "file_exists" {
		t.Fatalf("used name: %d %+v", resp.StatusCode, got)
	}
	if now, _, _ := ts.sites.Get(context.Background(), "notes"); now.Version() != old.Version() {
		t.Fatal("the refused file changed the Site")
	}
	if resp := ts.putFile("notes/files/a.txt", key, strings.NewReader("a"), newOnly); resp.StatusCode != 200 {
		t.Fatalf("new name: %d %s", resp.StatusCode, body(resp))
	}
}

func TestPutFileRefusals(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", map[string]string{"index.html": "old", "data/a.json": "{}"})
	ts.publish(t, "cv", map[string]string{"cv.pdf": "pdf!"})
	ts.sites.MaxUpload = 100

	type refusal struct {
		target string
		body   io.Reader
		change func(*http.Request)
		status int
		code   string
	}
	same := func(*http.Request) {}
	cases := []refusal{
		// These are refused before the body is read.
		{"missing/files/a.txt", unreadableBody{}, same, 404, "not_found"},
		{"cv/files/a.txt", unreadableBody{}, same, 409, "not_a_folder"},
		{"cv/files/cv.pdf", unreadableBody{}, same, 409, "not_a_folder"},
		{"Bad/files/a.txt", unreadableBody{}, same, 400, "bad_path"},
		{"admin/files/a.txt", unreadableBody{}, same, 400, "path_reserved"},
		{"notes/files/a.txt", unreadableBody{}, setHeader("Content-Type", "application/gzip"), 415, "bad_request"},
		{"notes/files/a.txt", unreadableBody{}, setHeader("Content-Type", ""), 415, "bad_request"},
		{"notes/files/a.txt", unreadableBody{}, setHeader("Content-Encoding", "gzip"), 415, "bad_request"},
		{"notes/files/a.txt", unreadableBody{}, func(r *http.Request) { r.ContentLength = 101 }, 413, "upload_too_large"},
		// These need the body or the files.
		{"notes/files/a.txt", strings.NewReader(strings.Repeat("x", 101)), func(r *http.Request) { r.ContentLength = -1 }, 413, "upload_too_large"},
		{"notes/files/data", strings.NewReader("x"), same, 409, "file_conflict"},
		{"notes/files/index.html/a.txt", strings.NewReader("x"), same, 409, "file_conflict"},
		{"notes/files/a.txt", timedOutBody{}, same, 408, "upload_timeout"},
		{"notes/files/a.txt", stoppedBody{}, same, 408, "upload_timeout"},
	}
	for _, name := range []string{"", "%2e%2e", "%2e%2e%2fnotes.db", "data%2f..%2findex.html", "%2fa.txt", ".env", "data/.git/config", "node_modules/a.js", "data/", "a%5Cb", "C:x", "a%0Ab"} {
		cases = append(cases, refusal{"notes/files/" + name, unreadableBody{}, same, 400, "bad_file"})
	}
	check := func(tc refusal) {
		t.Helper()
		resp := ts.putFile(tc.target, key, tc.body, tc.change)
		got := decode[apiError](t, resp).Error
		if resp.StatusCode != tc.status || got.Code != tc.code || got.Message == "" {
			t.Errorf("%s: %d %+v, want %d %s", tc.target, resp.StatusCode, got, tc.status, tc.code)
		}
	}
	for _, tc := range cases {
		check(tc)
	}

	ts.sites.MaxFiles = 3 // index.html, data, data/a.json
	check(refusal{"notes/files/a.txt", strings.NewReader("x"), same, 400, "site_full"})
	ts.sites.MaxFiles, ts.sites.MaxUnpacked = 10, 5
	check(refusal{"notes/files/a.txt", strings.NewReader("x"), same, 400, "site_full"})
	ts.sites.MaxStorage = 1
	check(refusal{"notes/files/a.txt", unreadableBody{}, same, 507, "storage_full"})
}

func TestPutFileRefusesNamesThatDifferInCase(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", map[string]string{"index.html": "old", "data/a.json": "{}", "Notes.txt": "n"})
	for name, status := range map[string]int{
		"Data/b.json": 409, "notes.txt": 409, "DATA": 409, "notes.txt/a": 409,
		"data/a.json": 200, "data/b.json": 200, "Notes.txt": 200,
	} {
		resp := ts.putFile("notes/files/"+name, key, strings.NewReader("x"))
		if resp.StatusCode != status {
			t.Errorf("%s: %d, want %d", name, resp.StatusCode, status)
		}
		if got := decode[apiError](t, resp).Error; status == 409 && got.Code != "file_conflict" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// countingBody never ends. It counts the bytes that the server reads.
type countingBody struct{ n int }

func (b *countingBody) Read(p []byte) (int, error) {
	b.n += len(p)
	return len(p), nil
}

func TestPutFileStopsAtTheUnpackedLimit(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", map[string]string{"index.html": ""})
	ts.sites.MaxUpload, ts.sites.MaxUnpacked = 1024, 100
	refused := func(name string, content io.Reader, length int64) {
		t.Helper()
		resp := ts.putFile("notes/files/a.txt", key, content, func(r *http.Request) { r.ContentLength = length })
		if got := decode[apiError](t, resp).Error; resp.StatusCode != 413 || got.Code != "upload_too_large" {
			t.Errorf("%s: %d %+v", name, resp.StatusCode, got)
		}
	}
	refused("known length", unreadableBody{}, 101)
	chunked := &countingBody{}
	refused("chunked", chunked, -1)
	if chunked.n > 101 { // one more byte shows that the body is too large
		t.Errorf("chunked: the server read %d bytes", chunked.n)
	}
	if resp := ts.putFile("notes/files/a.txt", key, strings.NewReader(strings.Repeat("x", 100))); resp.StatusCode != 200 {
		t.Errorf("exact limit: %d %s", resp.StatusCode, body(resp))
	}
}

func TestPutFileRefusesUnsupportedHeaders(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	old := ts.publish(t, "notes", map[string]string{"index.html": "old"})
	etag := `"` + old.Version() + `"`
	for _, tc := range []struct {
		name   string
		values []string
	}{
		{"Content-Range", []string{"bytes 0-1/2"}},
		{"If-Match", []string{etag}},
		{"If-Match", []string{"*"}},
		{"If-Unmodified-Since", []string{"Wed, 21 Oct 2015 07:28:00 GMT"}},
		{"If-None-Match", []string{etag}},
		{"If-None-Match", []string{""}},
		{"If-None-Match", []string{"*, " + etag}},
		{"If-None-Match", []string{"*", etag}},
		{"If-None-Match", []string{"*", "*"}},
	} {
		resp := ts.putFile("notes/files/index.html", key, unreadableBody{}, func(r *http.Request) { r.Header[tc.name] = tc.values })
		if got := decode[apiError](t, resp).Error; resp.StatusCode != 400 || got.Code != "bad_request" || !strings.Contains(got.Message, tc.name) {
			t.Errorf("%s %q: %d %+v", tc.name, tc.values, resp.StatusCode, got)
		}
	}
	if now, _, _ := ts.sites.Get(context.Background(), "notes"); now.Version() != old.Version() {
		t.Fatal("a refused file changed the Site")
	}
}

// stoppedBody is a client that goes away before it sends all the bytes.
type stoppedBody struct{}

func (stoppedBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestPutFileUsesTheOneUploadSlot(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", map[string]string{"index.html": "old"})
	b := &heldBody{make(chan struct{}), make(chan struct{}), strings.NewReader("a")}
	done := make(chan *http.Response, 1)
	go func() { done <- ts.putFile("notes/files/a.txt", key, b) }()
	select {
	case <-b.started:
	case <-time.After(5 * time.Second):
		t.Fatal("upload did not start")
	}
	resp := ts.putFile("notes/files/b.txt", key, unreadableBody{})
	if got := decode[apiError](t, resp).Error; resp.StatusCode != 503 || got.Code != "upload_busy" || resp.Header.Get("Retry-After") != "1" {
		t.Errorf("busy: %d %+v", resp.StatusCode, got)
	}
	close(b.release)
	if resp := <-done; resp.StatusCode != 200 {
		t.Fatalf("first upload: %d %s", resp.StatusCode, body(resp))
	}
	if resp := ts.putFile("notes/files/b.txt", key, strings.NewReader("b")); resp.StatusCode != 200 {
		t.Fatalf("after the first upload: %d %s", resp.StatusCode, body(resp))
	}
}

func TestPutFileDeadline(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", map[string]string{"index.html": "old"})
	a := api.New(adminURL, filesURL, ts.cli, ts.sites)
	a.UploadTimeout = -time.Second // already passed
	ts.h = a.Handler()
	resp := ts.putFile("notes/files/a.txt", key, unreadableBody{})
	if got := decode[apiError](t, resp).Error; resp.StatusCode != 408 || got.Code != "upload_timeout" {
		t.Fatalf("deadline: %d %+v", resp.StatusCode, got)
	}
}

func TestPutFileNeedsWriteScope(t *testing.T) {
	m := newMCPAPIServer(t, true)
	m.publish(t, "notes", map[string]string{"index.html": "old"})
	_, readAPI := m.issueOAuth(t, auth.ScopeRead)
	_, writeAPI := m.issueOAuth(t, auth.ScopeRead+" "+auth.ScopeWrite)

	resp := m.putFile("notes/files/a.txt", readAPI, unreadableBody{})
	if got := decode[apiError](t, resp).Error; resp.StatusCode != 403 || got.Code != "insufficient_scope" {
		t.Fatalf("read token: %d %+v", resp.StatusCode, got)
	}
	if resp := m.putFile("notes/files/a.txt", "wrong", unreadableBody{}); resp.StatusCode != 401 {
		t.Fatalf("wrong key: %d", resp.StatusCode)
	}
	if resp := m.putFile("notes/files/a.txt", writeAPI, strings.NewReader("a")); resp.StatusCode != 200 {
		t.Fatalf("write token: %d %s", resp.StatusCode, body(resp))
	}
}

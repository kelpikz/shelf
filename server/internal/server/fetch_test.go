package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"maps"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kelpikz/shelf/server/internal/sites"
)

type fileList struct {
	Site  struct{ Path, Kind, File string }
	Files []struct {
		Name string
		Size int64
	}
	Total      int
	NextCursor *string `json:"next_cursor"`
}

func (l fileList) names() string {
	var names []string
	for _, f := range l.Files {
		names = append(names, f.Name)
	}
	return strings.Join(names, " ")
}

var folderSite = map[string]string{
	"index.html":       "<h1>Hi</h1>",
	"data.txt":         "top",
	"data/a.json":      "{}",
	"data/2026/b.json": "[1]",
	"img/ü.png":        "png",
}

// unpackTarGz gives the names in archive order and the bodies.
func unpackTarGz(t *testing.T, site sites.Site, r io.Reader) ([]string, map[string]string) {
	t.Helper()
	gz, err := gzip.NewReader(r)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	files := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg || h.Mode != 0o644 || !h.ModTime.Equal(site.UpdatedAt) || h.Uid != 0 || h.Uname != "" {
			t.Errorf("header: %+v", h)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		files[h.Name] = string(b)
	}
	if _, err := io.Copy(io.Discard, gz); err != nil {
		t.Fatal(err)
	}
	return names, files
}

func TestListFiles(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	site := ts.publish(t, "notes", folderSite)
	ts.publish(t, "cv", map[string]string{"cv.pdf": "pdf!"})

	for _, tc := range []struct {
		path, names string
		total       int
		next        string
	}{
		{"notes/files", "data.txt data/2026/b.json data/a.json img/ü.png index.html", 5, ""},
		{"notes/files?folder=data", "data/2026/b.json data/a.json", 2, ""},
		{"notes/files?folder=data%2F2026&limit=", "data/2026/b.json", 1, ""},
		{"notes/files?limit=2", "data.txt data/2026/b.json", 5, "data/2026/b.json"},
		{"notes/files?limit=2&cursor=data/2026/b.json", "data/a.json img/ü.png", 5, "img/ü.png"},
		{"notes/files?limit=2&cursor=img/%C3%BC.png", "index.html", 5, ""},
		{"notes/files?limit=5", "data.txt data/2026/b.json data/a.json img/ü.png index.html", 5, ""},
		{"notes/files?folder=data&limit=1", "data/2026/b.json", 2, "data/2026/b.json"},
		{"cv/files", "cv.pdf", 1, ""},
	} {
		resp := ts.api("GET", "/sites/"+tc.path, key, nil)
		if resp.StatusCode != 200 {
			t.Errorf("%s: %d %s", tc.path, resp.StatusCode, body(resp))
			continue
		}
		list := decode[fileList](t, resp)
		next := ""
		if list.NextCursor != nil {
			if next = *list.NextCursor; next == "" {
				t.Errorf("%s: empty next_cursor is in the JSON", tc.path)
			}
		}
		if list.names() != tc.names || list.Total != tc.total || next != tc.next {
			t.Errorf("%s: %+v, next %q", tc.path, list, next)
		}
	}

	resp := ts.api("GET", "/sites/notes/files", key, nil)
	if got := resp.Header.Get("ETag"); got != `"`+site.Version()+`"` {
		t.Errorf("ETag: %q", got)
	}
	list := decode[fileList](t, resp)
	if list.Site.Path != "notes" || list.Site.Kind != "folder" || list.Files[0].Size != 3 {
		t.Errorf("list: %+v", list)
	}
}

func TestFetchEmptyFolder(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	pr, pw := io.Pipe()
	go func() {
		gz := gzip.NewWriter(pw)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: "index.html", Mode: 0o644, Typeflag: tar.TypeReg})
		tw.WriteHeader(&tar.Header{Name: "empty/", Mode: 0o755, Typeflag: tar.TypeDir})
		tw.Close()
		gz.Close()
		pw.Close()
	}()
	site, err := ts.sites.Publish(context.Background(), "notes", sites.Folder, pr)
	if err != nil {
		t.Fatal(err)
	}
	resp := ts.api("GET", "/sites/notes/files?folder=empty", key, nil)
	if got := body(resp); resp.StatusCode != 200 || !strings.Contains(got, `"files":[],"total":0`) {
		t.Errorf("list: %d %s", resp.StatusCode, got)
	}
	resp = ts.api("GET", "/sites/notes/archive?folder=empty", key, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("archive: %d %s", resp.StatusCode, body(resp))
	}
	if names, _ := unpackTarGz(t, site, resp.Body); len(names) != 0 {
		t.Errorf("archive: %v", names)
	}
	resp = ts.api("GET", "/sites/notes/files/index.html", key, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Length") != "0" || body(resp) != "" {
		t.Errorf("empty file: %d %v", resp.StatusCode, resp.Header)
	}

	// A new file keeps the empty folder, and cannot take its name.
	if resp := ts.putFile("notes/files/a.txt", key, strings.NewReader("a")); resp.StatusCode != 200 {
		t.Fatalf("put: %d %s", resp.StatusCode, body(resp))
	}
	for _, name := range []string{"empty", "Empty"} {
		resp := ts.putFile("notes/files/"+name, key, strings.NewReader("x"))
		if got := decode[apiError](t, resp).Error; resp.StatusCode != 409 || got.Code != "file_conflict" {
			t.Errorf("put %s: %d %+v", name, resp.StatusCode, got)
		}
	}
	resp = ts.api("GET", "/sites/notes/files?folder=empty", key, nil)
	if got := body(resp); resp.StatusCode != 200 || !strings.Contains(got, `"files":[],"total":0`) {
		t.Errorf("list after put: %d %s", resp.StatusCode, got)
	}
}

func TestDownloadArchive(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	folder := ts.publish(t, "notes", folderSite)
	file := ts.publish(t, "cv", map[string]string{"cv.pdf": "pdf!"})
	for _, tc := range []struct {
		path  string
		site  sites.Site
		names string
	}{
		{"notes/archive", folder, "data.txt data/2026/b.json data/a.json img/ü.png index.html"},
		{"notes/archive?folder=data", folder, "data/2026/b.json data/a.json"},
		{"cv/archive", file, "cv.pdf"},
	} {
		resp := ts.api("GET", "/sites/"+tc.path, key, nil)
		h := resp.Header
		if resp.StatusCode != 200 || h.Get("Content-Type") != "application/gzip" || h.Get("Content-Encoding") != "" ||
			h.Get("ETag") != `"`+tc.site.Version()+`"` || h.Get("X-Shelf-Site-Kind") != string(tc.site.Kind) ||
			h.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %v", tc.path, resp.StatusCode, h)
		}
		names, files := unpackTarGz(t, tc.site, resp.Body)
		if strings.Join(names, " ") != tc.names {
			t.Errorf("%s: %v", tc.path, names)
		}
		for name, got := range files {
			if want := folderSite[name]; tc.site.Kind == sites.Folder && got != want {
				t.Errorf("%s: %q, want %q", name, got, want)
			}
		}
	}
}

func TestDownloadFile(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	folder := ts.publish(t, "notes", folderSite)
	file := ts.publish(t, "cv", map[string]string{"cv.html": "<script>"})
	for _, tc := range []struct {
		path, want, length string
		site               sites.Site
	}{
		{"notes/files/index.html", "<h1>Hi</h1>", "11", folder},
		{"notes/files/data/2026/b.json", "[1]", "3", folder},
		{"notes/files/data%2F2026%2Fb.json", "[1]", "3", folder},
		{"notes/files/img/%C3%BC.png", "png", "3", folder},
		{"cv/files/cv.html", "<script>", "8", file},
	} {
		// The API has no conditional or partial answers.
		r := httptest.NewRequest("GET", adminURL+"/api/v1/sites/"+tc.path, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("If-None-Match", `"`+tc.site.Version()+`"`)
		r.Header.Set("Range", "bytes=0-1")
		w := httptest.NewRecorder()
		ts.h.ServeHTTP(w, r)
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("%s: %d %q", tc.path, w.Code, w.Body)
		}
		for name, want := range map[string]string{
			"Content-Type":           "application/octet-stream",
			"Content-Disposition":    "attachment",
			"Content-Length":         tc.length,
			"X-Content-Type-Options": "nosniff",
			"X-Shelf-Site-Kind":      string(tc.site.Kind),
			"ETag":                   `"` + tc.site.Version() + `"`,
		} {
			if got := w.Header().Get(name); got != want {
				t.Errorf("%s: %s = %q, want %q", tc.path, name, got, want)
			}
		}
	}
}

func TestFetchRefusesBadRequests(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", folderSite)
	ts.publish(t, "cv", map[string]string{"cv.pdf": "pdf!"})
	type refusal struct {
		path, code, message string
		status              int
	}
	cases := []refusal{
		{"notes/files/data", "is_a_folder", "This path is a folder, not a file.", 404},
		{"notes/files/missing.txt", "not_found", "File not found.", 404},
		{"notes/files/index.html/x", "not_found", "File not found.", 404},
		{"cv/files/other.pdf", "not_found", "File not found.", 404},
	}
	for _, name := range []string{"", "%2e%2e", "%2e%2e%2fnotes.db", "data%2f..%2findex.html", ".env", "node_modules/a.js", "data/", "a%5Cb", "C:x", "a%0Ab"} {
		cases = append(cases, refusal{"notes/files/" + name, "bad_file", "", 400})
	}
	for _, route := range []string{"files", "archive"} {
		cases = append(cases,
			refusal{"notes/" + route + "?folder=missing", "not_found", "Folder not found.", 404},
			refusal{"notes/" + route + "?folder=index.html", "not_found", "Folder not found.", 404},
			refusal{"notes/" + route + "?folder=index.html/x", "not_found", "Folder not found.", 404},
			refusal{"cv/" + route + "?folder=data", "not_found", "This Site is one file. It has no folders.", 404},
			refusal{"notes/" + route + "?folder=%zz", "bad_query", "", 400},
		)
		for _, folder := range []string{"", ".", "..", "../cv", "/data", "data/", "data//2026", ".git", "node_modules"} {
			cases = append(cases, refusal{"notes/" + route + "?folder=" + folder, "bad_file", "", 400})
		}
	}
	for _, limit := range []string{"0", "-1", "1001", "ten", "1.5"} {
		cases = append(cases, refusal{"notes/files?limit=" + limit, "bad_query", "", 400})
	}
	for _, route := range []string{"files", "archive", "files/index.html"} {
		cases = append(cases,
			refusal{"Bad/" + route, "bad_path", "", 400},
			refusal{"admin/" + route, "path_reserved", "", 400},
			refusal{"missing/" + route, "not_found", "No Site at this path.", 404},
		)
	}
	for _, tc := range cases {
		resp := ts.api("GET", "/sites/"+tc.path, key, nil)
		got := decode[struct {
			Error struct{ Code, Message string }
		}](t, resp).Error
		if resp.StatusCode != tc.status || got.Code != tc.code || (tc.message != "" && got.Message != tc.message) {
			t.Errorf("%s: %d %+v, want %d %s", tc.path, resp.StatusCode, got, tc.status, tc.code)
		}
	}
}

func TestFetchNeedsOnlyACLIKeyForEachVisibility(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	cookie, _ := ts.login(t)
	ctx := context.Background()
	for _, tc := range []struct {
		visibility sites.Visibility
		archived   bool
	}{{sites.Public, false}, {sites.Unlisted, false}, {sites.Private, false}, {sites.Public, true}, {sites.Private, true}} {
		ts.publish(t, "notes", folderSite)
		if err := ts.sites.SetVisibility(ctx, "notes", tc.visibility); err != nil {
			t.Fatal(err)
		}
		if err := ts.sites.SetArchived(ctx, "notes", tc.archived); err != nil {
			t.Fatal(err)
		}
		for _, route := range []string{"files", "archive", "files/index.html"} {
			path := "/sites/notes/" + route
			if resp := ts.api("GET", path, key, nil); resp.StatusCode != 200 {
				t.Errorf("%+v %s: %d", tc, route, resp.StatusCode)
			}
			if resp := ts.api("GET", path, "", nil); resp.StatusCode != 401 {
				t.Errorf("%+v %s with no key: %d", tc, route, resp.StatusCode)
			}
			if resp := ts.adminGet(cookie, "/api/v1"+path); resp.StatusCode != 401 {
				t.Errorf("%+v %s with a session cookie: %d", tc, route, resp.StatusCode)
			}
		}
	}
}

// firstWrite runs hook one time, when the body starts.
type firstWrite struct {
	http.ResponseWriter
	hook func()
}

func (w *firstWrite) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *firstWrite) Write(p []byte) (int, error) {
	if w.hook != nil {
		w.hook()
		w.hook = nil
	}
	return w.ResponseWriter.Write(p)
}

func TestReplaceDuringArchiveBreaksTheDownload(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	big := make([]byte, 1<<20) // random, so that gzip sends it before the end
	rand.New(rand.NewSource(1)).Read(big)
	ts.publish(t, "notes", map[string]string{"a.bin": string(big), "index.html": "old"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = strings.TrimPrefix(adminURL, "https://")
		ts.h.ServeHTTP(&firstWrite{w, func() { ts.publish(t, "notes", map[string]string{"index.html": "new"}) }}, r)
	}))
	defer srv.Close()
	r, _ := http.NewRequest("GET", srv.URL+"/api/v1/sites/notes/archive", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	resp, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || len(got) == 0 || err == nil {
		t.Fatalf("status %d, %d bytes, no error for a partial archive", resp.StatusCode, len(got))
	}
	gz, err := gzip.NewReader(strings.NewReader(string(got)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, gz); err == nil {
		t.Fatal("the partial archive is a valid gzip")
	}
}

// Each list has the files of one version, also while uploads replace the Site.
func TestFetchDuringReplacesGivesOneVersion(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	versions := []map[string]string{
		{"index.html": "a", "a1.txt": "a", "a2.txt": "a"},
		{"index.html": "b", "b1.txt": "b", "b2.txt": "b"},
	}
	ts.publish(t, "notes", versions[0])
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 60 {
			if _, err := ts.sites.Publish(context.Background(), "notes", sites.Folder, tarGz(t, versions[(i+1)%2])); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	good := []string{"a1.txt a2.txt index.html", "b1.txt b2.txt index.html"}
	lists := 0
	for running := true; running; {
		select {
		case <-done:
			running = false // one more read, with no replace
		default:
		}
		resp := ts.api("GET", "/sites/notes/files", key, nil)
		if resp.StatusCode == 409 {
			continue
		}
		if resp.StatusCode != 200 {
			t.Fatalf("list: %d %s", resp.StatusCode, body(resp))
		}
		if names := decode[fileList](t, resp).names(); !slices.Contains(good, names) {
			t.Fatalf("mixed versions: %s", names)
		}
		lists++
	}
	if lists == 0 {
		t.Fatal("no list worked")
	}
}

// A download can take longer than the short timeouts of the server.
func TestDownloadsGetMoreTime(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", folderSite)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = strings.TrimPrefix(adminURL, "https://")
		ts.h.ServeHTTP(&firstWrite{w, func() { time.Sleep(400 * time.Millisecond) }}, r)
	}))
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 200*time.Millisecond, 200*time.Millisecond
	srv.Start()
	defer srv.Close()
	for _, route := range []string{"archive", "files/index.html"} {
		r, _ := http.NewRequest("GET", srv.URL+"/api/v1/sites/notes/"+route, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatalf("%s: %v", route, err)
		}
		if got, err := io.ReadAll(resp.Body); err != nil || len(got) == 0 {
			t.Errorf("%s: %d bytes, %v", route, len(got), err)
		}
		resp.Body.Close()
	}
}

// afterList runs hook one time, after the file list and before the body. The
// handler sets the deadlines, makes the list, and then sets its headers.
type afterList struct {
	*httptest.ResponseRecorder
	armed bool
	hook  func()
}

func (w *afterList) SetReadDeadline(time.Time) error  { return nil }
func (w *afterList) SetWriteDeadline(time.Time) error { w.armed = true; return nil }
func (w *afterList) Header() http.Header {
	if w.armed && w.hook != nil {
		hook := w.hook
		w.hook = nil
		hook()
	}
	return w.ResponseRecorder.Header()
}

func TestReplaceBeforeArchiveStartsIsAConflict(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", folderSite)
	r := httptest.NewRequest("GET", adminURL+"/api/v1/sites/notes/archive", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	replaced := false
	w := &afterList{ResponseRecorder: httptest.NewRecorder(), hook: func() {
		ts.publish(t, "notes", folderSite)
		replaced = true
	}}
	ts.h.ServeHTTP(w, r)
	resp := w.Result()
	if got := body(resp); !replaced || resp.StatusCode != 409 || !strings.Contains(got, `"site_changed"`) {
		t.Fatalf("replaced: %v, %d %s", replaced, resp.StatusCode, got)
	}
	h := resp.Header
	if h.Get("Content-Type") != "application/json" || h.Get("ETag") != "" || h.Get("X-Shelf-Site-Kind") != "" {
		t.Fatalf("the error has headers of the archive: %v", h)
	}
}

// The GET patterns also match HEAD. HEAD gives the same headers, and the
// handler makes no body.
func TestHeadMakesNoBody(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "laptop")
	ts.publish(t, "notes", folderSite)
	do := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, adminURL+"/api/v1/sites/"+path, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder() // unlike net/http, it keeps a HEAD body
		ts.h.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{"notes/archive", "notes/archive?folder=data", "notes/files/index.html"} {
		get, head := do("GET", path), do("HEAD", path)
		if head.Code != 200 || head.Body.Len() != 0 {
			t.Errorf("%s: %d, %d bytes", path, head.Code, head.Body.Len())
		}
		if !maps.EqualFunc(get.Header(), head.Header(), slices.Equal) {
			t.Errorf("%s: GET %v, HEAD %v", path, get.Header(), head.Header())
		}
	}
	for _, path := range []string{"missing/archive", "notes/archive?folder=nope", "notes/files/nope", "notes/files/data"} {
		if w := do("HEAD", path); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

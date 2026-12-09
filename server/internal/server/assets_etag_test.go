package server

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kelpikz/shelf/server/internal/assets"
	"github.com/kelpikz/shelf/server/internal/auth"
	"github.com/kelpikz/shelf/server/internal/sites"
)

func extractAttr(t *testing.T, html, pattern string) string {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(html)
	if len(m) < 2 {
		t.Fatalf("pattern %s not found in HTML:\n%s", pattern, html)
	}
	return m[1]
}

func TestEmbeddedStaticAssetsMinifiedAndCached(t *testing.T) {
	ts := newServer(t)

	// Sites host (serving) static assets.
	idx := body(ts.get(filesURL + "/"))
	shelfIcon := extractAttr(t, idx, `rel="icon" href="([^"]+)"`)
	shelfCSS := extractAttr(t, idx, `rel="stylesheet" href="([^"]+)"`)
	if !regexp.MustCompile(`^/_shelf/favicon\.[0-9a-f]{8}\.svg$`).MatchString(shelfIcon) {
		t.Fatalf("bad serving icon URL: %q", shelfIcon)
	}
	if !regexp.MustCompile(`^/_shelf/style\.[0-9a-f]{8}\.css$`).MatchString(shelfCSS) {
		t.Fatalf("bad serving CSS URL: %q", shelfCSS)
	}

	rawServingCSS, err := os.ReadFile(filepath.Join("..", "serving", "static", "style.css"))
	if err != nil {
		t.Fatal(err)
	}
	cssResp := ts.get(filesURL + shelfCSS)
	cssBody := body(cssResp)
	if cssResp.StatusCode != http.StatusOK {
		t.Fatalf("serving CSS: %d", cssResp.StatusCode)
	}
	if got := cssResp.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("serving hashed CSS Cache-Control: %q", got)
	}
	if got := cssResp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("serving hashed CSS X-Content-Type-Options: %q", got)
	}
	if got := cssResp.Header.Get("Content-Length"); got != strconv.Itoa(len(cssBody)) {
		t.Errorf("serving hashed CSS Content-Length %q != %d", got, len(cssBody))
	}
	if len(cssBody) >= len(rawServingCSS) {
		t.Errorf("serving CSS not minified: %d >= %d", len(cssBody), len(rawServingCSS))
	}
	if !strings.Contains(cssBody, "@media (prefers-color-scheme:dark)") {
		t.Errorf("serving CSS missing dark media query: %s", cssBody)
	}
	etag := cssResp.Header.Get("ETag")
	if !regexp.MustCompile(`^"[0-9a-f]{16}"$`).MatchString(etag) {
		t.Fatalf("serving CSS ETag: %q", etag)
	}

	// Hashed 304.
	r304 := httptest.NewRequest("GET", filesURL+shelfCSS, nil)
	r304.Header.Set("If-None-Match", etag)
	w304 := httptest.NewRecorder()
	ts.h.ServeHTTP(w304, r304)
	if w304.Code != http.StatusNotModified || w304.Body.Len() != 0 {
		t.Errorf("serving hashed CSS 304: status=%d len=%d", w304.Code, w304.Body.Len())
	}

	// Unhashed backward-compatible path gets no-cache + same ETag + 304.
	origResp := ts.get(filesURL + "/_shelf/style.css")
	if origResp.StatusCode != http.StatusOK || origResp.Header.Get("Cache-Control") != "no-cache" || origResp.Header.Get("ETag") != etag {
		t.Errorf("serving unhashed CSS: status=%d cc=%q etag=%q", origResp.StatusCode, origResp.Header.Get("Cache-Control"), origResp.Header.Get("ETag"))
	}
	rOrig304 := httptest.NewRequest("GET", filesURL+"/_shelf/style.css", nil)
	rOrig304.Header.Set("If-None-Match", etag)
	wOrig304 := httptest.NewRecorder()
	ts.h.ServeHTTP(wOrig304, rOrig304)
	if wOrig304.Code != http.StatusNotModified || wOrig304.Body.Len() != 0 {
		t.Errorf("serving unhashed CSS 304: status=%d len=%d", wOrig304.Code, wOrig304.Body.Len())
	}

	// Admin host static assets and security headers.
	c, _ := ts.login(t)
	cliPageResp := ts.adminGet(c, "/cli/approve")
	cliHTML := body(cliPageResp)
	if cliPageResp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("admin HTML missing Cache-Control: no-store, got %q", cliPageResp.Header.Get("Cache-Control"))
	}

	adminIcon := extractAttr(t, cliHTML, `rel="icon" href="([^"]+)"`)
	adminCSS := extractAttr(t, cliHTML, `rel="stylesheet" href="([^"]+)"`)
	adminJS := extractAttr(t, cliHTML, `<script src="([^"]+)"`)
	if !regexp.MustCompile(`^/static/favicon\.[0-9a-f]{8}\.svg$`).MatchString(adminIcon) {
		t.Fatalf("bad admin icon URL: %q", adminIcon)
	}
	if !regexp.MustCompile(`^/static/style\.[0-9a-f]{8}\.css$`).MatchString(adminCSS) {
		t.Fatalf("bad admin CSS URL: %q", adminCSS)
	}
	if !regexp.MustCompile(`^/static/cli\.[0-9a-f]{8}\.js$`).MatchString(adminJS) {
		t.Fatalf("bad admin JS URL: %q", adminJS)
	}

	rawAdminCSS, err := os.ReadFile(filepath.Join("..", "admin", "static", "style.css"))
	if err != nil {
		t.Fatal(err)
	}
	rawAdminJS, err := os.ReadFile(filepath.Join("..", "admin", "static", "cli.js"))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		url      string
		ctPrefix string
		maxLen   int
		mustHave string
	}{
		{adminCSS, "text/css", len(rawAdminCSS) - 1, "@media (prefers-color-scheme:dark)"},
		{adminJS, "text/javascript", len(rawAdminJS) - 1, `replace(/[^A-Z0-9]/g,"")`},
		{adminIcon, "image/svg+xml", 300, "<svg "},
	} {
		resp := ts.get(adminURL + tc.url)
		b := body(resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", tc.url, resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Errorf("%s: Cache-Control %q", tc.url, got)
		}
		if !strings.HasPrefix(resp.Header.Get("Content-Type"), tc.ctPrefix) {
			t.Errorf("%s: Content-Type %q", tc.url, resp.Header.Get("Content-Type"))
		}
		if len(b) > tc.maxLen {
			t.Errorf("%s: len=%d > max=%d", tc.url, len(b), tc.maxLen)
		}
		if !strings.Contains(b, tc.mustHave) {
			t.Errorf("%s: missing %q in %q", tc.url, tc.mustHave, b)
		}
		// Security headers must stay intact on /static/.
		for _, hdr := range []string{
			"Content-Security-Policy",
			"X-Frame-Options",
			"X-Content-Type-Options",
			"Referrer-Policy",
			"Cross-Origin-Opener-Policy",
			"Strict-Transport-Security",
		} {
			if resp.Header.Get(hdr) == "" {
				t.Errorf("%s: missing security header %s", tc.url, hdr)
			}
		}
		// Conditional 304 on hashed admin asset.
		req := httptest.NewRequest("GET", adminURL+tc.url, nil)
		req.Header.Set("If-None-Match", resp.Header.Get("ETag"))
		w := httptest.NewRecorder()
		ts.h.ServeHTTP(w, req)
		if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
			t.Errorf("%s 304: status=%d body=%d", tc.url, w.Code, w.Body.Len())
		}
	}

	// Unhashed admin static asset gets no-cache, missing gets 404 + no-store.
	unhashedAdmin := ts.get(adminURL + "/static/style.css")
	if unhashedAdmin.StatusCode != http.StatusOK || unhashedAdmin.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("admin unhashed CSS: status=%d cc=%q", unhashedAdmin.StatusCode, unhashedAdmin.Header.Get("Cache-Control"))
	}
	missingAdmin := ts.get(adminURL + "/static/does-not-exist.css")
	if missingAdmin.StatusCode != http.StatusNotFound || missingAdmin.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("admin missing static: status=%d cc=%q", missingAdmin.StatusCode, missingAdmin.Header.Get("Cache-Control"))
	}
}

func TestHTMLCompactedAvatarResizedAndContentLength(t *testing.T) {
	ts := newServer(t)
	ctx := context.Background()
	ts.publish(t, "notes", map[string]string{"index.html": "<h1>Notes</h1>"})
	ts.sites.SetVisibility(ctx, "notes", sites.Public)
	ts.publish(t, "draft", map[string]string{"index.html": "draft"})

	// Create session with GitHub avatar URL (no size param).
	token, _, err := ts.sessions.Create(ctx, auth.OwnerProfile{
		DisplayName: "@ajitha",
		AvatarURL:   "https://avatars.githubusercontent.com/u/12345?v=4",
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Cookie{Name: "__Host-shelf_session", Value: token}

	// Check Admin page.
	adminResp := ts.adminGet(c, "/")
	adminHTML := body(adminResp)
	if adminResp.StatusCode != http.StatusOK {
		t.Fatalf("admin home: %d", adminResp.StatusCode)
	}
	if adminResp.Header.Get("Content-Length") != strconv.Itoa(len(adminHTML)) {
		t.Errorf("admin Content-Length %q != %d", adminResp.Header.Get("Content-Length"), len(adminHTML))
	}
	if adminResp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("admin Cache-Control: %q", adminResp.Header.Get("Cache-Control"))
	}
	if !strings.Contains(adminHTML, `src="https://avatars.githubusercontent.com/u/12345?s=56&amp;v=4"`) {
		t.Errorf("avatar URL not resized with s=56:\n%s", adminHTML)
	}
	if strings.Contains(adminHTML, `type="submit"`) {
		t.Error("redundant type=\"submit\" still present in admin HTML")
	}
	if strings.Contains(adminHTML, "\n  ") {
		t.Error("admin HTML still contains template indentation")
	}
	if !strings.Contains(adminHTML, `<code>shelf login</code> has`) {
		t.Error("space after <code> lost in admin HTML")
	}
	if !strings.Contains(adminHTML, `Type <strong>notes</strong> to delete`) {
		t.Error("spaces around <strong> lost in admin HTML")
	}

	// Check Serving Index page (Owner sees both Public and Private with inline space preserved).
	r := httptest.NewRequest("GET", filesURL+"/", nil)
	r.AddCookie(ts.viewCookie(t))
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	idxHTML := w.Body.String()
	if w.Header().Get("Content-Length") != strconv.Itoa(len(idxHTML)) {
		t.Errorf("index Content-Length %q != %d", w.Header().Get("Content-Length"), len(idxHTML))
	}
	if strings.Contains(idxHTML, "\n  ") {
		t.Error("index HTML still contains template indentation")
	}
	if !strings.Contains(idxHTML, `</a> <span class="fine">private</span></span> <time `) {
		t.Errorf("inline spaces lost in index HTML:\n%s", idxHTML)
	}
}

func TestRedirectsHaveZeroBody(t *testing.T) {
	ts := newServer(t)
	ctx := context.Background()
	ts.publish(t, "notes", map[string]string{"index.html": "<h1>Notes</h1>"})
	ts.sites.SetVisibility(ctx, "notes", sites.Public)
	ts.publish(t, "cv", map[string]string{"cv.pdf": "%PDF"})
	ts.sites.SetVisibility(ctx, "cv", sites.Public)

	checkZeroRedirect := func(name string, resp *http.Response, wantStatus int, wantLocPrefix string) {
		t.Helper()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != wantStatus {
			t.Errorf("%s: status=%d, want %d", name, resp.StatusCode, wantStatus)
		}
		if !strings.HasPrefix(resp.Header.Get("Location"), wantLocPrefix) {
			t.Errorf("%s: Location=%q, want prefix %q", name, resp.Header.Get("Location"), wantLocPrefix)
		}
		if len(b) != 0 {
			t.Errorf("%s: body len=%d (%q), want 0", name, len(b), b)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			t.Errorf("%s: unexpected Content-Type %q", name, ct)
		}
	}

	checkZeroRedirect("folder slash redirect", ts.get(filesURL+"/notes"), http.StatusFound, "/notes/")
	checkZeroRedirect("one-file trim slash redirect", ts.get(filesURL+"/cv/"), http.StatusFound, "/cv")
	checkZeroRedirect("serving viewLogin", ts.get(filesURL+"/_shelf/login?return=%2Fnotes%2F"), http.StatusFound, adminURL+"/view?")
	checkZeroRedirect("admin unauthenticated home", ts.get(adminURL+"/"), http.StatusSeeOther, "/login")
	checkZeroRedirect("admin startLogin", ts.get(adminURL+"/auth/github"), http.StatusFound, "https://github.example/authorize")
	checkZeroRedirect("admin cli approve unauthenticated", ts.get(adminURL+"/cli/approve"), http.StatusSeeOther, "/login")

	c, csrf := ts.login(t)
	checkZeroRedirect("admin site action", ts.adminPost(c, adminURL, "/sites/notes/private", url.Values{"csrf": {csrf}}), http.StatusSeeOther, "/")
}

func TestPartialReuploadKeepsETagForUnchangedFiles(t *testing.T) {
	ts := newServer(t)
	ctx := context.Background()
	t1 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	ts.sites.Now = func() time.Time { return t1 }

	cssData := "body { font-family: sans-serif; margin: 0; }\n" + strings.Repeat(".item { color: #333; }\n", 200)
	pngData := "\x89PNG\r\n\x1a\n" + strings.Repeat("binary-image-bytes-", 500)
	ts.publish(t, "blog", map[string]string{
		"index.html":    "<h1>Post v1</h1>",
		"style.css":     cssData,
		"img/photo.png": pngData,
	})
	ts.sites.SetVisibility(ctx, "blog", sites.Public)

	// Initial fetch of all 3 files.
	rIdx1 := ts.get(filesURL + "/blog/")
	rCSS1 := ts.get(filesURL + "/blog/style.css")
	rPNG1 := ts.get(filesURL + "/blog/img/photo.png")

	etagIdx1 := rIdx1.Header.Get("ETag")
	etagCSS1 := rCSS1.Header.Get("ETag")
	etagPNG1 := rPNG1.Header.Get("ETag")
	mod1 := rCSS1.Header.Get("Last-Modified")

	for name, resp := range map[string]*http.Response{"index": rIdx1, "css": rCSS1, "png": rPNG1} {
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s initial: %d", name, resp.StatusCode)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != "" {
			t.Errorf("%s Public Site has Cache-Control %q", name, cc)
		}
		if !regexp.MustCompile(`^"[0-9a-f]{32}"$`).MatchString(resp.Header.Get("ETag")) {
			t.Errorf("%s bad ETag: %q", name, resp.Header.Get("ETag"))
		}
	}
	if etagIdx1 == etagCSS1 || etagCSS1 == etagPNG1 {
		t.Fatalf("distinct files got identical ETags: idx=%s css=%s png=%s", etagIdx1, etagCSS1, etagPNG1)
	}

	// Re-upload at T2 changing ONLY index.html.
	t2 := t1.Add(5 * time.Minute)
	ts.sites.Now = func() time.Time { return t2 }
	ts.publish(t, "blog", map[string]string{
		"index.html":    "<h1>Post v2</h1>",
		"style.css":     cssData,
		"img/photo.png": pngData,
	})

	condGet := func(path, etag, mod string) *http.Response {
		r := httptest.NewRequest("GET", filesURL+path, nil)
		r.Header.Set("If-None-Match", etag)
		r.Header.Set("If-Modified-Since", mod)
		w := httptest.NewRecorder()
		ts.h.ServeHTTP(w, r)
		return w.Result()
	}

	// Changed index.html returns 200 with updated body and new ETag.
	rIdx2 := condGet("/blog/", etagIdx1, mod1)
	if got := body(rIdx2); rIdx2.StatusCode != http.StatusOK || got != "<h1>Post v2</h1>" {
		t.Fatalf("changed index.html: status=%d body=%q", rIdx2.StatusCode, got)
	}
	if rIdx2.Header.Get("ETag") == etagIdx1 {
		t.Error("changed index.html kept old ETag")
	}

	// Unchanged style.css and photo.png return 304 Not Modified with 0 body bytes and exact same ETag.
	rCSS2 := condGet("/blog/style.css", etagCSS1, mod1)
	if b := body(rCSS2); rCSS2.StatusCode != http.StatusNotModified || len(b) != 0 {
		t.Fatalf("unchanged style.css: status=%d bodyLen=%d", rCSS2.StatusCode, len(b))
	}
	if rCSS2.Header.Get("ETag") != etagCSS1 {
		t.Errorf("unchanged style.css ETag changed: %q != %q", rCSS2.Header.Get("ETag"), etagCSS1)
	}

	rPNG2 := condGet("/blog/img/photo.png", etagPNG1, mod1)
	if b := body(rPNG2); rPNG2.StatusCode != http.StatusNotModified || len(b) != 0 {
		t.Fatalf("unchanged photo.png: status=%d bodyLen=%d", rPNG2.StatusCode, len(b))
	}
	if rPNG2.Header.Get("ETag") != etagPNG1 {
		t.Errorf("unchanged photo.png ETag changed: %q != %q", rPNG2.Header.Get("ETag"), etagPNG1)
	}

	// Private Site partial re-upload: Owner gets 304 + no-store; Visitor gets 404 + no-store.
	ts.sites.SetVisibility(ctx, "blog", sites.Private)
	view := ts.viewCookie(t)

	rPrivOwner := httptest.NewRequest("GET", filesURL+"/blog/style.css", nil)
	rPrivOwner.AddCookie(view)
	rPrivOwner.Header.Set("If-None-Match", etagCSS1)
	wPrivOwner := httptest.NewRecorder()
	ts.h.ServeHTTP(wPrivOwner, rPrivOwner)
	if wPrivOwner.Code != http.StatusNotModified || wPrivOwner.Header().Get("Cache-Control") != "no-store" || wPrivOwner.Body.Len() != 0 {
		t.Errorf("private Owner 304: code=%d cc=%q len=%d", wPrivOwner.Code, wPrivOwner.Header().Get("Cache-Control"), wPrivOwner.Body.Len())
	}

	rPrivVisitor := httptest.NewRequest("GET", filesURL+"/blog/style.css", nil)
	rPrivVisitor.Header.Set("If-None-Match", etagCSS1)
	wPrivVisitor := httptest.NewRecorder()
	ts.h.ServeHTTP(wPrivVisitor, rPrivVisitor)
	if wPrivVisitor.Code != http.StatusNotFound || wPrivVisitor.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("private Visitor: code=%d cc=%q", wPrivVisitor.Code, wPrivVisitor.Header().Get("Cache-Control"))
	}
}

func TestMeasureNBRByteSavings(t *testing.T) {
	// Embedded static asset raw vs minified byte counts.
	staticFiles := []struct {
		label string
		path  string
		fn    func([]byte) []byte
	}{
		{"serving/style.css", filepath.Join("..", "serving", "static", "style.css"), assets.MinifyCSS},
		{"serving/favicon.svg", filepath.Join("..", "serving", "static", "favicon.svg"), assets.MinifySVG},
		{"admin/style.css", filepath.Join("..", "admin", "static", "style.css"), assets.MinifyCSS},
		{"admin/cli.js", filepath.Join("..", "admin", "static", "cli.js"), assets.MinifyJS},
		{"admin/favicon.svg", filepath.Join("..", "admin", "static", "favicon.svg"), assets.MinifySVG},
	}
	var rawTotal, minTotal int
	for _, f := range staticFiles {
		raw, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		// Normalize CRLF -> LF so measurements match Linux/Docker builds.
		raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
		min := f.fn(raw)
		if strings.HasSuffix(f.label, ".css") {
			if bytes.Contains(min, []byte("/*")) {
				t.Errorf("%s: comment left in minified CSS", f.label)
			}
			if bytes.Count(min, []byte("{")) != bytes.Count(min, []byte("}")) {
				t.Errorf("%s: unbalanced braces in minified CSS", f.label)
			}
			if bytes.Count(min, []byte("(")) != bytes.Count(min, []byte(")")) {
				t.Errorf("%s: unbalanced parens in minified CSS", f.label)
			}
		}
		rawTotal += len(raw)
		minTotal += len(min)
		t.Logf("asset %-20s raw_lf=%5d B  min=%5d B  saved=%4d B (%.1f%%)",
			f.label, len(raw), len(min), len(raw)-len(min), 100*float64(len(raw)-len(min))/float64(len(raw)))
	}
	t.Logf("asset %-20s raw_lf=%5d B  min=%5d B  saved=%4d B (%.1f%%)",
		"TOTAL", rawTotal, minTotal, rawTotal-minTotal, 100*float64(rawTotal-minTotal)/float64(rawTotal))

	// Redirect comparison: http.Redirect vs assets.Redirect.
	for _, target := range []string{"/notes/", "/login", "https://files-admin.example.com/view?return=%2Fdraft%2F&state=" + strings.Repeat("a", 43)} {
		wOld := httptest.NewRecorder()
		http.Redirect(wOld, httptest.NewRequest("GET", "/x", nil), target, http.StatusFound)
		wNew := httptest.NewRecorder()
		assets.Redirect(wNew, httptest.NewRequest("GET", "/x", nil), target, http.StatusFound)
		oldBytes := wOld.Body.Len() + len("Content-Type: text/html; charset=utf-8\r\n")
		t.Logf("redirect %-40s old_overhead=%3d B (body=%d B + CT)  new=0 B", target[:min(len(target), 40)], oldBytes, wOld.Body.Len())
	}

	// Render realistic Admin page (15 Sites + 3 CLI keys) and Index page (12 Public Sites)
	// and compare uncompacted (LF) template output against compacted response output.
	ts := newServer(t)
	ctx := context.Background()
	for i := 1; i <= 15; i++ {
		p := fmt.Sprintf("site-%02d", i)
		ts.publish(t, p, map[string]string{"index.html": "<h1>" + p + "</h1>"})
		if i <= 12 {
			ts.sites.SetVisibility(ctx, p, sites.Public)
		}
	}
	for i := 1; i <= 3; i++ {
		ts.apiKey(t, fmt.Sprintf("device-%d", i))
	}
	token, sess, _ := ts.sessions.Create(ctx, auth.OwnerProfile{
		DisplayName: "@ajitha",
		AvatarURL:   "https://avatars.githubusercontent.com/u/12345?v=4",
	})
	c := &http.Cookie{Name: "__Host-shelf_session", Value: token}

	renderRaw := func(dir, page string, funcs template.FuncMap, data any) int {
		t.Helper()
		bBase, err := os.ReadFile(filepath.Join("..", dir, "templates", "base.html"))
		if err != nil {
			t.Fatal(err)
		}
		bPage, err := os.ReadFile(filepath.Join("..", dir, "templates", page))
		if err != nil {
			t.Fatal(err)
		}
		bBase = bytes.ReplaceAll(bBase, []byte("\r\n"), []byte("\n"))
		bPage = bytes.ReplaceAll(bPage, []byte("\r\n"), []byte("\n"))
		tmpl := template.Must(template.New("").Funcs(funcs).Parse(string(bBase)))
		template.Must(tmpl.Parse(string(bPage)))
		var buf bytes.Buffer
		if err := tmpl.ExecuteTemplate(&buf, "base", data); err != nil {
			t.Fatal(err)
		}
		return buf.Len()
	}

	allSites, _ := ts.sites.List(ctx)
	var publicSites []sites.Site
	for _, st := range allSites {
		if !st.Archived && st.Visibility == sites.Public {
			publicSites = append(publicSites, st)
		}
	}
	keys, _ := ts.cli.Keys(ctx)
	servingRawFuncs := template.FuncMap{"asset": func(n string) string { return "/_shelf/" + n }}
	adminRawFuncs := template.FuncMap{
		"asset":     func(n string) string { return "/static/" + n },
		"avatarURL": func(s string) string { return s },
		"endsIn":    func(_, _ time.Time) string { return "ends in 30 days" },
		"site": func(p map[string]any, st sites.Site) map[string]any {
			return map[string]any{"Site": st, "FilesURL": p["FilesURL"], "CSRF": p["Session"].(auth.Session).CSRF}
		},
	}

	logHTML := func(label string, before, after int) {
		t.Logf("HTML %-34s raw_lf=%5d B  compact=%5d B  saved=%4d B (%.1f%%)",
			label, before, after, before-after, 100*float64(before-after)/float64(before))
	}

	logHTML("index (12 public sites)",
		renderRaw("serving", "index.html", servingRawFuncs, map[string]any{"Sites": publicSites, "Owner": false, "ViewLoginURL": "/_shelf/login?return=%2F"}),
		len(body(ts.get(filesURL+"/"))))
	logHTML("notfound",
		renderRaw("serving", "notfound.html", servingRawFuncs, map[string]any{"Owner": false, "ViewLoginURL": "/_shelf/login?return=%2Fmissing"}),
		len(body(ts.get(filesURL+"/missing"))))
	logHTML("admin login",
		renderRaw("admin", "login.html", adminRawFuncs, map[string]any{"Error": ""}),
		len(body(ts.get(adminURL+"/login"))))
	logHTML("admin home (15 sites + 3 keys)",
		renderRaw("admin", "sites.html", adminRawFuncs, map[string]any{"Session": sess, "Sites": allSites, "Archived": nil, "Keys": keys, "FilesURL": filesURL, "Now": ts.cli.Now(), "Error": ""}),
		len(body(ts.adminGet(c, "/"))))
	logHTML("admin cli/approve",
		renderRaw("admin", "cli.html", adminRawFuncs, map[string]any{"Step": "code", "CSRF": sess.CSRF}),
		len(body(ts.adminGet(c, "/cli/approve"))))
}

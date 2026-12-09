package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"github.com/kelpikz/shelf/server/internal/sites"
)

func decompressBody(t *testing.T, enc string, raw []byte) []byte {
	t.Helper()
	switch enc {
	case "":
		return raw
	case "br":
		out, err := io.ReadAll(brotli.NewReader(bytes.NewReader(raw)))
		if err != nil {
			t.Fatalf("brotli decode: %v", err)
		}
		return out
	case "zstd":
		dec, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("zstd reader: %v", err)
		}
		defer dec.Close()
		out, err := io.ReadAll(dec)
		if err != nil {
			t.Fatalf("zstd decode: %v", err)
		}
		return out
	case "gzip":
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		defer gr.Close()
		out, err := io.ReadAll(gr)
		if err != nil {
			t.Fatalf("gzip decode: %v", err)
		}
		return out
	default:
		t.Fatalf("unexpected Content-Encoding %q", enc)
		return nil
	}
}

func realisticSiteFiles() map[string]string {
	var htmlBuf strings.Builder
	htmlBuf.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	htmlBuf.WriteString("<title>Shelf Engineering Notes</title>\n")
	htmlBuf.WriteString("<link rel=\"stylesheet\" href=\"css/style.css\">\n")
	htmlBuf.WriteString("<script defer src=\"js/app.js\"></script>\n</head>\n<body>\n<header><nav>")
	htmlBuf.WriteString("<a href=\"/\">Home</a> <a href=\"#architecture\">Architecture</a> <a href=\"#benchmarks\">Benchmarks</a>")
	htmlBuf.WriteString("</nav></header>\n<main>\n")
	for i := 1; i <= 28; i++ {
		fmt.Fprintf(&htmlBuf, "<article id=\"entry-%02d\"><h2>Entry %02d: Static File Delivery</h2>"+
			"<p>Personal Sites hosted on shelf stay fast when responses use modern compression, "+
			"accurate ETags, and clear caching rules across browsers and proxies.</p>"+
			"<pre><code>shelf upload ./dist entry-%02d</code></pre></article>\n", i, i, i)
	}
	htmlBuf.WriteString("</main>\n</body>\n</html>\n")

	var cssBuf strings.Builder
	cssBuf.WriteString(":root { --bg: #fafaf8; --fg: #1c1c1a; --muted: #5c5c56; --accent: #1d4ed8; --border: #e5e5df; }\n")
	cssBuf.WriteString("body { margin: 0; font: 16px/1.6 system-ui, sans-serif; background: var(--bg); color: var(--fg); }\n")
	for i := 1; i <= 45; i++ {
		fmt.Fprintf(&cssBuf, ".section-%02d { max-width: 72ch; margin: %dpx auto; padding: 12px 16px; border-bottom: 1px solid var(--border); }\n"+
			".section-%02d h2 { font-size: 1.25rem; letter-spacing: -0.01em; color: var(--fg); }\n", i, 12+(i%6)*4, i)
	}

	var jsBuf strings.Builder
	jsBuf.WriteString("(() => {\n  'use strict';\n  const state = { filter: '', entries: [] };\n")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&jsBuf, "  function renderCard%02d(item) {\n"+
			"    const el = document.createElement('section');\n"+
			"    el.className = 'section-%02d';\n"+
			"    el.dataset.slug = item.slug || 'entry-%02d';\n"+
			"    el.textContent = `${item.title} (${item.updatedAt}) - ${item.summary}`;\n"+
			"    return el;\n  }\n", i, i, i)
	}
	jsBuf.WriteString("  window.addEventListener('DOMContentLoaded', () => { state.entries.forEach((e, i) => e && i >= 0); });\n})();\n")

	var jsonBuf strings.Builder
	jsonBuf.WriteString("{\"site\":\"notes\",\"posts\":[")
	for i := 1; i <= 35; i++ {
		if i > 1 {
			jsonBuf.WriteByte(',')
		}
		fmt.Fprintf(&jsonBuf, "{\"id\":%d,\"slug\":\"post-%02d\",\"title\":\"Static Hosting Note %02d\","+
			"\"tags\":[\"go\",\"http\",\"compression\",\"shelf\"],\"updated_at\":%d,"+
			"\"summary\":\"Notes on serving static HTML, CSS, JS, JSON, and SVG files efficiently.\"}",
			i, i, i, 1735689600+i*86400)
	}
	jsonBuf.WriteString("]}\n")

	var svgBuf strings.Builder
	svgBuf.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 800 400" width="800" height="400">`)
	svgBuf.WriteString(`<rect width="800" height="400" fill="#fafaf8"/>`)
	for i := range 30 {
		fmt.Fprintf(&svgBuf, `<g transform="translate(%d,%d)"><rect width="60" height="24" rx="4" fill="#1d4ed8" opacity="0.85"/>`+
			`<text x="8" y="16" font-family="monospace" font-size="11" fill="#ffffff">node-%02d</text></g>`,
			20+(i%10)*76, 20+(i/10)*120, i)
	}
	svgBuf.WriteString(`</svg>`)

	// High-entropy PNG bytes (valid 8-byte PNG signature + random payload).
	pngBytes := make([]byte, 0, 8192)
	pngBytes = append(pngBytes, 0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n')
	var ctr [8]byte
	for i := uint64(0); len(pngBytes) < 8192; i++ {
		binary.LittleEndian.PutUint64(ctr[:], i)
		sum := sha256.Sum256(ctr[:])
		pngBytes = append(pngBytes, sum[:]...)
	}

	return map[string]string{
		"index.html":      htmlBuf.String(),
		"css/style.css":   cssBuf.String(),
		"js/app.js":       jsBuf.String(),
		"data/posts.json": jsonBuf.String(),
		"img/diagram.svg": svgBuf.String(),
		"img/photo.png":   string(pngBytes[:8192]),
	}
}

func (ts *testServer) doReq(method, target, acceptEncoding string, headers map[string]string, cookies ...*http.Cookie) (*http.Response, []byte) {
	r := httptest.NewRequest(method, target, nil)
	if acceptEncoding != "" {
		r.Header.Set("Accept-Encoding", acceptEncoding)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	resp := w.Result()
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func TestServerCompressionSiteVisibilities(t *testing.T) {
	ts := newServer(t)
	ctx := context.Background()
	siteFiles := realisticSiteFiles()

	ts.publish(t, "public-site", siteFiles)
	if err := ts.sites.SetVisibility(ctx, "public-site", sites.Public); err != nil {
		t.Fatal(err)
	}
	ts.publish(t, "unlisted-site", siteFiles)
	if err := ts.sites.SetVisibility(ctx, "unlisted-site", sites.Unlisted); err != nil {
		t.Fatal(err)
	}
	ts.publish(t, "private-site", siteFiles)
	viewCookie := ts.viewCookie(t)

	identityETag := func(target string, cookies ...*http.Cookie) string {
		t.Helper()
		resp, _ := ts.doReq("GET", target, "", nil, cookies...)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("identity GET %s: status %d", target, resp.StatusCode)
		}
		etag := resp.Header.Get("ETag")
		if len(etag) < 2 || etag[0] != '"' || etag[len(etag)-1] != '"' {
			t.Fatalf("identity GET %s: unexpected ETag %q", target, etag)
		}
		return etag[1 : len(etag)-1]
	}

	// 1. Public Site: compressible files compress cleanly with br, zstd, gzip; PNG stays raw.
	compressiblePaths := []struct {
		urlPath string
		fileKey string
	}{
		{"/public-site/", "index.html"},
		{"/public-site/css/style.css", "css/style.css"},
		{"/public-site/js/app.js", "js/app.js"},
		{"/public-site/data/posts.json", "data/posts.json"},
		{"/public-site/img/diagram.svg", "img/diagram.svg"},
	}

	for _, tc := range compressiblePaths {
		want := []byte(siteFiles[tc.fileKey])
		baseETag := identityETag(filesURL + tc.urlPath)
		for _, enc := range []string{"br", "zstd", "gzip"} {
			resp, raw := ts.doReq("GET", filesURL+tc.urlPath, enc, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s (%s): status %d", tc.urlPath, enc, resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Encoding"); got != enc {
				t.Fatalf("%s (%s): Content-Encoding = %q", tc.urlPath, enc, got)
			}
			if got := resp.Header.Get("Vary"); got != "Accept-Encoding" {
				t.Fatalf("%s (%s): Vary = %q", tc.urlPath, enc, got)
			}
			if got := resp.Header.Get("Cache-Control"); got != "" {
				t.Fatalf("%s (%s): Public Cache-Control = %q", tc.urlPath, enc, got)
			}
			if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("%s (%s): missing nosniff", tc.urlPath, enc)
			}
			wantETag := `"` + baseETag + `-` + enc + `"`
			if got := resp.Header.Get("ETag"); got != wantETag {
				t.Fatalf("%s (%s): ETag = %q, want %q", tc.urlPath, enc, got, wantETag)
			}
			if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(len(raw)) {
				t.Fatalf("%s (%s): Content-Length = %q, want %d", tc.urlPath, enc, got, len(raw))
			}
			if len(raw) >= len(want) {
				t.Fatalf("%s (%s): compressed %d >= raw %d", tc.urlPath, enc, len(raw), len(want))
			}
			if !bytes.Equal(decompressBody(t, enc, raw), want) {
				t.Fatalf("%s (%s): decompressed bytes mismatch", tc.urlPath, enc)
			}

			// Conditional 304 roundtrip with suffixed ETag.
			cond, condBody := ts.doReq("GET", filesURL+tc.urlPath, enc, map[string]string{"If-None-Match": wantETag})
			if cond.StatusCode != http.StatusNotModified {
				t.Fatalf("%s (%s) 304: status %d", tc.urlPath, enc, cond.StatusCode)
			}
			if len(condBody) != 0 {
				t.Fatalf("%s (%s) 304: body len %d", tc.urlPath, enc, len(condBody))
			}
			if got := cond.Header.Get("ETag"); got != wantETag {
				t.Fatalf("%s (%s) 304: ETag = %q, want %q", tc.urlPath, enc, got, wantETag)
			}
			if got := cond.Header.Get("Vary"); got != "Accept-Encoding" {
				t.Fatalf("%s (%s) 304: Vary = %q", tc.urlPath, enc, got)
			}
		}
	}

	// Public PNG stays uncompressed, unsuffixed ETag, no Vary.
	pngBaseETag := identityETag(filesURL + "/public-site/img/photo.png")
	pngResp, pngRaw := ts.doReq("GET", filesURL+"/public-site/img/photo.png", "gzip, deflate, br, zstd", nil)
	if pngResp.StatusCode != http.StatusOK || pngResp.Header.Get("Content-Encoding") != "" || pngResp.Header.Get("Vary") != "" {
		t.Fatalf("png: %d ce=%q vary=%q", pngResp.StatusCode, pngResp.Header.Get("Content-Encoding"), pngResp.Header.Get("Vary"))
	}
	if pngResp.Header.Get("ETag") != `"`+pngBaseETag+`"` {
		t.Fatalf("png ETag = %q, want %q", pngResp.Header.Get("ETag"), `"`+pngBaseETag+`"`)
	}
	if string(pngRaw) != siteFiles["img/photo.png"] {
		t.Fatal("png body mismatch")
	}

	// HEAD and Range requests bypass compression on Public Site.
	headResp, headBody := ts.doReq("HEAD", filesURL+"/public-site/", "br, zstd, gzip", nil)
	if headResp.StatusCode != http.StatusOK || headResp.Header.Get("Content-Encoding") != "" || len(headBody) != 0 {
		t.Fatalf("HEAD: %d ce=%q len=%d", headResp.StatusCode, headResp.Header.Get("Content-Encoding"), len(headBody))
	}
	rangeResp, rangeBody := ts.doReq("GET", filesURL+"/public-site/", "br, zstd, gzip", map[string]string{"Range": "bytes=0-63"})
	if rangeResp.StatusCode != http.StatusPartialContent || rangeResp.Header.Get("Content-Encoding") != "" || string(rangeBody) != siteFiles["index.html"][:64] {
		t.Fatalf("Range: %d ce=%q len=%d", rangeResp.StatusCode, rangeResp.Header.Get("Content-Encoding"), len(rangeBody))
	}

	// 2. Unlisted Site: compressed + preserves X-Robots-Tag and Cache-Control: no-cache on 200 and 304.
	unBaseETag := identityETag(filesURL + "/unlisted-site/")
	unResp, unRaw := ts.doReq("GET", filesURL+"/unlisted-site/", "gzip, deflate, br, zstd", nil)
	if unResp.StatusCode != http.StatusOK || unResp.Header.Get("Content-Encoding") != "br" {
		t.Fatalf("unlisted: %d ce=%q", unResp.StatusCode, unResp.Header.Get("Content-Encoding"))
	}
	if unResp.Header.Get("X-Robots-Tag") != "noindex" || unResp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("unlisted headers: robots=%q cc=%q", unResp.Header.Get("X-Robots-Tag"), unResp.Header.Get("Cache-Control"))
	}
	if !bytes.Equal(decompressBody(t, "br", unRaw), []byte(siteFiles["index.html"])) {
		t.Fatal("unlisted body mismatch")
	}
	unETag := `"` + unBaseETag + `-br"`
	if unResp.Header.Get("ETag") != unETag {
		t.Fatalf("unlisted ETag = %q, want %q", unResp.Header.Get("ETag"), unETag)
	}
	un304, _ := ts.doReq("GET", filesURL+"/unlisted-site/", "br", map[string]string{"If-None-Match": unETag})
	if un304.StatusCode != http.StatusNotModified || un304.Header.Get("X-Robots-Tag") != "noindex" || un304.Header.Get("Cache-Control") != "no-cache" || un304.Header.Get("ETag") != unETag {
		t.Fatalf("unlisted 304: %d headers=%v", un304.StatusCode, un304.Header)
	}

	// 3. Private Site: Owner gets compressed 200 + 304 with no-store; Visitor gets compressed 404.
	privBaseETag := identityETag(filesURL+"/private-site/", viewCookie)
	privResp, privRaw := ts.doReq("GET", filesURL+"/private-site/", "gzip, deflate, br, zstd", nil, viewCookie)
	if privResp.StatusCode != http.StatusOK || privResp.Header.Get("Content-Encoding") != "br" {
		t.Fatalf("private owner: %d ce=%q", privResp.StatusCode, privResp.Header.Get("Content-Encoding"))
	}
	if privResp.Header.Get("Cache-Control") != "no-store" || privResp.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" || privResp.Header.Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("private headers missing: %v", privResp.Header)
	}
	if !bytes.Equal(decompressBody(t, "br", privRaw), []byte(siteFiles["index.html"])) {
		t.Fatal("private body mismatch")
	}
	privETag := `"` + privBaseETag + `-br"`
	if privResp.Header.Get("ETag") != privETag {
		t.Fatalf("private ETag = %q, want %q", privResp.Header.Get("ETag"), privETag)
	}
	priv304, _ := ts.doReq("GET", filesURL+"/private-site/", "br", map[string]string{"If-None-Match": privETag}, viewCookie)
	if priv304.StatusCode != http.StatusNotModified || priv304.Header.Get("Cache-Control") != "no-store" || priv304.Header.Get("ETag") != privETag {
		t.Fatalf("private 304: %d headers=%v", priv304.StatusCode, priv304.Header)
	}

	visitor404, visitor404Raw := ts.doReq("GET", filesURL+"/private-site/", "br", nil)
	if visitor404.StatusCode != http.StatusNotFound || visitor404.Header.Get("Content-Encoding") != "br" || visitor404.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("private visitor 404: %d ce=%q cc=%q", visitor404.StatusCode, visitor404.Header.Get("Content-Encoding"), visitor404.Header.Get("Cache-Control"))
	}
	if !strings.Contains(string(decompressBody(t, "br", visitor404Raw)), "Not found") && !strings.Contains(string(decompressBody(t, "br", visitor404Raw)), "/_shelf/login") {
		t.Fatal("private visitor 404 decoded body unexpected")
	}
}

func TestServerCompressionIndexAdminAndAPI(t *testing.T) {
	ts := newServer(t)
	ctx := context.Background()
	siteFiles := realisticSiteFiles()

	for i := 1; i <= 15; i++ {
		slug := fmt.Sprintf("site-%02d", i)
		if i == 1 {
			ts.publish(t, slug, siteFiles)
		} else {
			ts.publish(t, slug, map[string]string{"index.html": fmt.Sprintf("<h1>Site %02d</h1>", i)})
		}
		switch {
		case i <= 10:
			if err := ts.sites.SetVisibility(ctx, slug, sites.Public); err != nil {
				t.Fatal(err)
			}
		case i <= 12:
			if err := ts.sites.SetVisibility(ctx, slug, sites.Unlisted); err != nil {
				t.Fatal(err)
			}
		case i == 15:
			if err := ts.sites.SetArchived(ctx, slug, true); err != nil {
				t.Fatal(err)
			}
		}
	}

	adminCookie, _ := ts.login(t)
	viewCookie := ts.viewCookie(t)
	apiKey := ts.apiKey(t, "work-laptop")
	_ = ts.apiKey(t, "home-desktop")

	type target struct {
		name    string
		url     string
		headers map[string]string
		cookies []*http.Cookie
		check   func(t *testing.T, resp *http.Response, decoded []byte)
	}

	targets := []target{
		{
			name: "Site index.html",
			url:  filesURL + "/site-01/",
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if string(decoded) != siteFiles["index.html"] {
					t.Fatal("site index.html mismatch")
				}
			},
		},
		{
			name: "Site css/style.css",
			url:  filesURL + "/site-01/css/style.css",
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if string(decoded) != siteFiles["css/style.css"] {
					t.Fatal("site css mismatch")
				}
			},
		},
		{
			name: "Site js/app.js",
			url:  filesURL + "/site-01/js/app.js",
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if string(decoded) != siteFiles["js/app.js"] {
					t.Fatal("site js mismatch")
				}
			},
		},
		{
			name: "Site data/posts.json",
			url:  filesURL + "/site-01/data/posts.json",
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if string(decoded) != siteFiles["data/posts.json"] {
					t.Fatal("site json mismatch")
				}
			},
		},
		{
			name: "Site img/diagram.svg",
			url:  filesURL + "/site-01/img/diagram.svg",
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if string(decoded) != siteFiles["img/diagram.svg"] {
					t.Fatal("site svg mismatch")
				}
			},
		},
		{
			name: "Index page (Visitor)",
			url:  filesURL + "/",
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if resp.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("index missing no-store")
				}
				if !strings.Contains(string(decoded), `href="/site-01/"`) || strings.Contains(string(decoded), "/site-11/") {
					t.Fatal("index page content mismatch")
				}
			},
		},
		{
			name:    "Index page (Owner)",
			url:     filesURL + "/",
			cookies: []*http.Cookie{viewCookie},
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if !strings.Contains(string(decoded), `href="/site-13/"`) {
					t.Fatal("owner index missing private site")
				}
			},
		},
		{
			name: "Serving /_shelf/style.css",
			url:  filesURL + "/_shelf/style.css",
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if resp.Header.Get("Cache-Control") != "no-cache" {
					t.Fatalf("serving css Cache-Control = %q", resp.Header.Get("Cache-Control"))
				}
			},
		},
		{
			name:    "Admin page /",
			url:     adminURL + "/",
			cookies: []*http.Cookie{adminCookie},
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-Frame-Options") != "DENY" || resp.Header.Get("Strict-Transport-Security") == "" {
					t.Fatalf("admin security headers missing: %v", resp.Header)
				}
				if !strings.Contains(string(decoded), "site-01") || !strings.Contains(string(decoded), "work-laptop") {
					t.Fatal("admin page content mismatch")
				}
			},
		},
		{
			name: "Admin /static/style.css",
			url:  adminURL + "/static/style.css",
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
					t.Fatal("admin static missing nosniff")
				}
			},
		},
		{
			name:    "API GET /api/v1/sites?all=true",
			url:     adminURL + "/api/v1/sites?all=true",
			headers: map[string]string{"Authorization": "Bearer " + apiKey},
			check: func(t *testing.T, resp *http.Response, decoded []byte) {
				if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
					t.Fatalf("api headers missing: %v", resp.Header)
				}
				var list []map[string]any
				if err := json.Unmarshal(decoded, &list); err != nil || len(list) != 15 {
					t.Fatalf("api sites decode: err=%v len=%d", err, len(list))
				}
			},
		},
	}

	var totalRaw, totalBr, totalZstd, totalGzip int
	for _, tc := range targets {
		_, rawBytes := ts.doReq("GET", tc.url, "", tc.headers, tc.cookies...)
		rawLen := len(rawBytes)
		totalRaw += rawLen

		sizes := map[string]int{}
		for _, enc := range []string{"br", "zstd", "gzip"} {
			resp, comp := ts.doReq("GET", tc.url, enc, tc.headers, tc.cookies...)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s (%s): status %d", tc.name, enc, resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Encoding"); got != enc {
				t.Fatalf("%s (%s): Content-Encoding = %q, want %q", tc.name, enc, got, enc)
			}
			if got := resp.Header.Get("Vary"); got != "Accept-Encoding" {
				t.Fatalf("%s (%s): Vary = %q", tc.name, enc, got)
			}
			if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(len(comp)) {
				t.Fatalf("%s (%s): Content-Length = %q, want %d", tc.name, enc, got, len(comp))
			}
			decoded := decompressBody(t, enc, comp)
			if !bytes.Equal(decoded, rawBytes) {
				t.Fatalf("%s (%s): decoded != raw", tc.name, enc)
			}
			tc.check(t, resp, decoded)
			sizes[enc] = len(comp)
		}

		totalBr += sizes["br"]
		totalZstd += sizes["zstd"]
		totalGzip += sizes["gzip"]

		pct := func(n int) float64 { return 100.0 * float64(rawLen-n) / float64(rawLen) }
		t.Logf("%-32s raw=%6d B | br=%5d B (-%5.1f%%) | zstd=%5d B (-%5.1f%%) | gzip=%5d B (-%5.1f%%)",
			tc.name, rawLen,
			sizes["br"], pct(sizes["br"]),
			sizes["zstd"], pct(sizes["zstd"]),
			sizes["gzip"], pct(sizes["gzip"]))
	}

	pct := func(n int) float64 { return 100.0 * float64(totalRaw-n) / float64(totalRaw) }
	t.Logf("%-32s raw=%6d B | br=%5d B (-%5.1f%%) | zstd=%5d B (-%5.1f%%) | gzip=%5d B (-%5.1f%%)",
		"TOTAL", totalRaw,
		totalBr, pct(totalBr),
		totalZstd, pct(totalZstd),
		totalGzip, pct(totalGzip))

	if totalBr >= totalRaw || totalZstd >= totalRaw || totalGzip >= totalRaw {
		t.Fatalf("expected byte savings: raw=%d br=%d zstd=%d gzip=%d", totalRaw, totalBr, totalZstd, totalGzip)
	}
}

func TestServerCompressionOverRealTCPAndUploadDeadlines(t *testing.T) {
	ts := newServer(t)
	ctx := context.Background()
	siteFiles := realisticSiteFiles()
	ts.publish(t, "live", siteFiles)
	if err := ts.sites.SetVisibility(ctx, "live", sites.Public); err != nil {
		t.Fatal(err)
	}
	key := ts.apiKey(t, "tcp-client")

	srv := httptest.NewServer(ts.h)
	defer srv.Close()

	client := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
		Timeout:   5 * time.Second,
	}

	// Real TCP GET with browser-like Accept-Encoding negotiates br and returns exact Content-Length.
	req, err := http.NewRequest("GET", srv.URL+"/live/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "files.example.com"
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	wireBody, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "br" {
		t.Fatalf("TCP GET: %d ce=%q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	if resp.ContentLength != int64(len(wireBody)) {
		t.Fatalf("TCP GET ContentLength = %d, wire bytes = %d", resp.ContentLength, len(wireBody))
	}
	if string(decompressBody(t, "br", wireBody)) != siteFiles["index.html"] {
		t.Fatal("TCP GET decoded mismatch")
	}

	// Real TCP upload through compress.Middleware verifies ResponseController deadlines (Unwrap) work.
	archive := tarGz(t, map[string]string{"index.html": "<h1>Uploaded over TCP</h1>"})
	upReq, err := http.NewRequest("PUT", srv.URL+"/api/v1/sites/uploaded?kind=folder", archive)
	if err != nil {
		t.Fatal(err)
	}
	upReq.Host = "files-admin.example.com"
	upReq.Header.Set("Authorization", "Bearer "+key)
	upReq.Header.Set("Content-Type", "application/gzip")
	upReq.Header.Set("Accept-Encoding", "gzip, br, zstd")
	upResp, err := client.Do(upReq)
	if err != nil {
		t.Fatal(err)
	}
	upWire, err := io.ReadAll(upResp.Body)
	upResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if upResp.StatusCode != http.StatusOK {
		t.Fatalf("TCP upload: %d %s", upResp.StatusCode, string(upWire))
	}
	decodedUp := decompressBody(t, upResp.Header.Get("Content-Encoding"), upWire)
	var siteResp struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(decodedUp, &siteResp); err != nil || siteResp.Path != "uploaded" || siteResp.Kind != "folder" {
		t.Fatalf("TCP upload response: err=%v body=%s", err, string(decodedUp))
	}
}

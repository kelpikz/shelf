package assets

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func TestMinifyCSS(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "comments and whitespace",
			in:   "/* header */\nbody {\n  margin: 0;\n  color: var(--text);\n}\n",
			want: "body{margin:0;color:var(--text)}",
		},
		{
			name: "media query and custom properties",
			in:   "@media (prefers-color-scheme: dark) {\n  :root {\n    --bg: #121212;\n    --shadow: 0 1px 2px rgb(0 0 0 / 0.3), 0 8px 24px rgb(0 0 0 / 0.35);\n  }\n}\n",
			want: "@media (prefers-color-scheme:dark){:root{--bg:#121212;--shadow:0 1px 2px rgb(0 0 0 / 0.3),0 8px 24px rgb(0 0 0 / 0.35)}}",
		},
		{
			name: "media query and combinator keeps space before paren",
			in:   "@media screen and (min-width: 600px) and (max-width: 900px) { .a { width: 100%; } }",
			want: "@media screen and (min-width:600px) and (max-width:900px){.a{width:100%}}",
		},
		{
			name: "calc preserves operator spaces",
			in:   ".box { width: calc(100% - 20px); height: calc(50vh + 10px); }",
			want: ".box{width:calc(100% - 20px);height:calc(50vh + 10px)}",
		},
		{
			name: "quoted strings preserved",
			in:   `body { font-family: "Segoe UI", 'a /* not comment */ b', sans-serif; content: "x: y; {z}"; }`,
			want: `body{font-family:"Segoe UI",'a /* not comment */ b',sans-serif;content:"x: y; {z}"}`,
		},
		{
			name: "descendant selectors and child combinator",
			in:   ".login .brand > span, .sites li:first-child { color: red; }\ndiv :hover { opacity: 0.5; }",
			want: ".login .brand>span,.sites li:first-child{color:red}div :hover{opacity:0.5}",
		},
		{
			name: "comment between tokens keeps separator space",
			in:   "a { border: 1px/*sep*/solid red; }",
			want: "a{border:1px solid red}",
		},
		{
			name: "empty custom property space preserved",
			in:   ":root { --empty: ; --other: 1px; }",
			want: ":root{--empty: ;--other:1px}",
		},
		{
			name: "url preserved",
			in:   `.bg { background: url( https://example.com/a/*b*/.png ); }`,
			want: `.bg{background:url(https://example.com/a/*b*/.png)}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(MinifyCSS([]byte(tt.in))); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestMinifyJS(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "cli.js pattern with comments and regex",
			in: `// Formats the CLI code as XXXX-XXXX while the Owner types.
const input = document.getElementById("code");
if (input) {
  input.addEventListener("input", () => {
    const raw = input.value.toUpperCase().replace(/[^A-Z0-9]/g, "").slice(0, 8);
    input.value = raw.length > 4 ? raw.slice(0, 4) + "-" + raw.slice(4) : raw;
  });
}
`,
			want: `const input=document.getElementById("code");if(input){input.addEventListener("input",()=>{const raw=input.value.toUpperCase().replace(/[^A-Z0-9]/g,"").slice(0,8);input.value=raw.length>4?raw.slice(0,4)+"-"+raw.slice(4):raw;});}`,
		},
		{
			name: "preserves strings and template literals",
			in:   "const u = \"https://example.com // keep\";\nconst t = `line 1 // keep\n  line 2`;\n",
			want: "const u=\"https://example.com // keep\";const t=`line 1 // keep\n  line 2`;",
		},
		{
			name: "preserves ASI newlines without semicolons",
			in:   "const a = 1\nconst b = 2\nreturn\na + b\n",
			want: "const a=1\nconst b=2\nreturn\na+b",
		},
		{
			name: "preserves operator separation for plus and minus",
			in:   "const x = a + +b;\nconst y = a - -b;\nconst z = a / /re/.source.length;\n",
			want: "const x=a+ +b;const y=a- -b;const z=a/ /re/.source.length;",
		},
		{
			name: "regex with escaped slash and char class vs division",
			in:   "const re = /a\\/b[/]c/gi; const q = (a + b) / c; // comment\n",
			want: "const re=/a\\/b[/]c/gi;const q=(a+b)/c;",
		},
		{
			name: "block comment with newline preserves ASI",
			in:   "const a = 1/* multi\nline */const b = 2\n",
			want: "const a=1\nconst b=2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(MinifyJS([]byte(tt.in))); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestMinifySVG(t *testing.T) {
	in := "<!-- icon -->\n<svg xmlns=\"http://www.w3.org/2000/svg\"  viewBox=\"0 0 24 24\" >\n  <rect x=\"4\" y=\"4\" width=\"3\" height=\"13\" />\n  <text>  Keep  spaces </text>\n</svg>\n"
	want := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="4" y="4" width="3" height="13"/><text>  Keep  spaces </text></svg>`
	if got := string(MinifySVG([]byte(in))); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestCompactHTML(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "strips block indentation and keeps inline spaces",
			in:   "<!doctype html>\n<html lang=\"en\">\n<head>\n  <meta charset=\"utf-8\">\n  <title>shelf</title>\n</head>\n<body>\n  <ul>\n    <li><span><a href=\"/a/\">a</a> <span class=\"fine\">private</span></span> <time>2 Jan 2006</time></li>\n  </ul>\n</body>\n</html>\n",
			want: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>shelf</title></head><body><ul><li><span><a href="/a/">a</a> <span class="fine">private</span></span> <time>2 Jan 2006</time></li></ul></body></html>`,
		},
		{
			name: "preserves spaces around strong and code",
			in:   "<p class=\"muted\">Each computer that ran <code>  shelf   login  </code> has a key.</p>\n<label>Type <strong>notes</strong> to delete it</label>\n",
			want: `<p class="muted">Each computer that ran <code>  shelf   login  </code> has a key.</p><label>Type <strong>notes</strong> to delete it</label>`,
		},
		{
			name: "preserves pre textarea script style",
			in:   "<pre>\n  line 1\n    line 2\n</pre>\n<textarea>  a\n  b  </textarea>\n<script>\n  const s = '  hi  ';\n</script>\n<style>\n  .a { content: '  x  '; }\n</style>",
			want: "<pre>\n  line 1\n    line 2\n</pre><textarea>  a\n  b  </textarea><script>\n  const s = '  hi  ';\n</script><style>\n  .a { content: '  x  '; }\n</style>",
		},
		{
			name: "compacts multiline tag attributes and strips comments",
			in:   "<!-- comment -->\n<form method=\"post\">\n  <input type=\"hidden\" name=\"csrf\" value=\"tok-123\">\n  <input id=\"code\" name=\"code\"\n    autocomplete=\"off\" spellcheck=\"false\">\n</form>\n",
			want: `<form method="post"><input type="hidden" name="csrf" value="tok-123"> <input id="code" name="code" autocomplete="off" spellcheck="false"></form>`,
		},
		{
			name: "keeps space before slash on unquoted attribute value",
			in:   `<input value=foo />`,
			want: `<input value=foo />`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(CompactHTML([]byte(tt.in))); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestBundleServesHashedAndUnhashedAssets(t *testing.T) {
	fsys := fstest.MapFS{
		"style.css":   {Data: []byte("/* comment */\nbody {\n  color: red;\n}\n")},
		"cli.js":      {Data: []byte("// note\nconst a = 1;\n")},
		"favicon.svg": {Data: []byte("<svg viewBox=\"0 0 24 24\">\n  <rect x=\"1\" y=\"1\" />\n</svg>\n")},
	}
	b := MustBundle(fsys, "/static/")

	cssURL := b.URL("style.css")
	if !regexp.MustCompile(`^/static/style\.[0-9a-f]{8}\.css$`).MatchString(cssURL) {
		t.Fatalf("unexpected hashed css URL: %q", cssURL)
	}
	if got := b.URL("missing.css"); got != "/static/missing.css" {
		t.Errorf("unknown fallback URL: got %q", got)
	}

	// Hashed asset: immutable cache, strong ETag, minified body, exact Content-Length.
	w := httptest.NewRecorder()
	b.ServeHTTP(w, httptest.NewRequest("GET", cssURL, nil))
	resp := w.Result()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hashed status: %d", resp.StatusCode)
	}
	if string(body) != "body{color:red}" {
		t.Errorf("hashed body: %q", body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("hashed Cache-Control: %q", got)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/css; charset=utf-8" {
		t.Errorf("hashed Content-Type: %q", got)
	}
	if got := resp.Header.Get("Content-Length"); got != "15" {
		t.Errorf("hashed Content-Length: %q", got)
	}
	etag := resp.Header.Get("ETag")
	if !regexp.MustCompile(`^"[0-9a-f]{16}"$`).MatchString(etag) {
		t.Fatalf("hashed ETag: %q", etag)
	}

	// Conditional GET with matching ETag returns 304 Not Modified with 0 bytes.
	req304 := httptest.NewRequest("GET", cssURL, nil)
	req304.Header.Set("If-None-Match", etag)
	w304 := httptest.NewRecorder()
	b.ServeHTTP(w304, req304)
	if w304.Code != http.StatusNotModified || w304.Body.Len() != 0 {
		t.Errorf("304: status=%d body=%d", w304.Code, w304.Body.Len())
	}

	// Original unhashed path: backward compatible, Cache-Control: no-cache, same strong ETag.
	wOrig := httptest.NewRecorder()
	b.ServeHTTP(wOrig, httptest.NewRequest("GET", "/static/style.css", nil))
	if wOrig.Code != http.StatusOK || wOrig.Body.String() != "body{color:red}" {
		t.Fatalf("unhashed: status=%d body=%q", wOrig.Code, wOrig.Body.String())
	}
	if got := wOrig.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("unhashed Cache-Control: %q", got)
	}
	if got := wOrig.Header().Get("ETag"); got != etag {
		t.Errorf("unhashed ETag %q != hashed ETag %q", got, etag)
	}

	// Unhashed conditional GET -> 304.
	reqOrig304 := httptest.NewRequest("GET", "/static/style.css", nil)
	reqOrig304.Header.Set("If-None-Match", etag)
	wOrig304 := httptest.NewRecorder()
	b.ServeHTTP(wOrig304, reqOrig304)
	if wOrig304.Code != http.StatusNotModified || wOrig304.Body.Len() != 0 {
		t.Errorf("unhashed 304: status=%d body=%d", wOrig304.Code, wOrig304.Body.Len())
	}

	// JS and SVG Content-Type and minification.
	wJS := httptest.NewRecorder()
	b.ServeHTTP(wJS, httptest.NewRequest("GET", b.URL("cli.js"), nil))
	if wJS.Body.String() != "const a=1;" || !strings.HasPrefix(wJS.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("js: ct=%q body=%q", wJS.Header().Get("Content-Type"), wJS.Body.String())
	}
	wSVG := httptest.NewRecorder()
	b.ServeHTTP(wSVG, httptest.NewRequest("GET", b.URL("favicon.svg"), nil))
	if wSVG.Body.String() != `<svg viewBox="0 0 24 24"><rect x="1" y="1"/></svg>` || wSVG.Header().Get("Content-Type") != "image/svg+xml" {
		t.Errorf("svg: ct=%q body=%q", wSVG.Header().Get("Content-Type"), wSVG.Body.String())
	}

	// Missing asset returns 404 with no-store.
	w404 := httptest.NewRecorder()
	b.ServeHTTP(w404, httptest.NewRequest("GET", "/static/nope.css", nil))
	if w404.Code != http.StatusNotFound || w404.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("404: status=%d cc=%q", w404.Code, w404.Header().Get("Cache-Control"))
	}
}

func TestRedirectZeroBody(t *testing.T) {
	tests := []struct {
		name    string
		reqPath string
		to      string
		status  int
		wantLoc string
	}{
		{"root relative", "/notes", "/notes/", http.StatusFound, "/notes/"},
		{"with query", "/sites/a/delete", "/?error=confirm", http.StatusSeeOther, "/?error=confirm"},
		{"absolute URL", "/auth/github", "https://github.example/authorize?state=abc", http.StatusFound, "https://github.example/authorize?state=abc"},
		{"relative path", "/dir/old", "new?x=1", http.StatusFound, "/dir/new?x=1"},
		{"parent relative", "/a/b/c", "../d/", http.StatusFound, "/a/d/"},
		{"non-ASCII escaped", "/", "/café", http.StatusFound, "/caf%C3%A9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", tt.reqPath, nil)
			Redirect(w, r, tt.to, tt.status)
			resp := w.Result()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tt.status {
				t.Errorf("status: got %d, want %d", resp.StatusCode, tt.status)
			}
			if got := resp.Header.Get("Location"); got != tt.wantLoc {
				t.Errorf("Location: got %q, want %q", got, tt.wantLoc)
			}
			if len(body) != 0 {
				t.Errorf("expected 0 body bytes, got %d (%q)", len(body), body)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "" {
				t.Errorf("expected no Content-Type, got %q", ct)
			}
		})
	}
}

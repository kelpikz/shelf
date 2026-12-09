package compress

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func decompress(t *testing.T, enc string, data []byte) []byte {
	t.Helper()
	switch enc {
	case "":
		return data
	case encodingBrotli:
		out, err := io.ReadAll(brotli.NewReader(bytes.NewReader(data)))
		if err != nil {
			t.Fatalf("brotli decode: %v", err)
		}
		return out
	case encodingZstd:
		dec, err := zstd.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("zstd reader: %v", err)
		}
		defer dec.Close()
		out, err := io.ReadAll(dec)
		if err != nil {
			t.Fatalf("zstd decode: %v", err)
		}
		return out
	case encodingGzip:
		gr, err := gzip.NewReader(bytes.NewReader(data))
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
		t.Fatalf("unknown encoding %q", enc)
		return nil
	}
}

func deterministicText(size int) []byte {
	const sample = "<html><head><title>Shelf Static Site</title><link rel=\"stylesheet\" href=\"/css/style.css\"></head>" +
		"<body><main><article><h1>Notes on Static Hosting</h1><p>This paragraph repeats structured markup and English text for realistic compression behavior.</p></article></main></body></html>\n"
	var buf bytes.Buffer
	buf.Grow(size)
	for buf.Len() < size {
		buf.WriteString(sample)
	}
	return buf.Bytes()[:size]
}

func highEntropyBytes(size int) []byte {
	out := make([]byte, 0, size)
	var ctr [8]byte
	for i := uint64(0); len(out) < size; i++ {
		binary.LittleEndian.PutUint64(ctr[:], i)
		sum := sha256.Sum256(ctr[:])
		out = append(out, sum[:]...)
	}
	return out[:size]
}

func TestNegotiateEncoding(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		headers map[string][]string
		want    string
	}{
		{
			name: "missing header",
			want: "",
		},
		{
			name:    "all supported prefers br over zstd over gzip",
			headers: map[string][]string{"Accept-Encoding": {"gzip, deflate, br, zstd"}},
			want:    "br",
		},
		{
			name:    "zstd preferred over gzip",
			headers: map[string][]string{"Accept-Encoding": {"gzip, zstd"}},
			want:    "zstd",
		},
		{
			name:    "gzip only",
			headers: map[string][]string{"Accept-Encoding": {"gzip"}},
			want:    "gzip",
		},
		{
			name:    "x-gzip alias",
			headers: map[string][]string{"Accept-Encoding": {"x-gzip"}},
			want:    "gzip",
		},
		{
			name:    "highest q wins over preference order",
			headers: map[string][]string{"Accept-Encoding": {"br;q=0.5, zstd;q=0.8, gzip;q=0.9"}},
			want:    "gzip",
		},
		{
			name:    "zstd higher q than br",
			headers: map[string][]string{"Accept-Encoding": {"br;q=0.5, zstd;q=0.8"}},
			want:    "zstd",
		},
		{
			name:    "q=0 refuses br",
			headers: map[string][]string{"Accept-Encoding": {"br;q=0, gzip;q=0.5"}},
			want:    "gzip",
		},
		{
			name:    "wildcard selects br",
			headers: map[string][]string{"Accept-Encoding": {"*"}},
			want:    "br",
		},
		{
			name:    "explicit br q=0 overrides wildcard",
			headers: map[string][]string{"Accept-Encoding": {"br;q=0, *;q=0.5"}},
			want:    "zstd",
		},
		{
			name:    "wildcard q=0 refuses all",
			headers: map[string][]string{"Accept-Encoding": {"*;q=0"}},
			want:    "",
		},
		{
			name:    "identity preferred over gzip",
			headers: map[string][]string{"Accept-Encoding": {"identity;q=1.0, gzip;q=0.5"}},
			want:    "",
		},
		{
			name:    "equal identity and gzip picks gzip",
			headers: map[string][]string{"Accept-Encoding": {"identity;q=0.5, gzip;q=0.5"}},
			want:    "gzip",
		},
		{
			name:    "multiple Accept-Encoding headers",
			headers: map[string][]string{"Accept-Encoding": {"gzip", "br"}},
			want:    "br",
		},
		{
			name:    "case insensitive codings and q param",
			headers: map[string][]string{"Accept-Encoding": {"ZSTD;Q=0.9, BR;q=0.8"}},
			want:    "zstd",
		},
		{
			name:    "invalid q values are ignored",
			headers: map[string][]string{"Accept-Encoding": {"br;q=abc, zstd;q=1.5, gzip;q=0.5"}},
			want:    "gzip",
		},
		{
			name:    "unsupported deflate only",
			headers: map[string][]string{"Accept-Encoding": {"deflate"}},
			want:    "",
		},
		{
			name:    "HEAD bypasses compression",
			method:  http.MethodHead,
			headers: map[string][]string{"Accept-Encoding": {"br, zstd, gzip"}},
			want:    "",
		},
		{
			name:    "Range bypasses compression",
			headers: map[string][]string{"Accept-Encoding": {"br, zstd, gzip"}, "Range": {"bytes=0-99"}},
			want:    "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			r := httptest.NewRequest(method, "https://files.example.com/site/", nil)
			for k, vs := range tc.headers {
				for _, v := range vs {
					r.Header.Add(k, v)
				}
			}
			if got := negotiateEncoding(r); got != tc.want {
				t.Errorf("negotiateEncoding() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRoundtripAllEncodingsBuffered(t *testing.T) {
	payload := deterministicText(8192)
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("ETag", `"v1"`)
		w.Write(payload)
	}))

	for _, enc := range []string{"br", "zstd", "gzip"} {
		t.Run(enc, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "https://files.example.com/site/", nil)
			r.Header.Set("Accept-Encoding", enc)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			resp := w.Result()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d", resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Encoding"); got != enc {
				t.Fatalf("Content-Encoding = %q, want %q", got, enc)
			}
			if got := resp.Header.Get("Vary"); got != "Accept-Encoding" {
				t.Fatalf("Vary = %q, want Accept-Encoding", got)
			}
			if got := resp.Header.Get("ETag"); got != `"v1-`+enc+`"` {
				t.Fatalf("ETag = %q, want %q", got, `"v1-`+enc+`"`)
			}
			raw := w.Body.Bytes()
			if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(raw)) {
				t.Fatalf("Content-Length = %q, want %d", cl, len(raw))
			}
			if len(raw) >= len(payload) {
				t.Fatalf("compressed size %d not smaller than raw %d", len(raw), len(payload))
			}
			decoded := decompress(t, enc, raw)
			if !bytes.Equal(decoded, payload) {
				t.Fatalf("roundtrip mismatch for %s", enc)
			}
		})
	}
}

func TestLargeStreamingBeyond64KiB(t *testing.T) {
	payload := deterministicText(128 << 10) // 128 KiB > 64 KiB buffer

	for _, knownLength := range []bool{false, true} {
		name := "chunked"
		if knownLength {
			name = "known-length"
		}
		t.Run(name, func(t *testing.T) {
			h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/javascript")
				w.Header().Set("ETag", `"big"`)
				if knownLength {
					w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				}
				w.WriteHeader(http.StatusOK)
				// Write in 16 KiB chunks to exercise pending -> streaming transition.
				for off := 0; off < len(payload); off += 16 << 10 {
					end := min(off+(16<<10), len(payload))
					if _, err := w.Write(payload[off:end]); err != nil {
						t.Errorf("write error: %v", err)
						return
					}
				}
			}))

			for _, enc := range []string{"br", "zstd", "gzip"} {
				r := httptest.NewRequest(http.MethodGet, "https://files.example.com/app.js", nil)
				r.Header.Set("Accept-Encoding", enc)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)

				resp := w.Result()
				if got := resp.Header.Get("Content-Encoding"); got != enc {
					t.Fatalf("%s: Content-Encoding = %q", enc, got)
				}
				if cl := resp.Header.Get("Content-Length"); cl != "" {
					t.Fatalf("%s: streaming response kept Content-Length = %q", enc, cl)
				}
				if got := resp.Header.Get("ETag"); got != `"big-`+enc+`"` {
					t.Fatalf("%s: ETag = %q", enc, got)
				}
				if got := resp.Header.Get("Vary"); got != "Accept-Encoding" {
					t.Fatalf("%s: Vary = %q", enc, got)
				}
				decoded := decompress(t, enc, w.Body.Bytes())
				if !bytes.Equal(decoded, payload) {
					t.Fatalf("%s: decoded body mismatch", enc)
				}
			}
		})
	}
}

func TestCompressibleAndIncompressibleTypes(t *testing.T) {
	compressible := []string{
		"text/html; charset=utf-8",
		"text/css",
		"text/plain",
		"application/javascript",
		"application/json",
		"application/xml",
		"application/xhtml+xml",
		"image/svg+xml",
		"application/wasm",
		"application/manifest+json",
		"font/ttf",
		"font/otf",
		"image/x-icon",
		"image/vnd.microsoft.icon",
		"application/problem+json",
		"application/atom+xml",
	}
	incompressible := []string{
		"image/png",
		"image/jpeg",
		"image/webp",
		"image/avif",
		"image/gif",
		"font/woff2",
		"video/mp4",
		"audio/mpeg",
		"application/pdf",
		"application/zip",
		"application/gzip",
		"application/zstd",
		"application/octet-stream",
		"text/event-stream",
	}

	payload := deterministicText(2048)

	for _, ct := range compressible {
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ct)
			w.Write(payload)
		}))
		r := httptest.NewRequest(http.MethodGet, "https://files.example.com/item", nil)
		r.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		if got := w.Header().Get("Content-Encoding"); got != "br" {
			t.Errorf("compressible %q: Content-Encoding = %q, want br", ct, got)
		}
		if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Errorf("compressible %q: Vary = %q", ct, got)
		}
	}

	for _, ct := range incompressible {
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ct)
			w.Write(payload)
		}))
		r := httptest.NewRequest(http.MethodGet, "https://files.example.com/item", nil)
		r.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		if got := w.Header().Get("Content-Encoding"); got != "" {
			t.Errorf("incompressible %q: Content-Encoding = %q, want empty", ct, got)
		}
		if got := w.Header().Get("Vary"); got != "" {
			t.Errorf("incompressible %q: Vary = %q, want empty", ct, got)
		}
		if !bytes.Equal(w.Body.Bytes(), payload) {
			t.Errorf("incompressible %q: body altered", ct)
		}
	}
}

func TestSniffsMissingContentType(t *testing.T) {
	t.Run("sniffs html and compresses", func(t *testing.T) {
		payload := deterministicText(1024)
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write(payload)
		}))
		r := httptest.NewRequest(http.MethodGet, "https://files.example.com/", nil)
		r.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
			t.Fatalf("Content-Type = %q, want text/html", got)
		}
		if got := w.Header().Get("Content-Encoding"); got != "br" {
			t.Fatalf("Content-Encoding = %q, want br", got)
		}
		if !bytes.Equal(decompress(t, "br", w.Body.Bytes()), payload) {
			t.Fatal("decoded body mismatch")
		}
	})

	t.Run("sniffs png and skips compression", func(t *testing.T) {
		png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0}, 1024)...)
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write(png)
		}))
		r := httptest.NewRequest(http.MethodGet, "https://files.example.com/img", nil)
		r.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		if got := w.Header().Get("Content-Type"); got != "image/png" {
			t.Fatalf("Content-Type = %q, want image/png", got)
		}
		if got := w.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want empty", got)
		}
		if !bytes.Equal(w.Body.Bytes(), png) {
			t.Fatal("png body altered")
		}
	})
}

func TestSmallBodyBypassAndZeroInflation(t *testing.T) {
	t.Run("small body below 128 bytes is sent raw", func(t *testing.T) {
		small := []byte("<h1>Tiny page</h1>")
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", `"tiny"`)
			w.Write(small)
		}))
		r := httptest.NewRequest(http.MethodGet, "https://files.example.com/", nil)
		r.Header.Set("Accept-Encoding", "br, zstd, gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		if got := w.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want empty", got)
		}
		if got := w.Header().Get("Content-Length"); got != strconv.Itoa(len(small)) {
			t.Fatalf("Content-Length = %q, want %d", got, len(small))
		}
		if got := w.Header().Get("ETag"); got != `"tiny"` {
			t.Fatalf("ETag = %q, want unsuffixed", got)
		}
		if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Fatalf("Vary = %q, want Accept-Encoding", got)
		}
		if !bytes.Equal(w.Body.Bytes(), small) {
			t.Fatal("body mismatch")
		}
	})

	t.Run("high entropy body is never inflated", func(t *testing.T) {
		incompressible := highEntropyBytes(512)
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("ETag", `"rand"`)
			w.Write(incompressible)
		}))
		for _, enc := range []string{"br", "zstd", "gzip"} {
			r := httptest.NewRequest(http.MethodGet, "https://files.example.com/rand.txt", nil)
			r.Header.Set("Accept-Encoding", enc)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			if got := w.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("%s inflated high-entropy bytes (len=%d vs raw=%d)", enc, w.Body.Len(), len(incompressible))
			}
			if got := w.Header().Get("Content-Length"); got != strconv.Itoa(len(incompressible)) {
				t.Fatalf("%s Content-Length = %q", enc, got)
			}
			if got := w.Header().Get("ETag"); got != `"rand"` {
				t.Fatalf("%s ETag = %q, want unsuffixed", enc, got)
			}
			if !bytes.Equal(w.Body.Bytes(), incompressible) {
				t.Fatalf("%s body mismatch", enc)
			}
		}
	})
}

func TestVaryOnIdentityAndNoDuplicates(t *testing.T) {
	payload := deterministicText(512)
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/existing" {
			w.Header().Set("Vary", "Origin, Accept-Encoding")
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write(payload)
	}))

	// Identity request (no Accept-Encoding) on compressible type still gets Vary.
	r := httptest.NewRequest(http.MethodGet, "https://files.example.com/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q", got)
	}
	if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}

	// Existing Vary: Accept-Encoding must not be duplicated.
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/existing", nil)
	r.Header.Set("Accept-Encoding", "br")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if vals := w.Header().Values("Vary"); len(vals) != 1 || vals[0] != "Origin, Accept-Encoding" {
		t.Fatalf("Vary duplicated: %v", vals)
	}
}

func TestBypassStatusesAndHeaders(t *testing.T) {
	payload := deterministicText(1024)

	t.Run("204 No Content", func(t *testing.T) {
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		r := httptest.NewRequest(http.MethodDelete, "https://files.example.com/x", nil)
		r.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("got %d %v", w.Code, w.Header())
		}
	})

	t.Run("1xx informational followed by compressed 200", func(t *testing.T) {
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusEarlyHints)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			w.Write(payload)
		}))
		r := httptest.NewRequest(http.MethodGet, "https://files.example.com/", nil)
		r.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Content-Encoding"); got != "br" {
			t.Fatalf("Content-Encoding = %q, want br", got)
		}
		if !bytes.Equal(decompress(t, "br", w.Body.Bytes()), payload) {
			t.Fatal("decoded body mismatch")
		}
	})

	t.Run("existing Content-Encoding is preserved", func(t *testing.T) {
		var gzBuf bytes.Buffer
		gw := gzip.NewWriter(&gzBuf)
		gw.Write(payload)
		gw.Close()
		precompressed := gzBuf.Bytes()

		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(precompressed)
		}))
		r := httptest.NewRequest(http.MethodGet, "https://files.example.com/", nil)
		r.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("Content-Encoding = %q, want gzip", got)
		}
		if !bytes.Equal(w.Body.Bytes(), precompressed) {
			t.Fatal("precompressed payload altered")
		}
	})

	t.Run("HEAD and Range requests bypass compression", func(t *testing.T) {
		modTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"doc1"`)
			http.ServeContent(w, r, "index.html", modTime, bytes.NewReader(payload))
		}))

		// HEAD
		r := httptest.NewRequest(http.MethodHead, "https://files.example.com/", nil)
		r.Header.Set("Accept-Encoding", "br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("HEAD: %d %v", w.Code, w.Header())
		}
		if w.Header().Get("Content-Length") != strconv.Itoa(len(payload)) {
			t.Fatalf("HEAD Content-Length = %q, want %d", w.Header().Get("Content-Length"), len(payload))
		}
		if w.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("HEAD missing Vary")
		}
		if w.Body.Len() != 0 {
			t.Fatalf("HEAD wrote %d bytes", w.Body.Len())
		}

		// Range
		r = httptest.NewRequest(http.MethodGet, "https://files.example.com/", nil)
		r.Header.Set("Accept-Encoding", "br")
		r.Header.Set("Range", "bytes=0-199")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusPartialContent || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("Range: %d %v", w.Code, w.Header())
		}
		if !bytes.Equal(w.Body.Bytes(), payload[:200]) {
			t.Fatal("Range payload mismatch")
		}
	})
}

// trackingReadSeeker counts Read calls to verify 304 never reads file content.
type trackingReadSeeker struct {
	*bytes.Reader
	reads int
}

func (tr *trackingReadSeeker) Read(p []byte) (int, error) {
	tr.reads++
	return tr.Reader.Read(p)
}

func TestETagAnd304Cooperation(t *testing.T) {
	payload := deterministicText(4096)
	modTime := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)

	var reads int
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page.html":
			tr := &trackingReadSeeker{Reader: bytes.NewReader(payload)}
			w.Header().Set("ETag", `"abc123"`)
			http.ServeContent(w, r, "page.html", modTime, tr)
			reads = tr.reads
		case "/already-suffixed.html":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("ETag", `"abc123-br"`)
			w.Write(payload)
		case "/weak.html":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("ETag", `W/"weak1"`)
			w.Write(payload)
		case "/tiny.html":
			w.Header().Set("ETag", `"tiny1"`)
			http.ServeContent(w, r, "tiny.html", modTime, strings.NewReader("<h1>hi</h1>"))
		case "/photo.png":
			png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, highEntropyBytes(1024)...)
			w.Header().Set("ETag", `"png1"`)
			http.ServeContent(w, r, "photo.png", modTime, bytes.NewReader(png))
		}
	}))

	// 1. Initial GET with br -> 200 with ETag "abc123-br".
	r := httptest.NewRequest(http.MethodGet, "https://files.example.com/page.html", nil)
	r.Header.Set("Accept-Encoding", "br")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("ETag") != `"abc123-br"` {
		t.Fatalf("initial: %d ETag=%q", w.Code, w.Header().Get("ETag"))
	}

	// 2. Conditional GET with matching If-None-Match: "abc123-br" -> 304 without reading file!
	reads = 0
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/page.html", nil)
	r.Header.Set("Accept-Encoding", "br")
	r.Header.Set("If-None-Match", `"abc123-br"`)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified {
		t.Fatalf("conditional br: got %d, want 304", w.Code)
	}
	if reads != 0 {
		t.Fatalf("304 read file %d times, want 0", reads)
	}
	if got := w.Header().Get("ETag"); got != `"abc123-br"` {
		t.Fatalf("304 ETag = %q, want %q", got, `"abc123-br"`)
	}
	if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("304 Vary = %q, want Accept-Encoding", got)
	}
	if r.Header.Get("If-None-Match") != `"abc123-br"` {
		t.Fatalf("caller request header mutated: %q", r.Header.Get("If-None-Match"))
	}

	// 3. Proxy-weakened If-None-Match: W/"abc123-br" still yields 304 with "abc123-br".
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/page.html", nil)
	r.Header.Set("Accept-Encoding", "br")
	r.Header.Set("If-None-Match", `W/"abc123-br"`)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified || w.Header().Get("ETag") != `"abc123-br"` {
		t.Fatalf("weakened INM: got %d ETag=%q", w.Code, w.Header().Get("ETag"))
	}

	// 4. Different encoding If-None-Match ("abc123-gzip" with Accept-Encoding: br) -> 200 br!
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/page.html", nil)
	r.Header.Set("Accept-Encoding", "br")
	r.Header.Set("If-None-Match", `"abc123-gzip"`)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "br" || w.Header().Get("ETag") != `"abc123-br"` {
		t.Fatalf("mismatched encoding: %d ce=%q etag=%q", w.Code, w.Header().Get("Content-Encoding"), w.Header().Get("ETag"))
	}

	// 5. Never double-suffix an already-suffixed ETag.
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/already-suffixed.html", nil)
	r.Header.Set("Accept-Encoding", "br")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("ETag"); got != `"abc123-br"` {
		t.Fatalf("double-suffixed ETag: %q", got)
	}

	// 6. Weak ETag stays valid weak ETag.
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/weak.html", nil)
	r.Header.Set("Accept-Encoding", "br")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("ETag"); got != `W/"weak1"` {
		t.Fatalf("weak ETag = %q, want %q", got, `W/"weak1"`)
	}

	// 7. Tiny (<128B) compressible file keeps unsuffixed ETag on both 200 and 304.
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/tiny.html", nil)
	r.Header.Set("Accept-Encoding", "br")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Header().Get("ETag") != `"tiny1"` || w.Header().Get("Content-Encoding") != "" {
		t.Fatalf("tiny 200: etag=%q ce=%q", w.Header().Get("ETag"), w.Header().Get("Content-Encoding"))
	}
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/tiny.html", nil)
	r.Header.Set("Accept-Encoding", "br")
	r.Header.Set("If-None-Match", `"tiny1"`)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified || w.Header().Get("ETag") != `"tiny1"` || w.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("tiny 304: %d etag=%q vary=%q", w.Code, w.Header().Get("ETag"), w.Header().Get("Vary"))
	}

	// 8. Incompressible PNG keeps unsuffixed ETag and no Vary on 304.
	r = httptest.NewRequest(http.MethodGet, "https://files.example.com/photo.png", nil)
	r.Header.Set("Accept-Encoding", "br")
	r.Header.Set("If-None-Match", `"png1"`)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified || w.Header().Get("ETag") != `"png1"` || w.Header().Get("Vary") != "" {
		t.Fatalf("png 304: %d etag=%q vary=%q", w.Code, w.Header().Get("ETag"), w.Header().Get("Vary"))
	}
}

type deadlineResponseWriter struct {
	*httptest.ResponseRecorder
	readDeadline  time.Time
	writeDeadline time.Time
	flushed       bool
}

func (d *deadlineResponseWriter) SetReadDeadline(t time.Time) error  { d.readDeadline = t; return nil }
func (d *deadlineResponseWriter) SetWriteDeadline(t time.Time) error { d.writeDeadline = t; return nil }
func (d *deadlineResponseWriter) Flush()                             { d.flushed = true }

func TestResponseControllerUnwrapAndFlush(t *testing.T) {
	rd := time.Now().Add(10 * time.Second).Truncate(time.Second)
	wd := time.Now().Add(20 * time.Second).Truncate(time.Second)
	payload := deterministicText(512)

	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.SetReadDeadline(rd); err != nil {
			t.Errorf("SetReadDeadline: %v", err)
		}
		if err := rc.SetWriteDeadline(wd); err != nil {
			t.Errorf("SetWriteDeadline: %v", err)
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write(payload[:256])
		if err := rc.Flush(); err != nil {
			t.Errorf("Flush: %v", err)
		}
		w.Write(payload[256:])
	}))

	base := &deadlineResponseWriter{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodGet, "https://files.example.com/stream.txt", nil)
	r.Header.Set("Accept-Encoding", "gzip")
	h.ServeHTTP(base, r)

	if !base.readDeadline.Equal(rd) {
		t.Errorf("readDeadline = %v, want %v", base.readDeadline, rd)
	}
	if !base.writeDeadline.Equal(wd) {
		t.Errorf("writeDeadline = %v, want %v", base.writeDeadline, wd)
	}
	if !base.flushed {
		t.Error("underlying Flush was not called")
	}
	if got := base.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if !bytes.Equal(decompress(t, "gzip", base.Body.Bytes()), payload) {
		t.Fatal("flushed gzip stream mismatch")
	}
}

func TestConcurrentPoolSafety(t *testing.T) {
	smallPayload := deterministicText(4096)
	largePayload := deterministicText(80 << 10)

	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/large" {
			w.Write(largePayload)
			return
		}
		w.Write(smallPayload)
	}))

	encodings := []string{"br", "zstd", "gzip"}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			enc := encodings[id%len(encodings)]
			for iter := range 10 {
				path := "/small"
				want := smallPayload
				if iter%2 == 1 {
					path = "/large"
					want = largePayload
				}
				r := httptest.NewRequest(http.MethodGet, "https://files.example.com"+path, nil)
				r.Header.Set("Accept-Encoding", enc)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)

				if got := w.Header().Get("Content-Encoding"); got != enc {
					t.Errorf("id=%d iter=%d: ce=%q want %q", id, iter, got, enc)
					return
				}
				if !bytes.Equal(decompress(t, enc, w.Body.Bytes()), want) {
					t.Errorf("id=%d iter=%d: body mismatch", id, iter)
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

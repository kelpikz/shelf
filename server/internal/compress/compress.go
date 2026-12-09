// Package compress provides HTTP response compression middleware supporting
// Brotli (br), Zstandard (zstd), and Gzip (gzip) with bounded memory pools,
// zero-inflation guarantees, and RFC 9110 ETag/304 cooperation.
package compress

import (
	"bytes"
	"compress/gzip"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

const (
	encodingBrotli = "br"
	encodingZstd   = "zstd"
	encodingGzip   = "gzip"

	minCompressSize = 128
	maxBufferSize   = 64 << 10 // 64 KiB
	brotliLevel     = 5
)

type encoder interface {
	io.WriteCloser
	Flush() error
	Reset(io.Writer)
}

var (
	brotliPool = sync.Pool{
		New: func() any {
			return brotli.NewWriterLevel(io.Discard, brotliLevel)
		},
	}
	zstdPool = sync.Pool{
		New: func() any {
			enc, err := zstd.NewWriter(
				io.Discard,
				zstd.WithEncoderLevel(zstd.SpeedDefault),
				zstd.WithWindowSize(1<<20),
				zstd.WithEncoderConcurrency(1),
			)
			if err != nil {
				panic(err)
			}
			return enc
		},
	}
	gzipPool = sync.Pool{
		New: func() any {
			gw, err := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
			if err != nil {
				panic(err)
			}
			return gw
		},
	}
	bufferPool = sync.Pool{
		New: func() any {
			return new(bytes.Buffer)
		},
	}
)

func acquireEncoder(enc string, dst io.Writer) encoder {
	var e encoder
	switch enc {
	case encodingBrotli:
		e = brotliPool.Get().(*brotli.Writer)
	case encodingZstd:
		e = zstdPool.Get().(*zstd.Encoder)
	case encodingGzip:
		e = gzipPool.Get().(*gzip.Writer)
	default:
		return nil
	}
	e.Reset(dst)
	return e
}

func releaseEncoder(enc string, e encoder) {
	if e == nil {
		return
	}
	e.Reset(io.Discard)
	switch enc {
	case encodingBrotli:
		brotliPool.Put(e)
	case encodingZstd:
		zstdPool.Put(e)
	case encodingGzip:
		gzipPool.Put(e)
	}
}

func acquireBuffer() *bytes.Buffer {
	b := bufferPool.Get().(*bytes.Buffer)
	b.Reset()
	return b
}

func releaseBuffer(b *bytes.Buffer) {
	if b == nil {
		return
	}
	// Do not retain oversized buffers in the pool.
	if b.Cap() > maxBufferSize*2 {
		return
	}
	b.Reset()
	bufferPool.Put(b)
}

// Middleware compresses eligible HTTP responses using Brotli, Zstd, or Gzip
// according to the request's Accept-Encoding header.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := negotiateEncoding(r)

		req := r
		inmValues := r.Header.Values("If-None-Match")
		hadIfNoneMatch := len(inmValues) > 0
		var strippedBases []string
		if enc != "" && hadIfNoneMatch {
			if rewritten, bases := rewriteIfNoneMatch(inmValues, enc); len(bases) > 0 {
				cloned := *r
				cloned.Header = r.Header.Clone()
				cloned.Header.Set("If-None-Match", rewritten)
				req = &cloned
				strippedBases = bases
			}
		}

		rw := &responseWriter{
			w:              w,
			encoding:       enc,
			reqPath:        r.URL.Path,
			hadIfNoneMatch: hadIfNoneMatch,
			strippedBases:  strippedBases,
		}
		defer rw.release()
		next.ServeHTTP(rw, req)
		rw.finish()
	})
}

type writerState uint8

const (
	statePending writerState = iota
	statePassthrough
	stateStreaming
)

type responseWriter struct {
	w              http.ResponseWriter
	encoding       string
	reqPath        string
	hadIfNoneMatch bool
	strippedBases  []string

	state       writerState
	status      int
	wroteHeader bool
	buf         *bytes.Buffer
	enc         encoder
}

func (rw *responseWriter) Header() http.Header {
	return rw.w.Header()
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController.
func (rw *responseWriter) Unwrap() http.ResponseWriter {
	return rw.w
}

func (rw *responseWriter) WriteHeader(code int) {
	// Forward 1xx informational responses immediately without finalizing state.
	if code >= 100 && code < 200 {
		if code == http.StatusSwitchingProtocols {
			rw.state = statePassthrough
			rw.wroteHeader = true
			rw.status = code
		}
		rw.w.WriteHeader(code)
		return
	}
	if rw.wroteHeader {
		return
	}
	rw.status = code
	rw.wroteHeader = true

	h := rw.w.Header()

	if code == http.StatusNoContent {
		rw.state = statePassthrough
		rw.w.WriteHeader(code)
		return
	}
	if code == http.StatusNotModified {
		rw.handleNotModified(h)
		rw.state = statePassthrough
		rw.w.WriteHeader(code)
		return
	}
	if code == http.StatusPartialContent || h.Get("Content-Range") != "" || h.Get("Content-Encoding") != "" {
		if isCompressibleContentType(h.Get("Content-Type")) {
			addVaryAcceptEncoding(h)
		}
		rw.state = statePassthrough
		rw.w.WriteHeader(code)
		return
	}

	if ct := h.Get("Content-Type"); ct != "" {
		if !isCompressibleContentType(ct) {
			rw.state = statePassthrough
			rw.w.WriteHeader(code)
			return
		}
		addVaryAcceptEncoding(h)
		if rw.encoding == "" {
			rw.state = statePassthrough
			rw.w.WriteHeader(code)
			return
		}
		if cl, ok := parseContentLength(h); ok {
			if cl < minCompressSize {
				rw.state = statePassthrough
				rw.w.WriteHeader(code)
				return
			}
			if cl > maxBufferSize {
				rw.startStreaming()
				return
			}
		}
	}
	// Stay in statePending to buffer up to maxBufferSize (or sniff Content-Type).
}

func (rw *responseWriter) handleNotModified(h http.Header) {
	etag := h.Get("ETag")
	matched := false
	if rw.encoding != "" && len(rw.strippedBases) > 0 && etag != "" {
		if _, inner, ok := parseEntityTag(etag); ok && slices.Contains(rw.strippedBases, inner) {
			matched = true
		}
	}
	if matched {
		addVaryAcceptEncoding(h)
		h.Set("ETag", suffixETag(etag, rw.encoding))
		return
	}

	compressible, definite := is304Compressible(h, rw.reqPath)
	if compressible {
		addVaryAcceptEncoding(h)
		if rw.encoding != "" && !rw.hadIfNoneMatch && definite && etag != "" {
			h.Set("ETag", suffixETag(etag, rw.encoding))
		}
	}
}

func (rw *responseWriter) Write(p []byte) (int, error) {
	if !rw.wroteHeader {
		rw.WriteHeader(http.StatusOK)
	}
	switch rw.state {
	case statePassthrough:
		return rw.w.Write(p)
	case stateStreaming:
		return rw.enc.Write(p)
	}

	if len(p) == 0 {
		return 0, nil
	}

	curLen := 0
	if rw.buf != nil {
		curLen = rw.buf.Len()
	}
	if curLen+len(p) <= maxBufferSize {
		if rw.buf == nil {
			rw.buf = acquireBuffer()
		}
		return rw.buf.Write(p)
	}

	// Body exceeds maxBufferSize: commit now as streaming or passthrough.
	h := rw.w.Header()
	ct := h.Get("Content-Type")
	if ct == "" && !hasExplicitNilContentType(h) {
		ct = sniffBuffered(rw.buf, p)
		h.Set("Content-Type", ct)
	}
	compressible := isCompressibleContentType(ct)
	if compressible {
		addVaryAcceptEncoding(h)
	}

	if !compressible || rw.encoding == "" || h.Get("Content-Encoding") != "" {
		rw.state = statePassthrough
		rw.w.WriteHeader(rw.status)
		if rw.buf != nil && rw.buf.Len() > 0 {
			if _, err := rw.w.Write(rw.buf.Bytes()); err != nil {
				rw.freeBuf()
				return 0, err
			}
		}
		rw.freeBuf()
		return rw.w.Write(p)
	}

	rw.startStreaming()
	if rw.buf != nil && rw.buf.Len() > 0 {
		if _, err := rw.enc.Write(rw.buf.Bytes()); err != nil {
			rw.freeBuf()
			return 0, err
		}
	}
	rw.freeBuf()
	return rw.enc.Write(p)
}

func (rw *responseWriter) Flush() {
	switch rw.state {
	case statePassthrough:
		_ = http.NewResponseController(rw.w).Flush()
		return
	case stateStreaming:
		if rw.enc != nil {
			_ = rw.enc.Flush()
		}
		_ = http.NewResponseController(rw.w).Flush()
		return
	}

	if !rw.wroteHeader {
		_ = http.NewResponseController(rw.w).Flush()
		return
	}

	// Commit pending data on explicit Flush().
	h := rw.w.Header()
	var raw []byte
	if rw.buf != nil {
		raw = rw.buf.Bytes()
	}
	ct := h.Get("Content-Type")
	if ct == "" && len(raw) > 0 && !hasExplicitNilContentType(h) {
		ct = http.DetectContentType(raw)
		h.Set("Content-Type", ct)
	}
	compressible := isCompressibleContentType(ct)
	if compressible {
		addVaryAcceptEncoding(h)
	}

	if !compressible || rw.encoding == "" || h.Get("Content-Encoding") != "" {
		rw.state = statePassthrough
		rw.w.WriteHeader(rw.status)
		if len(raw) > 0 {
			_, _ = rw.w.Write(raw)
		}
		rw.freeBuf()
		_ = http.NewResponseController(rw.w).Flush()
		return
	}

	rw.startStreaming()
	if len(raw) > 0 {
		_, _ = rw.enc.Write(raw)
	}
	rw.freeBuf()
	_ = rw.enc.Flush()
	_ = http.NewResponseController(rw.w).Flush()
}

func (rw *responseWriter) startStreaming() {
	rw.state = stateStreaming
	h := rw.w.Header()
	h.Del("Content-Length")
	h.Set("Content-Encoding", rw.encoding)
	if etag := h.Get("ETag"); etag != "" {
		h.Set("ETag", suffixETag(etag, rw.encoding))
	}
	rw.w.WriteHeader(rw.status)
	rw.enc = acquireEncoder(rw.encoding, rw.w)
}

func (rw *responseWriter) finish() {
	switch rw.state {
	case statePassthrough:
		return
	case stateStreaming:
		if rw.enc != nil {
			_ = rw.enc.Close()
			releaseEncoder(rw.encoding, rw.enc)
			rw.enc = nil
		}
		return
	}

	if !rw.wroteHeader {
		return
	}

	h := rw.w.Header()
	var raw []byte
	if rw.buf != nil {
		raw = rw.buf.Bytes()
	}

	ct := h.Get("Content-Type")
	if ct == "" && len(raw) > 0 && !hasExplicitNilContentType(h) {
		ct = http.DetectContentType(raw)
		h.Set("Content-Type", ct)
	}
	compressible := isCompressibleContentType(ct)
	if compressible {
		addVaryAcceptEncoding(h)
	}

	if compressible && rw.encoding != "" && h.Get("Content-Encoding") == "" && len(raw) >= minCompressSize {
		out := acquireBuffer()
		enc := acquireEncoder(rw.encoding, out)
		_, writeErr := enc.Write(raw)
		closeErr := enc.Close()
		releaseEncoder(rw.encoding, enc)

		if writeErr == nil && closeErr == nil && out.Len() < len(raw) {
			h.Set("Content-Encoding", rw.encoding)
			if h.Get("Transfer-Encoding") == "" {
				h.Set("Content-Length", strconv.Itoa(out.Len()))
			}
			if etag := h.Get("ETag"); etag != "" {
				h.Set("ETag", suffixETag(etag, rw.encoding))
			}
			rw.state = statePassthrough
			rw.w.WriteHeader(rw.status)
			_, _ = rw.w.Write(out.Bytes())
			releaseBuffer(out)
			rw.freeBuf()
			return
		}
		releaseBuffer(out)
	}

	rw.state = statePassthrough
	if len(raw) > 0 && h.Get("Transfer-Encoding") == "" {
		h.Set("Content-Length", strconv.Itoa(len(raw)))
	}
	rw.w.WriteHeader(rw.status)
	if len(raw) > 0 {
		_, _ = rw.w.Write(raw)
	}
	rw.freeBuf()
}

func (rw *responseWriter) freeBuf() {
	if rw.buf != nil {
		releaseBuffer(rw.buf)
		rw.buf = nil
	}
}

func (rw *responseWriter) release() {
	if rw.enc != nil {
		releaseEncoder(rw.encoding, rw.enc)
		rw.enc = nil
	}
	rw.freeBuf()
}

func sniffBuffered(buf *bytes.Buffer, next []byte) string {
	var sample [512]byte
	n := 0
	if buf != nil && buf.Len() > 0 {
		n = copy(sample[:], buf.Bytes())
	}
	if n < len(sample) {
		n += copy(sample[n:], next)
	}
	return http.DetectContentType(sample[:n])
}

func hasExplicitNilContentType(h http.Header) bool {
	vals, ok := h["Content-Type"]
	return ok && len(vals) == 0
}

func parseContentLength(h http.Header) (int64, bool) {
	v := h.Get("Content-Length")
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// negotiateEncoding picks the best supported content-coding ("br", "zstd",
// "gzip") per RFC 9110 Accept-Encoding rules, or "" for identity.
func negotiateEncoding(r *http.Request) string {
	if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
		return ""
	}
	values := r.Header.Values("Accept-Encoding")
	if len(values) == 0 {
		return ""
	}

	brQ, zstdQ, gzipQ, idQ, starQ := -1.0, -1.0, -1.0, -1.0, -1.0
	for _, header := range values {
		for item := range strings.SplitSeq(header, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			coding, params, hasParams := strings.Cut(item, ";")
			coding = strings.ToLower(strings.TrimSpace(coding))
			if coding == "" {
				continue
			}

			q := 1.0
			valid := true
			if hasParams {
				for param := range strings.SplitSeq(params, ";") {
					param = strings.TrimSpace(param)
					if param == "" {
						continue
					}
					k, v, ok := strings.Cut(param, "=")
					if !ok {
						continue
					}
					if strings.EqualFold(strings.TrimSpace(k), "q") {
						parsed, ok := parseQValue(strings.TrimSpace(v))
						if !ok {
							valid = false
							break
						}
						q = parsed
					}
				}
			}
			if !valid {
				continue
			}

			switch coding {
			case encodingBrotli:
				brQ = q
			case encodingZstd:
				zstdQ = q
			case encodingGzip, "x-gzip":
				gzipQ = q
			case "identity":
				idQ = q
			case "*":
				starQ = q
			}
		}
	}

	eff := func(q float64) float64 {
		if q >= 0 {
			return q
		}
		if starQ >= 0 {
			return starQ
		}
		return 0
	}

	bestEnc := ""
	bestQ := 0.0
	for _, cand := range [3]struct {
		enc string
		q   float64
	}{
		{encodingBrotli, eff(brQ)},
		{encodingZstd, eff(zstdQ)},
		{encodingGzip, eff(gzipQ)},
	} {
		if cand.q > bestQ {
			bestQ = cand.q
			bestEnc = cand.enc
		}
	}

	if bestQ <= 0 || (idQ > 0 && idQ > bestQ) {
		return ""
	}
	return bestEnc
}

func parseQValue(s string) (float64, bool) {
	if len(s) == 0 || (s[0] != '0' && s[0] != '1') {
		return 0, false
	}
	if len(s) > 1 {
		if s[1] != '.' || len(s) == 2 {
			return 0, false
		}
		for i := 2; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0, false
			}
		}
	}
	q, err := strconv.ParseFloat(s, 64)
	if err != nil || q < 0 || q > 1 {
		return 0, false
	}
	return q, true
}

func isCompressibleContentType(ct string) bool {
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	if mt == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(mt, "text/") {
		return true
	}
	if strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml") {
		return true
	}
	switch mt {
	case "application/javascript",
		"application/ecmascript",
		"application/x-javascript",
		"application/json",
		"application/xml",
		"application/xhtml+xml",
		"image/svg+xml",
		"application/wasm",
		"application/manifest+json",
		"font/ttf",
		"font/otf",
		"image/x-icon",
		"image/vnd.microsoft.icon":
		return true
	default:
		return false
	}
}

// is304Compressible reports whether a 304 Not Modified response may be
// compressed (for Vary: Accept-Encoding) and whether compressibility is known
// definitely (for ETag suffixing when If-None-Match was absent).
func is304Compressible(h http.Header, reqPath string) (compressible, definite bool) {
	if ct := h.Get("Content-Type"); ct != "" {
		c := isCompressibleContentType(ct)
		return c, c
	}
	if reqPath == "" || strings.HasSuffix(reqPath, "/") {
		return true, true
	}
	ext := strings.ToLower(path.Ext(reqPath))
	if ext == "" {
		// Extensionless path (for example a one-file Site or API route):
		// include Vary for cache safety, but do not guess ETag suffix.
		return true, false
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		c := isCompressibleContentType(ct)
		return c, c
	}
	switch ext {
	case ".html", ".htm", ".css", ".js", ".mjs", ".json", ".xml", ".svg",
		".wasm", ".webmanifest", ".ttf", ".otf", ".ico", ".txt", ".csv", ".md":
		return true, true
	default:
		return false, false
	}
}

func addVaryAcceptEncoding(h http.Header) {
	for _, v := range h.Values("Vary") {
		for tok := range strings.SplitSeq(v, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "*" || strings.EqualFold(tok, "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

// suffixETag adds "-<enc>" inside a strong ETag ("abc" -> "abc-br") without
// double-suffixing. Weak ETags (W/"...") are already encoding-independent per
// RFC 9110 Section 8.8.3.2 and are returned unchanged.
func suffixETag(etag, enc string) string {
	etag = strings.TrimSpace(etag)
	if etag == "" || enc == "" {
		return etag
	}
	if strings.HasPrefix(etag, "W/") {
		return etag
	}
	if len(etag) < 2 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		return etag
	}
	inner := etag[1 : len(etag)-1]
	suffix := "-" + enc
	if strings.HasSuffix(inner, suffix) {
		return etag
	}
	return `"` + inner + suffix + `"`
}

func parseEntityTag(tag string) (weak bool, inner string, ok bool) {
	tag = strings.TrimSpace(tag)
	if strings.HasPrefix(tag, "W/") {
		weak = true
		tag = tag[2:]
	}
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false, "", false
	}
	return weak, tag[1 : len(tag)-1], true
}

func rewriteIfNoneMatch(values []string, enc string) (rewritten string, bases []string) {
	suffix := "-" + enc
	var out []string
	for _, header := range values {
		for _, tag := range splitEntityTags(header) {
			out = append(out, tag)
			weak, inner, ok := parseEntityTag(tag)
			if !ok || !strings.HasSuffix(inner, suffix) || len(inner) <= len(suffix) {
				continue
			}
			baseInner := inner[:len(inner)-len(suffix)]
			bases = append(bases, baseInner)
			if weak {
				out = append(out, `W/"`+baseInner+`"`)
			} else {
				out = append(out, `"`+baseInner+`"`)
			}
		}
	}
	if len(bases) == 0 {
		return "", nil
	}
	return strings.Join(out, ", "), bases
}

func splitEntityTags(s string) []string {
	var tags []string
	inQuotes := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuotes = !inQuotes
		case ',':
			if !inQuotes {
				if tok := strings.TrimSpace(s[start:i]); tok != "" {
					tags = append(tags, tok)
				}
				start = i + 1
			}
		}
	}
	if tok := strings.TrimSpace(s[start:]); tok != "" {
		tags = append(tags, tok)
	}
	return tags
}

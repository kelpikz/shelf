package assets

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

// Redirect writes an HTTP redirect with a Location header and zero response
// body bytes. Unlike http.Redirect, it does not emit a Content-Type header or
// an HTML fallback body on GET requests.
func Redirect(w http.ResponseWriter, r *http.Request, to string, status int) {
	loc := resolveRedirectLocation(r, to)
	w.Header().Set("Location", loc)
	w.WriteHeader(status)
}

func resolveRedirectLocation(r *http.Request, to string) string {
	if u, err := url.Parse(to); err == nil {
		if u.Scheme == "" && u.Host == "" {
			if to == "" || to[0] != '/' {
				olddir, _ := path.Split(r.URL.Path)
				to = olddir + to
			}
			var suffix string
			if i := strings.IndexAny(to, "?#"); i != -1 {
				to, suffix = to[:i], to[i:]
			}
			trailing := strings.HasSuffix(to, "/")
			to = path.Clean(to)
			if trailing && !strings.HasSuffix(to, "/") {
				to += "/"
			}
			to += suffix
		}
	}
	return hexEscapeNonASCII(to)
}

func hexEscapeNonASCII(s string) string {
	newLen := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			newLen += 3
		} else {
			newLen++
		}
	}
	if newLen == len(s) {
		return s
	}
	const hexDigits = "0123456789ABCDEF"
	b := make([]byte, 0, newLen)
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			b = append(b, '%', hexDigits[s[i]>>4], hexDigits[s[i]&0x0f])
		} else {
			b = append(b, s[i])
		}
	}
	return string(b)
}

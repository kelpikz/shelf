// Package assets minifies and serves embedded static files with content-hashed
// immutable URLs, compacts HTML output, and writes zero-body HTTP redirects.
package assets

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

type entry struct {
	data        []byte
	etag        string
	contentType string
	immutable   bool
}

// Bundle holds minified static assets in memory and serves both content-hashed
// immutable URLs and the original unhashed paths.
type Bundle struct {
	prefix    string
	entries   map[string]entry
	hashedURL map[string]string
}

// NewBundle reads all regular files from fsys, minifies CSS, JS, and SVG files,
// and registers both content-hashed and original paths under prefix.
func NewBundle(fsys fs.FS, prefix string) (*Bundle, error) {
	p := "/" + strings.Trim(prefix, "/") + "/"
	if p == "//" {
		p = "/"
	}
	b := &Bundle{
		prefix:    p,
		entries:   map[string]entry{},
		hashedURL: map[string]string{},
	}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		data := minifyAsset(name, raw)
		sum := sha256.Sum256(data)
		hash8 := hex.EncodeToString(sum[:4])
		etag := `"` + hex.EncodeToString(sum[:8]) + `"`
		ct := contentType(name)
		hashed := hashedName(name, hash8)

		b.entries[hashed] = entry{
			data:        data,
			etag:        etag,
			contentType: ct,
			immutable:   true,
		}
		b.entries[name] = entry{
			data:        data,
			etag:        etag,
			contentType: ct,
			immutable:   false,
		}
		b.hashedURL[name] = b.prefix + hashed
		return nil
	})
	if err != nil {
		return nil, err
	}
	return b, nil
}

// MustBundle is like NewBundle but panics on error. It is intended for embedded
// asset filesystems loaded at startup.
func MustBundle(fsys fs.FS, prefix string) *Bundle {
	b, err := NewBundle(fsys, prefix)
	if err != nil {
		panic("assets: " + err.Error())
	}
	return b
}

// URL returns the content-hashed URL for name (for example "/static/style.a1b2c3d4.css").
// If name is unknown, it falls back to prefix + name.
func (b *Bundle) URL(name string) string {
	clean := strings.TrimPrefix(name, "/")
	if u, ok := b.hashedURL[clean]; ok {
		return u
	}
	return b.prefix + clean
}

// ServeHTTP serves a bundled asset. Content-hashed paths are cached as
// immutable for one year; original paths use Cache-Control: no-cache with a
// strong ETag for 304 revalidation.
func (b *Bundle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, b.prefix)
	name = strings.TrimPrefix(name, "/")
	e, ok := b.entries[name]
	if !ok {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	if e.immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("ETag", e.etag)
	if e.contentType != "" {
		w.Header().Set("Content-Type", e.contentType)
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(e.data))
}

func minifyAsset(name string, raw []byte) []byte {
	switch strings.ToLower(path.Ext(name)) {
	case ".css":
		return MinifyCSS(raw)
	case ".js":
		return MinifyJS(raw)
	case ".svg":
		return MinifySVG(raw)
	default:
		return raw
	}
}

func hashedName(name, hash8 string) string {
	ext := path.Ext(name)
	if ext == "" {
		return name + "." + hash8
	}
	return strings.TrimSuffix(name, ext) + "." + hash8 + ext
}

func contentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	default:
		return mime.TypeByExtension(ext)
	}
}

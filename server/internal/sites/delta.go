package sites

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

const (
	deltaManifestName    = ".shelf-delta.json"
	maxDeltaManifestSize = 2 << 20 // 2 MiB
	maxHashCacheEntries  = 128
)

// ErrBaseMismatch reports that the live Site no longer matches the delta
// upload's base_version or expected file hashes.
var ErrBaseMismatch = errors.New("base version mismatch")

type deltaManifest struct {
	BaseVersion string            `json:"base_version"`
	Reuse       map[string]string `json:"reuse"`
}

// hashCache stores computed relPath -> sha256Hex maps keyed by Site version.
// Its zero value is ready to use.
type hashCache struct {
	mu      sync.Mutex
	entries map[string]map[string]string
	order   []string
}

func (c *hashCache) get(version string) (map[string]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil, false
	}
	files, ok := c.entries[version]
	if !ok {
		return nil, false
	}
	return maps.Clone(files), true
}

func (c *hashCache) put(version string, files map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]map[string]string)
	}
	if _, exists := c.entries[version]; exists {
		c.entries[version] = maps.Clone(files)
		return
	}
	for len(c.entries) >= maxHashCacheEntries && len(c.order) > 0 {
		oldest := c.order[0]
		copy(c.order, c.order[1:])
		c.order[len(c.order)-1] = ""
		c.order = c.order[:len(c.order)-1]
		delete(c.entries, oldest)
	}
	c.entries[version] = maps.Clone(files)
	c.order = append(c.order, version)
}

func (c *hashCache) delete(version string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return
	}
	if _, exists := c.entries[version]; !exists {
		return
	}
	delete(c.entries, version)
	if idx := slices.Index(c.order, version); idx >= 0 {
		c.order = slices.Delete(c.order, idx, idx+1)
	}
}

// FileHashes returns the lowercase SHA-256 hex digest of every regular file in
// site, keyed by slash-separated path relative to the Site folder. Results are
// cached in memory by site.Version().
func (s *Sites) FileHashes(ctx context.Context, site Site) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if site.folder == "" {
		return nil, ErrNotFound
	}
	if cached, ok := s.hashes.get(site.Version()); ok {
		return cached, nil
	}
	root, err := os.OpenRoot(filepath.Join(s.dir, site.folder))
	if err != nil {
		return nil, err
	}
	defer root.Close()

	hashes := make(map[string]string)
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		sum, err := hashFile(ctx, root, rel)
		if err != nil {
			return err
		}
		hashes[rel] = sum
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.hashes.put(site.Version(), hashes)
	return hashes, nil
}

func hashFile(ctx context.Context, root *os.Root, rel string) (string, error) {
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, contextReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// PublishDelta builds a new Site version by reusing unchanged files from the
// live Site and unpacking only new or modified files from a delta .tar.zst
// stream. The first tar entry must be .shelf-delta.json.
func (s *Sites) PublishDelta(ctx context.Context, path string, kind Kind, body io.Reader) (Site, error) {
	if err := s.validateUpload(ctx, path, kind, ArchiveZstd); err != nil {
		return Site{}, err
	}
	release, err := s.beginUpload()
	if err != nil {
		return Site{}, err
	}
	defer release()
	if err := s.prepareUploadStorage(ctx); err != nil {
		return Site{}, err
	}
	staged, err := s.stageDeltaUpload(ctx, path, kind, body)
	if err != nil {
		return Site{}, err
	}
	defer staged.discard()
	return s.installSite(ctx, staged)
}

func (s *Sites) stageDeltaUpload(ctx context.Context, path string, kind Kind, body io.Reader) (*stagedUpload, error) {
	upload := &stagedUpload{path: path, kind: kind, folder: path + "-" + uuid.NewString()}
	upload.dir = filepath.Join(s.dir, upload.folder)
	file, baseVersion, err := s.unpackDelta(ctx, path, upload.dir, kind, contextReader{ctx, body})
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		upload.discard()
		return nil, err
	}
	upload.file = file
	upload.expectedVersion = baseVersion
	return upload, nil
}

func (s *Sites) unpackDelta(ctx context.Context, path, dir string, kind Kind, archive io.Reader) (string, string, error) {
	limited := &limitReader{r: archive, n: s.MaxUpload, msg: "the upload is too large", err: ErrUploadTooLarge}
	dec, err := zstd.NewReader(limited,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(zstdMaxWindow),
		zstd.WithDecoderMaxMemory(zstdMaxMemory),
	)
	if err != nil {
		if errors.Is(err, ErrBadUpload) {
			return "", "", err
		}
		return "", "", fmt.Errorf("%w: not a .tar.zst: %w", ErrBadUpload, err)
	}
	defer dec.Close()

	unpackedStream := &limitReader{
		r:   dec,
		n:   maxDeltaManifestSize + tarOverhead + s.MaxUnpacked + int64(s.MaxFiles+1)*tarOverhead,
		msg: fmt.Sprintf("more than %d MB after unpacking", s.MaxUnpacked>>20),
	}
	checkedStream := contextReader{ctx, unpackedStream}
	tr := tar.NewReader(checkedStream)

	manifest, err := readDeltaManifest(ctx, tr, limited)
	if err != nil {
		return "", "", err
	}

	var names []string
	var unpacked int64
	dirs := map[string]bool{}
	files := map[string]bool{}
	tooMany := badUpload("more than %d files and folders", s.MaxFiles)
	addDirs := func(dir string) error {
		if dir != "." && len(names)+strings.Count(dir, "/")+1 > s.MaxFiles {
			return tooMany
		}
		for dir != "." && !dirs[dir] {
			if files[dir] {
				return badUpload("file and folder conflict at %q", dir)
			}
			dirs[dir] = true
			i := strings.LastIndexByte(dir, '/')
			if i < 0 {
				break
			}
			dir = dir[:i]
		}
		if len(names)+len(dirs) > s.MaxFiles {
			return tooMany
		}
		return nil
	}

	reuseNames := slices.Sorted(maps.Keys(manifest.Reuse))
	if len(reuseNames) > s.MaxFiles {
		return "", "", tooMany
	}
	for _, name := range reuseNames {
		if err := checkName(name); err != nil {
			return "", "", err
		}
		if kind == File && strings.Contains(name, "/") {
			return "", "", badUpload("a one-file Site has no folders")
		}
		if files[name] || dirs[name] {
			return "", "", badUpload("duplicate file or folder conflict at %q", name)
		}
		files[name] = true
		names = append(names, name)
		if err := addDirs(pathpkg.Dir(name)); err != nil {
			return "", "", err
		}
	}
	if kind == File && len(reuseNames) > 1 {
		return "", "", badUpload("a one-file Site has exactly one file")
	}

	old, found, err := s.Get(ctx, path)
	if err != nil {
		return "", "", err
	}
	if !found || old.Version() != manifest.BaseVersion {
		return "", "", ErrBaseMismatch
	}

	oldHashes, err := s.FileHashes(ctx, old)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", ErrBaseMismatch
	}
	if err != nil {
		return "", "", err
	}
	hashToSource := make(map[string]string, len(oldHashes))
	for _, rel := range slices.Sorted(maps.Keys(oldHashes)) {
		h := oldHashes[rel]
		if _, exists := hashToSource[h]; !exists {
			hashToSource[h] = rel
		}
	}
	for _, name := range reuseNames {
		if _, ok := hashToSource[manifest.Reuse[name]]; !ok {
			return "", "", ErrBaseMismatch
		}
	}

	oldRoot, err := os.OpenRoot(filepath.Join(s.dir, old.folder))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", ErrBaseMismatch
	}
	if err != nil {
		return "", "", err
	}
	defer oldRoot.Close()

	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", "", err
	}
	dstRoot, err := os.OpenRoot(dir)
	if err != nil {
		return "", "", err
	}
	defer dstRoot.Close()

	for _, name := range reuseNames {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		wantHash := manifest.Reuse[name]
		srcName := hashToSource[wantHash]
		n, err := copyReusedFile(ctx, oldRoot, srcName, dstRoot, name, wantHash, s.MaxUnpacked-unpacked, s.MaxUnpacked)
		if err != nil {
			if errors.Is(err, ErrBaseMismatch) {
				s.hashes.delete(old.Version())
			}
			return "", "", err
		}
		unpacked += n
	}

	// Tighten the decompressed stream budget now that the manifest is consumed
	// and reused bytes are accounted for.
	remainingStream := (s.MaxUnpacked - unpacked) + int64(s.MaxFiles+1)*tarOverhead
	if unpackedStream.n > remainingStream {
		unpackedStream.n = remainingStream
	}

	for {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if limited.n < 0 {
				return "", "", limited.err
			}
			if errors.Is(err, ErrBadUpload) {
				return "", "", err
			}
			return "", "", fmt.Errorf("%w: broken .tar.zst: %w", ErrBadUpload, err)
		}

		name := strings.TrimSuffix(h.Name, "/")
		if err := checkName(name); err != nil {
			return "", "", err
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") || key == "SCHILY.realsize" {
				return "", "", badUpload("sparse files are not allowed")
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if kind == File {
				return "", "", badUpload("a one-file Site has no folders")
			}
			if err := addDirs(name); err != nil {
				return "", "", err
			}
			if err := dstRoot.MkdirAll(filepath.FromSlash(name), 0o755); err != nil {
				return "", "", err
			}
			continue
		case tar.TypeReg:
			if files[name] || dirs[name] {
				return "", "", badUpload("duplicate file or folder conflict at %q", name)
			}
			files[name] = true
		default:
			return "", "", badUpload("%q is not a plain file or folder", h.Name)
		}

		names = append(names, name)
		if err := addDirs(pathpkg.Dir(name)); err != nil {
			return "", "", err
		}
		if h.Size < 0 || h.Size > s.MaxUnpacked-unpacked {
			return "", "", badUpload("more than %d MB after unpacking", s.MaxUnpacked>>20)
		}
		unpacked += h.Size
		if err := writeFile(dstRoot, name, tr); err != nil {
			if limited.n < 0 {
				return "", "", limited.err
			}
			if errors.Is(err, ErrBadUpload) {
				return "", "", err
			}
			return "", "", fmt.Errorf("cannot write %q: %w", name, err)
		}
	}

	if _, err := io.Copy(io.Discard, checkedStream); err != nil {
		if limited.n < 0 {
			return "", "", limited.err
		}
		if errors.Is(err, ErrBadUpload) {
			return "", "", err
		}
		return "", "", fmt.Errorf("%w: broken .tar.zst: %w", ErrBadUpload, err)
	}

	switch {
	case kind == File && (len(names) != 1 || strings.Contains(names[0], "/")):
		return "", "", badUpload("a one-file Site has exactly one file")
	case kind == File:
		return names[0], manifest.BaseVersion, nil
	case !slices.Contains(names, "index.html"):
		return "", "", badUpload("a folder needs index.html at its top")
	}
	return "", manifest.BaseVersion, nil
}

func readDeltaManifest(ctx context.Context, tr *tar.Reader, limited *limitReader) (deltaManifest, error) {
	if err := ctx.Err(); err != nil {
		return deltaManifest{}, err
	}
	h, err := tr.Next()
	if err == io.EOF {
		return deltaManifest{}, badUpload("missing %s manifest", deltaManifestName)
	}
	if err != nil {
		if limited.n < 0 {
			return deltaManifest{}, limited.err
		}
		if errors.Is(err, ErrBadUpload) {
			return deltaManifest{}, err
		}
		return deltaManifest{}, fmt.Errorf("%w: broken .tar.zst: %w", ErrBadUpload, err)
	}
	if h.Name != deltaManifestName || h.Typeflag != tar.TypeReg {
		return deltaManifest{}, badUpload("first delta entry must be %s", deltaManifestName)
	}
	for key := range h.PAXRecords {
		if strings.HasPrefix(key, "GNU.sparse.") || key == "SCHILY.realsize" {
			return deltaManifest{}, badUpload("sparse files are not allowed")
		}
	}
	if h.Size < 0 || h.Size > maxDeltaManifestSize {
		return deltaManifest{}, badUpload("delta manifest is too large")
	}
	raw, err := io.ReadAll(io.LimitReader(tr, maxDeltaManifestSize+1))
	if err != nil {
		if limited.n < 0 {
			return deltaManifest{}, limited.err
		}
		if errors.Is(err, ErrBadUpload) {
			return deltaManifest{}, err
		}
		return deltaManifest{}, fmt.Errorf("%w: broken .tar.zst: %w", ErrBadUpload, err)
	}
	if len(raw) > maxDeltaManifestSize {
		return deltaManifest{}, badUpload("delta manifest is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var manifest deltaManifest
	if err := dec.Decode(&manifest); err != nil {
		return deltaManifest{}, badUpload("invalid delta manifest: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return deltaManifest{}, badUpload("invalid delta manifest: trailing data")
	}
	if manifest.BaseVersion == "" {
		return deltaManifest{}, badUpload("delta manifest missing base_version")
	}
	return manifest, nil
}

func copyReusedFile(ctx context.Context, oldRoot *os.Root, srcName string, dstRoot *os.Root, dstName, wantHash string, remaining, maxUnpacked int64) (int64, error) {
	src, err := oldRoot.Open(filepath.FromSlash(srcName))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, ErrBaseMismatch
	}
	if err != nil {
		return 0, err
	}
	defer src.Close()

	info, err := src.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, ErrBaseMismatch
	}
	if info.Size() < 0 || info.Size() > remaining {
		return 0, badUpload("more than %d MB after unpacking", maxUnpacked>>20)
	}

	p := filepath.FromSlash(dstName)
	if err := dstRoot.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return 0, err
	}
	dst, err := dstRoot.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(contextReader{ctx, src}, remaining+1))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	if n > remaining {
		return 0, badUpload("more than %d MB after unpacking", maxUnpacked>>20)
	}
	if hex.EncodeToString(h.Sum(nil)) != wantHash {
		return 0, ErrBaseMismatch
	}
	return n, nil
}

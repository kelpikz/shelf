package sites

import (
	"context"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// Publish unpacks a .tar.gz into a new folder and makes it the Site at path.
// A replace keeps the Visibility and the archive state of the Site.
func (s *Sites) Publish(ctx context.Context, path string, kind Kind, tarGz io.Reader) (Site, error) {
	return s.publish(ctx, path, kind, tarGz, false)
}

// PublishNew is Publish for a free path. It returns ErrSiteExists, and changes
// nothing, if a Site is there.
func (s *Sites) PublishNew(ctx context.Context, path string, kind Kind, tarGz io.Reader) (Site, error) {
	return s.publish(ctx, path, kind, tarGz, true)
}

func (s *Sites) publish(ctx context.Context, path string, kind Kind, tarGz io.Reader, onlyNew bool) (Site, error) {
	if err := s.validateUpload(ctx, path, kind); err != nil {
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
	staged, err := s.stageUpload(ctx, path, kind, tarGz)
	if err != nil {
		return Site{}, err
	}
	defer staged.discard()
	return s.installSite(ctx, staged, onlyNew)
}

// validateUpload checks the path and kind before taking the upload slot.
func (s *Sites) validateUpload(ctx context.Context, path string, kind Kind) error {
	if _, _, err := s.Check(ctx, path); err != nil {
		return err
	}
	if kind != File && kind != Folder {
		return badUpload("unknown kind %q", kind)
	}
	return nil
}

// beginUpload takes the one upload slot without waiting. It returns
// ErrUploadBusy if another upload holds it. Call release when done.
func (s *Sites) beginUpload() (release func(), err error) {
	select {
	case s.upload <- struct{}{}:
		return func() { <-s.upload }, nil
	default:
		return nil, ErrUploadBusy
	}
}

// prepareUploadStorage makes the data dir and checks the free disk space.
func (s *Sites) prepareUploadStorage(ctx context.Context) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	return s.checkStorage(ctx)
}

// A staged upload owns its folder until the database points to it.
type stagedUpload struct {
	path, file, folder, dir string
	kind                    Kind
	installed               bool
}

// stageUpload unpacks into a new <path>-<uuid> folder. The live Site does
// not change. On error or cancel, the folder is removed.
func (s *Sites) stageUpload(ctx context.Context, path string, kind Kind, tarGz io.Reader) (*stagedUpload, error) {
	upload := &stagedUpload{path: path, kind: kind, folder: path + "-" + uuid.NewString()}
	upload.dir = filepath.Join(s.dir, upload.folder)
	file, err := s.unpack(ctx, upload.dir, kind, contextReader{ctx, tarGz})
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		upload.discard()
		return nil, err
	}
	upload.file = file
	return upload, nil
}

// discard removes the staged folder unless commitStaged put it live.
func (u *stagedUpload) discard() {
	if !u.installed {
		os.RemoveAll(u.dir)
	}
}

// installSite switches the record before removing the old files. The lock
// covers installation and deletion, while unpacking stays outside the lock.
func (s *Sites) installSite(ctx context.Context, upload *stagedUpload, onlyNew bool) (Site, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, found, err := s.Get(ctx, upload.path)
	if err != nil {
		return Site{}, err
	}
	if found && onlyNew {
		return Site{}, ErrSiteExists
	}
	return s.commitStaged(ctx, upload, old.folder, func(ctx context.Context) error {
		now := s.Now().Unix()
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO sites (path, kind, file, folder, visibility, archived, created_at, updated_at, name)
			 VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?)
			 ON CONFLICT (path) DO UPDATE SET kind = excluded.kind, file = excluded.file,
			   folder = excluded.folder, updated_at = excluded.updated_at`,
			upload.path, upload.kind, upload.file, upload.folder, Private, now, now, upload.path)
		return err
	})
}

// commitStaged runs write, which points the record to the staged folder, then
// removes oldFolder ("" for a new Site). The caller holds s.mu. write must use
// its own ctx: it has no cancel.
func (s *Sites) commitStaged(ctx context.Context, staged *stagedUpload, oldFolder string, write func(context.Context) error) (Site, error) {
	if err := ctx.Err(); err != nil {
		return Site{}, err
	}
	// A cancel during the write can hide a commit, and discard would then
	// remove the live files.
	ctx = context.WithoutCancel(ctx)
	if err := write(ctx); err != nil {
		return Site{}, err
	}
	// Keep the installed files even if the following read fails.
	staged.installed = true
	if oldFolder != "" {
		s.removeFolder(oldFolder)
	}
	site, _, err := s.Get(ctx, staged.path)
	return site, err
}

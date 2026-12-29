package api

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/kelpikz/shelf/server/internal/sites"
)

const maxPage = 1000

func (a *API) listFiles(w http.ResponseWriter, r *http.Request) {
	query, ok := readQuery(w, r)
	if !ok {
		return
	}
	limit := 0 // no limit
	if v := query.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPage {
			writeError(w, http.StatusBadRequest, "bad_query", fmt.Sprintf("Set limit to a whole number from 1 to %d.", maxPage))
			return
		}
		limit = n
	}
	site, files, err := a.Sites.Files(r.Context(), r.PathValue("path"), folderParam(query))
	if err != nil {
		fetchError(w, err)
		return
	}
	total := len(files)
	files, next := page(files, query.Get("cursor"), limit)
	setETag(w, site)
	writeJSON(w, http.StatusOK, struct {
		Site       siteResponse  `json:"site"`
		Files      []sites.Entry `json:"files"`
		Total      int           `json:"total"`
		NextCursor string        `json:"next_cursor,omitempty"`
	}{a.siteResponse(site), files, total, next})
}

// page gives the files after cursor, at most limit of them if limit is not
// 0. next is empty on the last page.
func page(files []sites.Entry, cursor string, limit int) (rest []sites.Entry, next string) {
	for len(files) > 0 && files[0].Name <= cursor {
		files = files[1:]
	}
	if limit > 0 && len(files) > limit {
		return files[:limit], files[limit-1].Name
	}
	return files, ""
}

func (a *API) downloadArchive(w http.ResponseWriter, r *http.Request) {
	query, ok := readQuery(w, r)
	if !ok {
		return
	}
	if err := a.extendDeadlines(w); err != nil {
		serverError(w, err)
		return
	}
	site, files, err := a.Sites.Files(r.Context(), r.PathValue("path"), folderParam(query))
	if err != nil {
		fetchError(w, err)
		return
	}
	setETag(w, site)
	w.Header().Set("X-Shelf-Site-Kind", string(site.Kind))
	w.Header().Set("Content-Type", "application/gzip")
	if r.Method == http.MethodHead { // GET patterns match HEAD too
		w.WriteHeader(http.StatusOK)
		return
	}
	out := &startWriter{Writer: w}
	err = a.Sites.WriteArchive(out, site, files)
	if err != nil && out.started {
		abort(r, err)
	}
	if err != nil { // the status is not sent yet
		w.Header().Del("ETag")
		w.Header().Del("X-Shelf-Site-Kind")
		fetchError(w, err)
	}
}

// startWriter records if the body started. After that, the status is sent.
type startWriter struct {
	io.Writer
	started bool
}

func (w *startWriter) Write(p []byte) (int, error) {
	w.started = true
	return w.Writer.Write(p)
}

func (a *API) downloadFile(w http.ResponseWriter, r *http.Request) {
	if err := a.extendDeadlines(w); err != nil {
		serverError(w, err)
		return
	}
	site, f, size, err := a.Sites.OpenFile(r.Context(), r.PathValue("path"), r.PathValue("name"))
	if err != nil {
		fetchError(w, err)
		return
	}
	defer f.Close()
	setETag(w, site)
	w.Header().Set("X-Shelf-Site-Kind", string(site.Kind))
	// Never the real type: HTML from a Site must not run on the admin host.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	// Not http.ServeContent: it can answer 304 or 206, and it hides read errors.
	if _, err := io.CopyN(w, f, size); err != nil {
		abort(r, err)
	}
}

// abort drops the connection, so the client does not take a part of the body
// for all of it. The status is already sent.
func abort(r *http.Request, err error) {
	log.Printf("api: %s stopped: %v", r.URL.Path, err)
	panic(http.ErrAbortHandler)
}

// extendDeadlines replaces the short server timeouts for a download. The read
// deadline counts too: when it passes, net/http cancels the request.
func (a *API) extendDeadlines(w http.ResponseWriter) error {
	deadline := time.Now().Add(a.UploadTimeout)
	controller := http.NewResponseController(w)
	for _, set := range []func(time.Time) error{controller.SetReadDeadline, controller.SetWriteDeadline} {
		if err := set(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
	return nil
}

// readQuery refuses a broken query. r.URL.Query drops the bad parts, and
// without its folder a request would get the whole Site.
func readQuery(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_query", "The query is not valid.")
		return nil, false
	}
	return query, true
}

func folderParam(query url.Values) *string {
	if !query.Has("folder") {
		return nil
	}
	folder := query.Get("folder")
	return &folder
}

func setETag(w http.ResponseWriter, site sites.Site) {
	w.Header().Set("ETag", `"`+site.Version()+`"`)
}

func fetchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sites.ErrBadPath), errors.Is(err, sites.ErrReserved):
		siteError(w, err)
	case errors.Is(err, sites.ErrBadFile):
		writeError(w, http.StatusBadRequest, "bad_file", "The file or folder name is not valid.")
	case errors.Is(err, sites.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "No Site at this path.")
	case errors.Is(err, sites.ErrNoFolders):
		writeError(w, http.StatusNotFound, "not_found", "This Site is one file. It has no folders.")
	case errors.Is(err, sites.ErrFolderNotFound):
		writeError(w, http.StatusNotFound, "not_found", "Folder not found.")
	case errors.Is(err, sites.ErrFileNotFound):
		writeError(w, http.StatusNotFound, "not_found", "File not found.")
	case errors.Is(err, sites.ErrIsFolder):
		writeError(w, http.StatusNotFound, "is_a_folder", "This path is a folder, not a file.")
	case errors.Is(err, sites.ErrSiteChanged):
		writeError(w, http.StatusConflict, "site_changed", "The Site changed during the request. Try again.")
	default:
		serverError(w, err)
	}
}

package api

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"

	"github.com/kelpikz/shelf/server/internal/sites"
)

// putFile adds or replaces one file of a folder Site. The body is the file.
func (a *API) putFile(w http.ResponseWriter, r *http.Request) {
	if !a.checkPutRequest(w, r) {
		return
	}
	r, cancel, err := a.limitUploadRequest(w, r, a.Sites.MaxFile())
	if err != nil {
		serverError(w, err)
		return
	}
	defer cancel()

	put := a.Sites.PutFile
	if r.Header.Get("If-None-Match") != "" { // "*": the client did not agree to replace a file
		put = a.Sites.PutNewFile
	}
	site, replaced, err := put(r.Context(), r.PathValue("path"), r.PathValue("name"), r.Body)
	if err != nil {
		if r.Context().Err() != nil {
			err = r.Context().Err()
		}
		putError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Site     siteResponse `json:"site"`
		Replaced bool         `json:"replaced"`
	}{a.siteResponse(site), replaced})
}

// checkPutRequest checks the headers without reading the body. On failure it
// writes the response.
func (a *API) checkPutRequest(w http.ResponseWriter, r *http.Request) bool {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/octet-stream" {
		writeError(w, http.StatusUnsupportedMediaType, "bad_request", "Send the file with Content-Type: application/octet-stream.")
		return false
	}
	if r.Header.Get("Content-Encoding") != "" {
		writeError(w, http.StatusUnsupportedMediaType, "bad_request", "Send the file without Content-Encoding.")
		return false
	}
	// To ignore these headers could replace a file that the client wants to
	// keep, or store a part as the whole file.
	if len(r.Header.Values("Content-Range")) > 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "Send the whole file without Content-Range.")
		return false
	}
	if len(r.Header.Values("If-Match")) > 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "If-Match is not supported.")
		return false
	}
	if len(r.Header.Values("If-Unmodified-Since")) > 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "If-Unmodified-Since is not supported.")
		return false
	}
	if vals := r.Header.Values("If-None-Match"); len(vals) > 0 && (len(vals) != 1 || strings.TrimSpace(vals[0]) != "*") {
		writeError(w, http.StatusBadRequest, "bad_request", "Only If-None-Match: * is supported.")
		return false
	}
	if r.ContentLength > a.Sites.MaxFile() {
		putError(w, sites.ErrUploadTooLarge)
		return false
	}
	return true
}

func putError(w http.ResponseWriter, err error) {
	var bodyLimit *http.MaxBytesError
	var timeout net.Error
	switch {
	case errors.Is(err, sites.ErrBadPath), errors.Is(err, sites.ErrReserved),
		errors.Is(err, sites.ErrUploadBusy), errors.Is(err, sites.ErrStorageFull):
		siteError(w, err) // these messages also fit one file
	case errors.Is(err, sites.ErrBadFile):
		writeError(w, http.StatusBadRequest, "bad_file", "The file name is not valid.")
	case errors.Is(err, sites.ErrSiteFull):
		writeError(w, http.StatusBadRequest, "site_full", "The Site is full. With this file, it is too large or has too many files. Download the Site, remove the files that you do not need, and upload the full Site again.")
	case errors.Is(err, sites.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "No Site at this path.")
	case errors.Is(err, sites.ErrNotFolder):
		writeError(w, http.StatusConflict, "not_a_folder", "This Site is one file. Only folder Sites can hold extra files.")
	case errors.Is(err, sites.ErrFileConflict):
		writeError(w, http.StatusConflict, "file_conflict", "A file and a folder cannot share the same path.")
	case errors.Is(err, sites.ErrFileExists):
		writeError(w, http.StatusPreconditionFailed, "file_exists", "This file already exists in the Site. Nothing was uploaded.")
	case errors.Is(err, sites.ErrUploadTooLarge), errors.As(err, &bodyLimit):
		writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "The file is too large.")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.Is(err, io.ErrUnexpectedEOF), // the body is shorter than Content-Length
		errors.As(err, &timeout) && timeout.Timeout():
		writeError(w, http.StatusRequestTimeout, "upload_timeout", "The upload stopped. Check the Site before trying again.")
	default:
		serverError(w, err)
	}
}

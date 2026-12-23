// Package api is the JSON API for the CLI, under /api/v1/ on the admin host.
// It accepts only CLI keys (Authorization: Bearer), never the session cookie,
// so a web page cannot call it in the name of the Owner.
package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kelpikz/shelf/server/internal/auth"
	"github.com/kelpikz/shelf/server/internal/sites"
)

const maxBody = 4 << 10 // JSON bodies are small; uploads get their own limit

type API struct {
	AdminURL      string // origin of the admin host, for the approval link
	CLI           *auth.CLI
	Sites         *sites.Sites
	FilesURL      string
	UploadTimeout time.Duration
}

func New(adminURL, filesURL string, cli *auth.CLI, s *sites.Sites) *API {
	return &API{AdminURL: adminURL, CLI: cli, Sites: s, FilesURL: filesURL, UploadTimeout: 120 * time.Second}
}

func (a *API) Handler() http.Handler {
	// Routes on protected need a valid key.
	protected := http.NewServeMux()
	protected.HandleFunc("POST /api/v1/cli/logout", a.logout)
	protected.HandleFunc("GET /api/v1/cli/key", a.keyInfo)
	protected.HandleFunc("PATCH /api/v1/cli/key", a.updateKey)
	protected.HandleFunc("GET /api/v1/limits", a.limits)
	protected.HandleFunc("GET /api/v1/sites/{path}", a.checkPath)
	protected.HandleFunc("GET /api/v1/sites", a.listSites)
	protected.HandleFunc("PATCH /api/v1/sites/{path}", a.updateSite)
	protected.HandleFunc("DELETE /api/v1/sites/{path}", a.deleteSite)
	protected.HandleFunc("PUT /api/v1/sites/{path}", a.uploadSite)
	protected.HandleFunc("/", notFound)

	// Open routes: the CLI has no key yet. More specific patterns win over /api/v1/.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/cli/login", a.startLogin)
	mux.HandleFunc("POST /api/v1/cli/login/poll", a.poll)
	mux.Handle("/api/v1/", a.requireKey(protected))
	mux.HandleFunc("/", notFound)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func (a *API) startLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceName string `json:"device_name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	login, err := a.CLI.StartLogin(r.Context(), req.DeviceName, clientIP(r))
	if errors.Is(err, auth.ErrTooManyLogins) {
		writeError(w, http.StatusTooManyRequests, "too_many_logins", err.Error())
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code":      login.DeviceCode,
		"user_code":        login.UserCode,
		"verification_uri": a.AdminURL + "/cli/approve",
		"expires_in":       int(a.CLI.LoginTTL.Seconds()),
		"interval":         int(a.CLI.PollEvery.Seconds()),
	})
}

func (a *API) poll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	waitSec := parsePollWait(r)
	var (
		status auth.PollStatus
		key    auth.NewKey
		err    error
	)
	if waitSec > 0 {
		status, key, err = a.CLI.PollLong(r.Context(), req.DeviceCode, time.Duration(waitSec)*time.Second)
	} else {
		status, key, err = a.CLI.Poll(r.Context(), req.DeviceCode)
	}
	if err != nil {
		serverError(w, err)
		return
	}
	if waitSec > 0 {
		w.Header().Set("Preference-Applied", "wait="+strconv.Itoa(waitSec))
	}
	resp := map[string]any{"status": string(status)}
	if key.Key != "" {
		resp["key"] = key.Key
		resp["device_name"] = key.DeviceName
		resp["expires_at"] = key.ExpiresAt.Unix()
	}
	writeJSON(w, http.StatusOK, resp)
}

// parsePollWait reads optional RFC 7240 "Prefer: wait=<seconds>" or "?wait=<seconds>",
// clamped to 0..auth.MaxPollWait in whole seconds.
func parsePollWait(r *http.Request) int {
	maxSec := int(auth.MaxPollWait / time.Second)
	for _, header := range r.Header.Values("Prefer") {
		for _, item := range strings.Split(header, ",") {
			pref, _, _ := strings.Cut(item, ";")
			name, val, ok := strings.Cut(pref, "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(name), "wait") {
				continue
			}
			val = strings.Trim(strings.TrimSpace(val), `"`)
			if secs, ok := parseWaitSeconds(val, maxSec); ok {
				return secs
			}
		}
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("wait")); raw != "" {
		if secs, ok := parseWaitSeconds(raw, maxSec); ok {
			return secs
		}
	}
	return 0
}

func parseWaitSeconds(raw string, maxSec int) (int, bool) {
	if raw == "" {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n > maxSec {
		return maxSec, true
	}
	return n, true
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	if err := a.CLI.Revoke(r.Context(), keyFrom(r.Context()).ID); err != nil {
		serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// keyInfo describes the key that sends the request. A cancelled or ended key
// gets 401.
// limits gives the upload limits, so the CLI checks the same values.
func (a *API) limits(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int64{
		"max_upload_bytes":       a.Sites.MaxUpload,
		"max_unpacked_bytes":     a.Sites.MaxUnpacked,
		"max_files":              int64(a.Sites.MaxFiles),
		"upload_timeout_seconds": int64(a.UploadTimeout / time.Second),
	})
}

func (a *API) keyInfo(w http.ResponseWriter, r *http.Request) {
	writeConditionalJSON(w, r, keyResponse(keyFrom(r.Context())))
}

// updateKey changes the key that sends the request. Only the KeyChanges
// fields are allowed in the body.
func (a *API) updateKey(w http.ResponseWriter, r *http.Request) {
	var ch auth.KeyChanges
	if !readJSON(w, r, &ch) {
		return
	}
	key, ok, err := a.CLI.UpdateKey(r.Context(), keyFrom(r.Context()).ID, ch)
	if errors.Is(err, auth.ErrBadName) {
		writeError(w, http.StatusBadRequest, "bad_name", auth.BadNameMessage)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	if !ok { // cancelled after the key check
		writeError(w, http.StatusUnauthorized, "unauthorized", "The key is not valid. Log in with: shelf login")
		return
	}
	writeJSON(w, http.StatusOK, keyResponse(key))
}

type cliKeyResponse struct {
	DeviceName string `json:"device_name"`
	ExpiresAt  int64  `json:"expires_at"`
}

func keyResponse(key auth.Key) cliKeyResponse {
	return cliKeyResponse{DeviceName: key.DeviceName, ExpiresAt: key.ExpiresAt.Unix()}
}

type keyCtx struct{}

// requireKey runs next only for a valid Bearer key and puts the key in the
// request context. Otherwise key writes the error.
func (a *API) requireKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := a.key(w, r)
		if !ok {
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyCtx{}, key)))
	})
}

// keyFrom returns the key that requireKey checked. Outside requireKey it is empty.
func keyFrom(ctx context.Context) auth.Key {
	key, _ := ctx.Value(keyCtx{}).(auth.Key)
	return key
}

func notFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "not_found", "No such API request.")
}

// key checks the Bearer key. If the check fails, it writes the response and
// reports false.
func (a *API) key(w http.ResponseWriter, r *http.Request) (auth.Key, bool) {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Log in with: shelf login")
		return auth.Key{}, false
	}
	key, ok, err := a.CLI.CheckKey(r.Context(), token)
	if err != nil {
		serverError(w, err)
		return auth.Key{}, false
	}
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "The key is not valid. Log in with: shelf login")
		return auth.Key{}, false
	}
	return key, true
}

// readJSON requires Content-Type: application/json. A cross-site form cannot
// send that type without a CORS preflight, and the API answers no preflight.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "bad_request", "Send JSON.")
		return false
	}
	// The whole body must fit in maxBody. Only the fields in v are allowed,
	// and nothing may follow the first value.
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err = dec.Decode(v); err == nil {
			if _, end := dec.Token(); end != io.EOF {
				err = errors.New("data after the JSON value")
			}
		}
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "The JSON body is not valid.")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		log.Printf("api: marshal: %v", err)
		b = []byte(`{"error":{"code":"server_error","message":"Something went wrong."}}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	w.Write(b)
}

// writeConditionalJSON writes a compact JSON response with a strong ETag and
// answers 304 Not Modified (0 body bytes) when If-None-Match matches.
func writeConditionalJSON(w http.ResponseWriter, r *http.Request, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		serverError(w, err)
		return
	}
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && ifNoneMatch(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(b)
	}
}

// ifNoneMatch evaluates If-None-Match per RFC 9110 section 13.1.2 (weak comparison).
func ifNoneMatch(headers []string, etag string) bool {
	target := strings.TrimPrefix(etag, "W/")
	for _, h := range headers {
		s := h
		for {
			s = strings.TrimLeft(s, ", \t")
			if s == "" {
				break
			}
			if s[0] == '*' {
				rest := strings.TrimSpace(s[1:])
				if rest == "" || rest[0] == ',' {
					return true
				}
				break
			}
			tag, rest, ok := scanETag(s)
			if !ok {
				break
			}
			if strings.TrimPrefix(tag, "W/") == target {
				return true
			}
			s = strings.TrimSpace(rest)
			if s == "" || s[0] != ',' {
				break
			}
			s = s[1:]
		}
	}
	return false
}

// scanETag reads one entity-tag (optional W/ prefix + quoted string) from s.
func scanETag(s string) (tag, rest string, ok bool) {
	start := 0
	if strings.HasPrefix(s, "W/") {
		start = 2
	}
	if start >= len(s) || s[start] != '"' {
		return "", "", false
	}
	end := strings.IndexByte(s[start+1:], '"')
	if end < 0 {
		return "", "", false
	}
	end += start + 2
	return s[:end], s[end:], true
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func serverError(w http.ResponseWriter, err error) {
	log.Printf("api: %v", err)
	writeError(w, http.StatusInternalServerError, "server_error", "Something went wrong.")
}

// clientIP is the IP of the client. Behind nginx, RemoteAddr is nginx, so the
// last X-Forwarded-For entry (the one nginx added) is used. The header is
// trusted only from a loopback or private address; a client on the internet
// can send any X-Forwarded-For. The result is shown to the Owner only.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !(ip.IsLoopback() || ip.IsPrivate()) {
		return host
	}
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return host
	}
	parts := strings.Split(xff, ",")
	return strings.TrimSpace(parts[len(parts)-1])
}

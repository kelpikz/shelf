package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kelpikz/shelf/server/internal/sites"
)

func (ts *testServer) apiRequest(r *http.Request) *http.Response {
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	return w.Result()
}

func TestCLILoginLongPollOverAPI(t *testing.T) {
	ts := newServer(t)
	ts.cli.PollEvery = 5 * time.Second
	ts.cli.MaxOpen = 20

	startLogin := func() cliLogin {
		t.Helper()
		resp := ts.apiPost("/cli/login", "", map[string]string{"device_name": "laptop"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login: got %d", resp.StatusCode)
		}
		return decode[cliLogin](t, resp)
	}

	pollWith := func(ctx context.Context, path, prefer, deviceCode string) *http.Response {
		b, _ := json.Marshal(map[string]string{"device_code": deviceCode})
		r := httptest.NewRequest("POST", adminURL+"/api/v1"+path, bytes.NewReader(b)).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		if prefer != "" {
			r.Header.Set("Prefer", prefer)
		}
		return ts.apiRequest(r)
	}

	// 1. Default poll (no Prefer header) returns immediately with no Preference-Applied.
	login := startLogin()
	start := time.Now()
	resp := pollWith(context.Background(), "/cli/login/poll", "", login.DeviceCode)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("default poll: got %d", resp.StatusCode)
	}
	if pa := resp.Header.Get("Preference-Applied"); pa != "" {
		t.Fatalf("default poll had Preference-Applied %q", pa)
	}
	if got := decode[pollAnswer](t, resp); got.Status != "wait" {
		t.Fatalf("default poll: %+v", got)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("default poll blocked for %v", time.Since(start))
	}

	// Invalid Prefer values fall back to immediate poll.
	for _, bad := range []string{"wait=0", "wait=-5", "wait=abc", "respond-async"} {
		l := startLogin()
		r := pollWith(context.Background(), "/cli/login/poll", bad, l.DeviceCode)
		if r.StatusCode != http.StatusOK || r.Header.Get("Preference-Applied") != "" {
			t.Fatalf("Prefer %q: got %d Preference-Applied=%q", bad, r.StatusCode, r.Header.Get("Preference-Applied"))
		}
	}

	// 2. Long-poll with Prefer: wait=20 wakes immediately on Owner approval.
	loginApprove := startLogin()
	done := make(chan *http.Response, 1)
	start = time.Now()
	go func() {
		done <- pollWith(context.Background(), "/cli/login/poll", "wait=20", loginApprove.DeviceCode)
	}()

	time.Sleep(30 * time.Millisecond)
	c, csrf := ts.login(t)
	approveResp := ts.adminPost(c, adminURL, "/cli/approve/approve", url.Values{
		"csrf": {csrf}, "code": {loginApprove.UserCode}, "device_name": {"Work laptop"},
	})
	if approveResp.StatusCode != http.StatusOK {
		t.Fatalf("approve: got %d", approveResp.StatusCode)
	}

	resp = <-done
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("long-poll approve: got %d", resp.StatusCode)
	}
	if pa := resp.Header.Get("Preference-Applied"); pa != "wait=20" {
		t.Fatalf("Preference-Applied: got %q, want wait=20", pa)
	}
	if got := decode[pollAnswer](t, resp); got.Status != "approved" || got.Key == "" || got.DeviceName != "Work laptop" {
		t.Fatalf("long-poll approve answer: %+v", got)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("long-poll approve took %v", elapsed)
	}

	// 3. Long-poll clamps Prefer: wait=99 to wait=20 and wakes immediately on Owner denial.
	loginDeny := startLogin()
	done = make(chan *http.Response, 1)
	go func() {
		done <- pollWith(context.Background(), "/cli/login/poll", "respond-async, wait=99", loginDeny.DeviceCode)
	}()

	time.Sleep(30 * time.Millisecond)
	denyResp := ts.adminPost(c, adminURL, "/cli/approve/deny", url.Values{
		"csrf": {csrf}, "code": {loginDeny.UserCode},
	})
	if denyResp.StatusCode != http.StatusOK {
		t.Fatalf("deny: got %d", denyResp.StatusCode)
	}

	resp = <-done
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("long-poll deny: got %d", resp.StatusCode)
	}
	if pa := resp.Header.Get("Preference-Applied"); pa != "wait=20" {
		t.Fatalf("clamped Preference-Applied: got %q, want wait=20", pa)
	}
	if got := decode[pollAnswer](t, resp); got.Status != "denied" || got.Key != "" {
		t.Fatalf("long-poll deny answer: %+v", got)
	}

	// 4. Query param ?wait=1 times out cleanly with {"status":"wait"}.
	loginTimeout := startLogin()
	start = time.Now()
	resp = pollWith(context.Background(), "/cli/login/poll?wait=1", "", loginTimeout.DeviceCode)
	elapsed = time.Since(start)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("long-poll timeout: got %d", resp.StatusCode)
	}
	if pa := resp.Header.Get("Preference-Applied"); pa != "wait=1" {
		t.Fatalf("query Preference-Applied: got %q, want wait=1", pa)
	}
	if raw := body(resp); raw != `{"status":"wait"}` {
		t.Fatalf("timeout body: got %q, want compact JSON without trailing newline", raw)
	}
	if elapsed < 900*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("wait=1 elapsed %v", elapsed)
	}

	// 5. Request context cancellation returns wait cleanly (no 500).
	ts.cli.MaxOpen = 10
	loginCancel := startLogin()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	resp = pollWith(ctx, "/cli/login/poll", "wait=20", loginCancel.DeviceCode)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("canceled long-poll: got %d", resp.StatusCode)
	}
	if got := decode[pollAnswer](t, resp); got.Status != "wait" {
		t.Fatalf("canceled long-poll answer: %+v", got)
	}
}

func TestConditionalAPIETagsAndCompactJSON(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "work-pc")
	ts.publish(t, "notes", map[string]string{"index.html": "<h1>Notes</h1>"})
	ts.publish(t, "old", map[string]string{"index.html": "<h1>Old</h1>"})
	if err := ts.sites.SetArchived(context.Background(), "old", true); err != nil {
		t.Fatal(err)
	}

	get := func(path, inm string) *http.Response {
		r := httptest.NewRequest("GET", adminURL+"/api/v1"+path, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		if inm != "" {
			r.Header.Set("If-None-Match", inm)
		}
		return ts.apiRequest(r)
	}

	// Check GET /api/v1/sites strong ETag, exact Content-Length, no trailing newline.
	resp := get("/sites", "")
	rawSites := body(resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /sites: %d", resp.StatusCode)
	}
	if strings.HasSuffix(rawSites, "\n") {
		t.Fatalf("GET /sites has trailing newline: %q", rawSites)
	}
	if gotCL := resp.Header.Get("Content-Length"); gotCL != strconv.Itoa(len(rawSites)) {
		t.Fatalf("Content-Length %q, want %d", gotCL, len(rawSites))
	}
	sitesETag := resp.Header.Get("ETag")
	if len(sitesETag) != 18 || !strings.HasPrefix(sitesETag, `"`) || !strings.HasSuffix(sitesETag, `"`) {
		t.Fatalf("GET /sites ETag %q, want strong 16-hex quoted tag", sitesETag)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /sites Cache-Control %q", resp.Header.Get("Cache-Control"))
	}

	// Matching If-None-Match variants (exact, weak W/, comma list, wildcard *).
	for _, inm := range []string{
		sitesETag,
		"W/" + sitesETag,
		`"other", ` + sitesETag + `, W/"third"`,
		`"a,b", W/` + sitesETag,
		"*",
	} {
		r := get("/sites", inm)
		if r.StatusCode != http.StatusNotModified {
			t.Errorf("If-None-Match %s: got %d, want 304", inm, r.StatusCode)
		}
		if b := body(r); len(b) != 0 {
			t.Errorf("If-None-Match %s: got %d body bytes, want 0", inm, len(b))
		}
		if r.Header.Get("ETag") != sitesETag {
			t.Errorf("If-None-Match %s: ETag %q, want %q", inm, r.Header.Get("ETag"), sitesETag)
		}
		if r.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("If-None-Match %s: Cache-Control %q, want no-store", inm, r.Header.Get("Cache-Control"))
		}
	}

	// Non-matching If-None-Match returns 200.
	for _, inm := range []string{`"0000000000000000"`, `w/` + sitesETag} {
		r := get("/sites", inm)
		if r.StatusCode != http.StatusOK {
			t.Errorf("non-matching If-None-Match %s: got %d, want 200", inm, r.StatusCode)
		}
	}

	// Mutating a Site changes the ETag so old If-None-Match returns 200 with new data.
	if err := ts.sites.SetVisibility(context.Background(), "notes", sites.Public); err != nil {
		t.Fatal(err)
	}
	resp = get("/sites", sitesETag)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("after site change: got %d, want 200", resp.StatusCode)
	}
	newSitesETag := resp.Header.Get("ETag")
	if newSitesETag == sitesETag {
		t.Fatalf("ETag did not change after site update: %q", newSitesETag)
	}

	// Check GET /api/v1/cli/key ETag, 304, rename invalidation, and revoke 401.
	keyResp := get("/cli/key", "")
	rawKey := body(keyResp)
	if keyResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /cli/key: %d", keyResp.StatusCode)
	}
	if strings.HasSuffix(rawKey, "\n") {
		t.Fatalf("GET /cli/key has trailing newline: %q", rawKey)
	}
	if keyResp.Header.Get("Content-Length") != strconv.Itoa(len(rawKey)) {
		t.Fatalf("GET /cli/key Content-Length %q, want %d", keyResp.Header.Get("Content-Length"), len(rawKey))
	}
	keyETag := keyResp.Header.Get("ETag")
	if len(keyETag) != 18 || !strings.HasPrefix(keyETag, `"`) || !strings.HasSuffix(keyETag, `"`) {
		t.Fatalf("GET /cli/key ETag %q", keyETag)
	}

	notMod := get("/cli/key", keyETag)
	if notMod.StatusCode != http.StatusNotModified || len(body(notMod)) != 0 || notMod.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /cli/key 304: status=%d cc=%q", notMod.StatusCode, notMod.Header.Get("Cache-Control"))
	}

	// Rename key -> old ETag now yields 200 with updated device_name.
	if patchResp := ts.api("PATCH", "/cli/key", key, map[string]string{"device_name": "Home PC"}); patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /cli/key: %d", patchResp.StatusCode)
	}
	updatedKey := get("/cli/key", keyETag)
	if updatedKey.StatusCode != http.StatusOK {
		t.Fatalf("GET /cli/key after rename: got %d, want 200", updatedKey.StatusCode)
	}
	if updatedKey.Header.Get("ETag") == keyETag {
		t.Fatal("GET /cli/key ETag did not change after rename")
	}
	if got := decode[keyAnswer](t, updatedKey); got.DeviceName != "Home PC" {
		t.Fatalf("GET /cli/key after rename: %+v", got)
	}

	// Revoke key -> matching If-None-Match must still get 401 Unauthorized.
	if logoutResp := ts.apiPost("/cli/logout", key, nil); logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout: %d", logoutResp.StatusCode)
	}
	if unauth := get("/cli/key", updatedKey.Header.Get("ETag")); unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked key with If-None-Match: got %d, want 401", unauth.StatusCode)
	}
}

// rawHTTPExchange sends one HTTP/1.1 request over a fresh TCP connection and
// returns the parsed response, raw request bytes sent, and raw response bytes received.
func rawHTTPExchange(t *testing.T, addr, rawReq string) (status int, headers http.Header, bodyBytes []byte, reqBytes, respBytes int) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, rawReq); err != nil {
		t.Fatal(err)
	}
	rawResp, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(rawResp)), nil)
	if err != nil {
		t.Fatalf("parse raw response: %v\n%s", err, rawResp)
	}
	b, err := io.ReadAll(parsed.Body)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Body.Close()
	return parsed.StatusCode, parsed.Header, b, len(rawReq), len(rawResp)
}

func TestCompactJSONNoChunkedEncodingAndWireSavings(t *testing.T) {
	ts := newServer(t)
	key := ts.apiKey(t, "wire-test")
	for i := range 25 {
		path := fmt.Sprintf("site-%02d", i)
		ts.publish(t, path, map[string]string{"index.html": "<h1>" + path + "</h1>"})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "files-admin.example.com"
		ts.h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	// 1. Large GET /api/v1/sites (>4 KiB): exact Content-Length, no Transfer-Encoding: chunked, no trailing \n.
	sitesReq := fmt.Sprintf("GET /api/v1/sites HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", u.Host, key)
	status, hdr, bodyBytes, _, sites200Bytes := rawHTTPExchange(t, u.Host, sitesReq)
	if status != http.StatusOK {
		t.Fatalf("GET /sites: %d", status)
	}
	if len(bodyBytes) <= 2048 {
		t.Fatalf("expected >2 KiB JSON list, got %d bytes", len(bodyBytes))
	}
	if te := hdr.Get("Transfer-Encoding"); te != "" {
		t.Fatalf("unexpected Transfer-Encoding %q on compact JSON response", te)
	}
	if hdr.Get("Content-Length") != strconv.Itoa(len(bodyBytes)) {
		t.Fatalf("Content-Length %q, want %d", hdr.Get("Content-Length"), len(bodyBytes))
	}
	if bytes.HasSuffix(bodyBytes, []byte("\n")) {
		t.Fatal("GET /sites response had trailing newline")
	}

	// 2. Conditional GET /api/v1/sites -> 304 Not Modified with 0 body bytes.
	etag := hdr.Get("ETag")
	condReq := fmt.Sprintf("GET /api/v1/sites HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nIf-None-Match: %s\r\nConnection: close\r\n\r\n", u.Host, key, etag)
	status, _, condBody, _, sites304Bytes := rawHTTPExchange(t, u.Host, condReq)
	if status != http.StatusNotModified || len(condBody) != 0 {
		t.Fatalf("conditional GET /sites: status=%d body=%d", status, len(condBody))
	}
	sitesSavedPct := float64(sites200Bytes-sites304Bytes) / float64(sites200Bytes) * 100
	if sitesSavedPct < 90 {
		t.Fatalf("conditional GET /sites saved only %.1f%% (%d -> %d B)", sitesSavedPct, sites200Bytes, sites304Bytes)
	}

	// 3. Conditional GET /api/v1/cli/key -> 304 Not Modified.
	keyReq := fmt.Sprintf("GET /api/v1/cli/key HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", u.Host, key)
	status, keyHdr, keyBody, _, key200Bytes := rawHTTPExchange(t, u.Host, keyReq)
	if status != http.StatusOK || len(keyBody) == 0 {
		t.Fatalf("GET /cli/key: %d %d", status, len(keyBody))
	}
	keyCondReq := fmt.Sprintf("GET /api/v1/cli/key HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nIf-None-Match: %s\r\nConnection: close\r\n\r\n", u.Host, key, keyHdr.Get("ETag"))
	status, _, keyCondBody, _, key304Bytes := rawHTTPExchange(t, u.Host, keyCondReq)
	if status != http.StatusNotModified || len(keyCondBody) != 0 {
		t.Fatalf("conditional GET /cli/key: status=%d body=%d", status, len(keyCondBody))
	}

	// 4. Measure 20s device login: 4 interval polls (before) vs 1 long-poll (after).
	loginLegacy, err := ts.cli.StartLogin(context.Background(), "laptop", "")
	if err != nil {
		t.Fatal(err)
	}
	pollBody, _ := json.Marshal(map[string]string{"device_code": loginLegacy.DeviceCode})
	legacyPollReq := fmt.Sprintf(
		"POST /api/v1/cli/login/poll HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		u.Host, len(pollBody), pollBody,
	)
	legacyTotalBytes := 0
	for range 3 {
		st, _, _, reqB, respB := rawHTTPExchange(t, u.Host, legacyPollReq)
		if st != http.StatusOK {
			t.Fatalf("legacy wait poll: %d", st)
		}
		legacyTotalBytes += reqB + respB
	}
	if err := ts.cli.Approve(context.Background(), loginLegacy.UserCode, "Work laptop"); err != nil {
		t.Fatal(err)
	}
	st, _, _, reqB, respB := rawHTTPExchange(t, u.Host, legacyPollReq)
	if st != http.StatusOK {
		t.Fatalf("legacy approved poll: %d", st)
	}
	legacyTotalBytes += reqB + respB

	loginLong, err := ts.cli.StartLogin(context.Background(), "laptop", "")
	if err != nil {
		t.Fatal(err)
	}
	longPollBody, _ := json.Marshal(map[string]string{"device_code": loginLong.DeviceCode})
	longPollReq := fmt.Sprintf(
		"POST /api/v1/cli/login/poll HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nPrefer: wait=20\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		u.Host, len(longPollBody), longPollBody,
	)
	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = ts.cli.Approve(context.Background(), loginLong.UserCode, "Work laptop")
	}()
	st, longHdr, longRespBody, longReqB, longRespB := rawHTTPExchange(t, u.Host, longPollReq)
	if st != http.StatusOK || longHdr.Get("Preference-Applied") != "wait=20" || !bytes.Contains(longRespBody, []byte(`"status":"approved"`)) {
		t.Fatalf("long-poll login: status=%d pa=%q body=%s", st, longHdr.Get("Preference-Applied"), longRespBody)
	}
	longTotalBytes := longReqB + longRespB
	loginSavedPct := float64(legacyTotalBytes-longTotalBytes) / float64(legacyTotalBytes) * 100
	if loginSavedPct < 65 {
		t.Fatalf("long-poll saved only %.1f%% (%d -> %d B)", loginSavedPct, legacyTotalBytes, longTotalBytes)
	}

	t.Logf("WIRE MEASUREMENTS: 20s CLI login (4 polls vs 1 long-poll): %d B -> %d B (-%.1f%%)", legacyTotalBytes, longTotalBytes, loginSavedPct)
	t.Logf("WIRE MEASUREMENTS: GET /api/v1/sites (25 sites, 200 vs 304): %d B -> %d B (-%.1f%%, body %d B -> 0 B)", sites200Bytes, sites304Bytes, sitesSavedPct, len(bodyBytes))
	t.Logf("WIRE MEASUREMENTS: GET /api/v1/cli/key (200 vs 304): %d B -> %d B (-%.1f%%, body %d B -> 0 B)", key200Bytes, key304Bytes, float64(key200Bytes-key304Bytes)/float64(key200Bytes)*100, len(keyBody))
}

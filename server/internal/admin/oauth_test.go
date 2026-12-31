package admin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/kelpikz/shelf/server/internal/auth"
	"github.com/kelpikz/shelf/server/internal/sites"
	"github.com/kelpikz/shelf/server/internal/store"
)

func oauthApp(t *testing.T) (http.Handler, *http.Cookie, string) {
	return oauthAppAs(t, ownerID)
}

func oauthAppAs(t *testing.T, identity auth.Identity) (http.Handler, *http.Cookie, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	sessions := auth.NewSessions(db)
	token, sess, err := sessions.Create(context.Background(), auth.OwnerProfile{DisplayName: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	a := New(owner, 1, adminURL, filesURL, &fakeGitHub{id: identity}, sessions, auth.NewCLI(db), sites.New(db, dir))
	a.OAuth = auth.NewOAuth(db)
	a.MCPResource = "http://localhost:8081/mcp"
	a.MCPSecret = strings.Repeat("s", 32)
	return a.Handler(), &http.Cookie{Name: sessionCookie, Value: token}, sess.CSRF
}

// localClient registers an app with the callback of authorizationQuery.
func localClient(t *testing.T, h http.Handler) string {
	t.Helper()
	var app struct {
		ID string `json:"client_id"`
	}
	resp := register(h, `{"client_name":"Local app","redirect_uris":["http://localhost:8091/callback"]}`)
	if err := json.NewDecoder(resp.Body).Decode(&app); err != nil || app.ID == "" {
		t.Fatalf("register: %d %v", resp.StatusCode, err)
	}
	return app.ID
}

func authorizationQuery(client string) url.Values {
	sum := sha256.Sum256([]byte(strings.Repeat("v", 43)))
	return url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {"http://localhost:8091/callback"}, "resource": {"http://localhost:8081/mcp"}, "scope": {"shelf:read"}, "state": {"test-state"}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}}
}

func formRequest(path string, values url.Values) *http.Request {
	r := httptest.NewRequest("POST", adminURL+path, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestOAuthRequiresOwnerApprovalAndRejectsUnsafeRequests(t *testing.T) {
	h, c, csrf := oauthApp(t)
	client := localClient(t, h)
	for _, field := range []string{"redirect_uri", "client_id", "resource", "code_challenge_method", "scope"} {
		q := authorizationQuery(client)
		q.Set(field, "https://evil.example")
		resp := do(h, httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+q.Encode(), nil))
		if resp.StatusCode != 400 || resp.Header.Get("Location") != "" {
			t.Fatalf("%s: status %d location %q", field, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	q := authorizationQuery(client)
	q.Add("redirect_uri", "https://evil.example")
	if resp := do(h, httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+q.Encode(), nil)); resp.StatusCode != 400 {
		t.Fatal("duplicate parameter accepted")
	}
	resp := do(h, httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+authorizationQuery(client).Encode(), nil))
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/login" {
		t.Fatalf("no Owner: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	next := cookie(resp, oauthNextCookie)
	if next == nil {
		t.Fatal("login continuation missing")
	}
	loginReq := httptest.NewRequest("GET", adminURL+"/login", nil)
	loginReq.AddCookie(c)
	loginReq.AddCookie(next)
	resp = do(h, loginReq)
	if !strings.HasPrefix(resp.Header.Get("Location"), "/oauth/authorize?client_id=") {
		t.Fatal("login did not resume OAuth")
	}
	request := httptest.NewRequest("GET", adminURL+resp.Header.Get("Location"), nil)
	request.AddCookie(c)
	resp = do(h, request)
	body, _ := io.ReadAll(resp.Body)
	match := regexp.MustCompile(`name="request" value="([^"]+)"`).FindSubmatch(body)
	if resp.StatusCode != 200 || len(match) != 2 {
		t.Fatalf("approval page: %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self' http://localhost:8091;") {
		t.Fatal("approval policy blocks the callback redirect")
	}
	values := url.Values{"request": {string(match[1])}, "csrf": {csrf}, "decision": {"approve"}}
	bad := formRequest("/oauth/authorize", values)
	bad.AddCookie(c)
	if do(h, bad).StatusCode != 403 {
		t.Fatal("missing Origin accepted")
	}
	approved := formRequest("/oauth/authorize", values)
	approved.Header.Set("Origin", adminURL)
	approved.AddCookie(c)
	resp = do(h, approved)
	redirect, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != 303 || redirect.Query().Get("code") == "" || redirect.Query().Get("state") != "test-state" {
		t.Fatalf("approval: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	values = url.Values{"grant_type": {"authorization_code"}, "client_id": {client}, "code": {redirect.Query().Get("code")}, "redirect_uri": {"http://localhost:8091/callback"}, "resource": {"http://localhost:8081/mcp"}, "code_verifier": {strings.Repeat("v", 43)}}
	resp = do(h, formRequest("/oauth/token", values))
	var tokens auth.OAuthTokens
	if err := json.NewDecoder(resp.Body).Decode(&tokens); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || tokens.AccessToken == "" || tokens.RefreshToken == "" {
		t.Fatalf("token: %d", resp.StatusCode)
	}
	check := httptest.NewRequest("GET", adminURL+"/oauth/session?resource="+url.QueryEscape("http://localhost:8081/mcp"), nil)
	check.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
	resp = do(h, check)
	if resp.StatusCode != 200 {
		t.Fatalf("session: %d", resp.StatusCode)
	}
	connections := httptest.NewRequest("GET", adminURL+"/", nil)
	connections.AddCookie(c)
	page := do(h, connections)
	contents, _ := io.ReadAll(page.Body)
	grant := regexp.MustCompile(`/oauth/connections/([A-Za-z0-9_-]+)/revoke`).FindSubmatch(contents)
	if page.StatusCode != 200 || len(grant) != 2 {
		t.Fatalf("connections page missing grant: %d", page.StatusCode)
	}
	path := "/oauth/connections/" + string(grant[1]) + "/revoke"
	wrongOrigin := formRequest(path, url.Values{"csrf": {csrf}})
	wrongOrigin.AddCookie(c)
	wrongOrigin.Header.Set("Origin", "https://evil.example")
	if do(h, wrongOrigin).StatusCode != 403 {
		t.Fatal("cross-origin revocation accepted")
	}
	ownerRevoke := formRequest(path, url.Values{"csrf": {csrf}})
	ownerRevoke.AddCookie(c)
	ownerRevoke.Header.Set("Origin", adminURL)
	if resp := do(h, ownerRevoke); resp.StatusCode != 303 || resp.Header.Get("Location") != "/" {
		t.Fatal("Owner could not revoke grant")
	}
	if do(h, check).StatusCode != 401 {
		t.Fatal("browser revocation did not invalidate token")
	}
	if do(h, formRequest("/oauth/token", values)).StatusCode != 400 {
		t.Fatal("code replay accepted")
	}
}

func TestOAuthClientRevokeEndsConnection(t *testing.T) {
	h, c, csrf := oauthApp(t)
	client := localClient(t, h)
	r := httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+authorizationQuery(client).Encode(), nil)
	r.AddCookie(c)
	body, _ := io.ReadAll(do(h, r).Body)
	match := regexp.MustCompile(`name="request" value="([^"]+)"`).FindSubmatch(body)
	if len(match) != 2 {
		t.Fatal("consent page missing")
	}
	approve := formRequest("/oauth/authorize", url.Values{"request": {string(match[1])}, "csrf": {csrf}, "decision": {"approve"}})
	approve.Header.Set("Origin", adminURL)
	approve.AddCookie(c)
	redirect, _ := url.Parse(do(h, approve).Header.Get("Location"))
	resp := do(h, formRequest("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {client}, "code": {redirect.Query().Get("code")}, "redirect_uri": {"http://localhost:8091/callback"}, "resource": {"http://localhost:8081/mcp"}, "code_verifier": {strings.Repeat("v", 43)}}))
	var tokens auth.OAuthTokens
	if err := json.NewDecoder(resp.Body).Decode(&tokens); err != nil {
		t.Fatal(err)
	}
	check := httptest.NewRequest("GET", adminURL+"/oauth/session?resource="+url.QueryEscape("http://localhost:8081/mcp"), nil)
	check.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
	if resp := do(h, check); resp.StatusCode != 200 {
		t.Fatalf("token before revoke: %d", resp.StatusCode)
	}
	if resp := do(h, formRequest("/oauth/revoke", url.Values{"client_id": {client}, "token": {tokens.RefreshToken}})); resp.StatusCode != 200 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if resp := do(h, check); resp.StatusCode != 401 {
		t.Fatalf("token after revoke: %d", resp.StatusCode)
	}
}

func TestOAuthDiscoveryAndAccessIsolation(t *testing.T) {
	h, c, _ := oauthApp(t)
	resp := do(h, httptest.NewRequest("GET", adminURL+"/.well-known/oauth-authorization-server", nil))
	var metadata map[string]any
	json.NewDecoder(resp.Body).Decode(&metadata)
	if resp.StatusCode != 200 || metadata["issuer"] != adminURL {
		t.Fatalf("metadata: %d %v", resp.StatusCode, metadata)
	}
	r := httptest.NewRequest("GET", adminURL+"/oauth/session?resource=http://localhost:8081/mcp", nil)
	r.AddCookie(c)
	if resp = do(h, r); resp.StatusCode != 401 {
		t.Fatal("browser cookie accepted as OAuth token")
	}
	// Only the MCP server publishes its resource metadata.
	if resp = do(h, httptest.NewRequest("GET", adminURL+"/.well-known/oauth-protected-resource", nil)); resp.StatusCode != 404 {
		t.Fatalf("resource metadata on the admin host: %d", resp.StatusCode)
	}
}

func TestOAuthConsentKeepsBrowserFormOriginAndRejectsUntrustedPosts(t *testing.T) {
	h, c, csrf := oauthApp(t)
	q := authorizationQuery(localClient(t, h))
	q.Del("state")
	r := httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+q.Encode(), nil)
	r.AddCookie(c)
	page := do(h, r)
	body, err := io.ReadAll(page.Body)
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`name="request" value="([^"]+)"`).FindSubmatch(body)
	if page.StatusCode != 200 || len(match) != 2 {
		t.Fatal("consent page missing")
	}
	// Per Fetch's Origin-header algorithm, no-referrer makes a browser's
	// navigate-mode form POST send Origin: null, even to the same origin.
	origin := adminURL
	if page.Header.Get("Referrer-Policy") == "no-referrer" {
		origin = "null"
	}
	values := url.Values{"request": {string(match[1])}, "csrf": {csrf}, "decision": {"approve"}}
	for _, badOrigin := range []string{"null", "https://evil.example", filesURL} {
		post := formRequest("/oauth/authorize", values)
		post.AddCookie(c)
		post.Header.Set("Origin", badOrigin)
		post.Header.Set("Sec-Fetch-Site", "same-origin")
		if resp := do(h, post); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("accepted origin %q: %d", badOrigin, resp.StatusCode)
		}
	}
	wrongCSRF := formRequest("/oauth/authorize", url.Values{"request": {string(match[1])}, "csrf": {"wrong"}, "decision": {"approve"}})
	wrongCSRF.AddCookie(c)
	wrongCSRF.Header.Set("Origin", adminURL)
	if resp := do(h, wrongCSRF); resp.StatusCode != http.StatusForbidden {
		t.Fatal("wrong CSRF token accepted")
	}
	post := formRequest("/oauth/authorize", values)
	post.AddCookie(c)
	post.Header.Set("Origin", origin)
	post.Header.Set("Sec-Fetch-Site", "same-origin")
	resp := do(h, post)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("browser approval origin %q: got %d, want 303", origin, resp.StatusCode)
	}
	redirect, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || redirect.Query().Get("code") == "" {
		t.Fatal("authorization code missing")
	}
	if redirect.Query().Has("state") {
		t.Fatal("callback has a state the client did not send")
	}
	if resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("callback redirect must not leak its authorization code through Referer")
	}
}

func TestOAuthGitHubLoginResumesApprovalOnlyForOwner(t *testing.T) {
	for _, test := range []struct {
		name     string
		identity auth.Identity
		status   int
	}{
		{"Owner", ownerID, 303},
		{"Visitor", auth.Identity{ID: 2, Login: "visitor", Emails: []auth.Email{{Address: owner, Verified: true}}}, 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, _, _ := oauthAppAs(t, test.identity)
			pending := do(h, httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+authorizationQuery(localClient(t, h)).Encode(), nil))
			next := cookie(pending, oauthNextCookie)
			if next == nil {
				t.Fatal("continuation missing")
			}
			start := do(h, httptest.NewRequest("GET", adminURL+"/auth/github", nil))
			providerURL, err := url.Parse(start.Header.Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			callback := httptest.NewRequest("GET", adminURL+"/auth/github/callback?code=test&state="+url.QueryEscape(providerURL.Query().Get("state")), nil)
			callback.AddCookie(cookie(start, loginCookie))
			callback.AddCookie(next)
			resp := do(h, callback)
			if resp.StatusCode != test.status {
				t.Fatalf("status=%d", resp.StatusCode)
			}
			if test.status == 403 {
				if cookie(resp, sessionCookie) != nil {
					t.Fatal("Visitor got an Owner session")
				}
				return
			}
			if !strings.HasPrefix(resp.Header.Get("Location"), "/oauth/authorize?client_id=") {
				t.Fatal("login lost the approval request")
			}
			approval := httptest.NewRequest("GET", adminURL+resp.Header.Get("Location"), nil)
			approval.AddCookie(cookie(resp, sessionCookie))
			page := do(h, approval)
			body, _ := io.ReadAll(page.Body)
			if page.StatusCode != 200 || !strings.Contains(string(body), "Approve this connection?") {
				t.Fatal("Owner approval missing")
			}
		})
	}
}

func TestOAuthVisitorsCannotFillPendingRequests(t *testing.T) {
	h, c, _ := oauthApp(t)
	path := adminURL + "/oauth/authorize?" + authorizationQuery(localClient(t, h)).Encode()
	for range 101 { // one more than the limit in OAuth.Start
		if resp := do(h, httptest.NewRequest("GET", path, nil)); resp.StatusCode != 303 {
			t.Fatalf("visitor: %d", resp.StatusCode)
		}
	}
	r := httptest.NewRequest("GET", path, nil)
	r.AddCookie(c)
	if resp := do(h, r); resp.StatusCode != 200 {
		t.Fatalf("Owner is blocked: %d", resp.StatusCode)
	}
}

func TestOAuthConsentSaysWhatTheScopeAllows(t *testing.T) {
	h, c, _ := oauthApp(t)
	client := localClient(t, h)
	for _, tc := range []struct {
		scope string
		code  int
		text  string
	}{
		{"shelf:read", 200, "It cannot upload, change, or delete Sites."},
		{"shelf:read shelf:write", 200, "upload, change, and delete Sites"},
		{"shelf:write shelf:read", 200, "upload, change, and delete Sites"},
		{"shelf:write", 400, ""}, // the MCP needs read for each request
		{"shelf:read shelf:read", 400, ""},
		{"shelf:read shelf:admin", 400, ""},
		{"", 400, ""},
	} {
		q := authorizationQuery(client)
		q.Set("scope", tc.scope)
		r := httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+q.Encode(), nil)
		r.AddCookie(c)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.text) {
			t.Errorf("scope %q: %d %s", tc.scope, w.Code, w.Body)
		}
		const read = "It can see all your Sites and read all their files, also the Private and Archived ones."
		if tc.code == 200 && !strings.Contains(w.Body.String(), read) {
			t.Errorf("scope %q does not say that the app can read files: %s", tc.scope, w.Body)
		}
	}
}

func TestOAuthExchangeRequiresMCPSecretAndNeverLeaksOnGet(t *testing.T) {
	h, c, csrf := oauthApp(t)
	client := localClient(t, h)
	r := httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+authorizationQuery(client).Encode(), nil)
	r.AddCookie(c)
	body, _ := io.ReadAll(do(h, r).Body)
	match := regexp.MustCompile(`name="request" value="([^"]+)"`).FindSubmatch(body)
	if len(match) != 2 {
		t.Fatal("consent page missing")
	}
	approve := formRequest("/oauth/authorize", url.Values{"request": {string(match[1])}, "csrf": {csrf}, "decision": {"approve"}})
	approve.Header.Set("Origin", adminURL)
	approve.AddCookie(c)
	redirect, _ := url.Parse(do(h, approve).Header.Get("Location"))
	resp := do(h, formRequest("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {client}, "code": {redirect.Query().Get("code")}, "redirect_uri": {"http://localhost:8091/callback"}, "resource": {"http://localhost:8081/mcp"}, "code_verifier": {strings.Repeat("v", 43)}}))
	var tokens auth.OAuthTokens
	if err := json.NewDecoder(resp.Body).Decode(&tokens); err != nil {
		t.Fatal(err)
	}

	sessionURL := adminURL + "/oauth/session?resource=" + url.QueryEscape("http://localhost:8081/mcp")
	// GET /oauth/session never returns api_token.
	getReq := httptest.NewRequest("GET", sessionURL, nil)
	getReq.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
	getResp := do(h, getReq)
	var getBody map[string]any
	json.NewDecoder(getResp.Body).Decode(&getBody)
	if getResp.StatusCode != 200 || getBody["api_token"] != nil {
		t.Fatalf("GET /oauth/session: %d %v", getResp.StatusCode, getBody)
	}

	// POST /oauth/session requires the exact MCP secret.
	for _, secret := range []string{"", "wrong-secret"} {
		req := httptest.NewRequest("POST", sessionURL, nil)
		req.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
		if secret != "" {
			req.Header.Set("X-Shelf-MCP-Secret", secret)
		}
		if resp := do(h, req); resp.StatusCode != 403 {
			t.Fatalf("secret %q: got %d, want 403", secret, resp.StatusCode)
		}
	}
	dupSecret := httptest.NewRequest("POST", sessionURL, nil)
	dupSecret.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
	dupSecret.Header.Add("X-Shelf-MCP-Secret", strings.Repeat("s", 32))
	dupSecret.Header.Add("X-Shelf-MCP-Secret", strings.Repeat("s", 32))
	if resp := do(h, dupSecret); resp.StatusCode != 403 {
		t.Fatalf("duplicate secret: got %d, want 403", resp.StatusCode)
	}

	// Valid secret + valid token returns an exchanged API credential.
	okReq := httptest.NewRequest("POST", sessionURL, nil)
	okReq.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
	okReq.Header.Set("X-Shelf-MCP-Secret", strings.Repeat("s", 32))
	okResp := do(h, okReq)
	var exchanged struct {
		Scope        string `json:"scope"`
		APIToken     string `json:"api_token"`
		APIExpiresAt int64  `json:"api_expires_at"`
	}
	if err := json.NewDecoder(okResp.Body).Decode(&exchanged); err != nil {
		t.Fatal(err)
	}
	if okResp.StatusCode != 200 || !auth.IsAPIToken(exchanged.APIToken) || exchanged.APIExpiresAt == 0 || exchanged.Scope != auth.ScopeRead {
		t.Fatalf("exchange: %d %+v", okResp.StatusCode, exchanged)
	}

	// Valid secret + bad OAuth token returns 401 (distinct from 403 bad secret).
	badToken := httptest.NewRequest("POST", sessionURL, nil)
	badToken.Header.Set("Authorization", "Bearer bad-token")
	badToken.Header.Set("X-Shelf-MCP-Secret", strings.Repeat("s", 32))
	if resp := do(h, badToken); resp.StatusCode != 401 {
		t.Fatalf("bad token: got %d, want 401", resp.StatusCode)
	}
}

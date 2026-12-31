package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kelpikz/shelf/server/internal/auth"
	"github.com/kelpikz/shelf/server/internal/config"
	"github.com/kelpikz/shelf/server/internal/sites"
	"github.com/kelpikz/shelf/server/internal/store"
)

const testMCPSecret = "0123456789abcdef0123456789abcdef"

type mcpAPITest struct {
	*testServer
	oauth *auth.OAuth
}

func newMCPAPIServer(t *testing.T, enabled bool) *mcpAPITest {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg := config.Config{OwnerEmail: owner, OwnerGitHubID: 1, AdminURL: adminURL, FilesURL: filesURL, DataDir: dir}
	if enabled {
		cfg.MCPResourceURL = mcpResource
		cfg.MCPExchangeSecret = testMCPSecret
	}
	oauth := auth.NewOAuth(db)
	ts := &testServer{sites: sites.New(db, dir), sessions: auth.NewSessions(db), cli: auth.NewCLI(db)}
	ts.cli.PollEvery = 0
	ts.h = New(cfg, fakeGitHub{}, ts.sessions, ts.cli, ts.sites, oauth)
	return &mcpAPITest{testServer: ts, oauth: oauth}
}

func (m *mcpAPITest) issueOAuth(t *testing.T, scope string) (auth.OAuthTokens, string) {
	t.Helper()
	ctx := context.Background()
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	req := auth.OAuthRequest{
		ClientID:    "client-1",
		RedirectURI: "https://client.example.com/callback",
		Resource:    mcpResource,
		Scope:       scope,
		Challenge:   base64.RawURLEncoding.EncodeToString(sum[:]),
	}
	pending, err := m.oauth.Start(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := m.oauth.Approve(ctx, pending)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := m.oauth.Exchange(ctx, code, req.ClientID, req.RedirectURI, req.Resource, verifier)
	if err != nil {
		t.Fatal(err)
	}
	_, apiToken, _, err := m.oauth.ExchangeForAPI(ctx, tokens.AccessToken, mcpResource)
	if err != nil {
		t.Fatal(err)
	}
	return tokens, apiToken
}

func TestSitesAPIEnforcesExchangedTokensAndScopes(t *testing.T) {
	m := newMCPAPIServer(t, true)
	m.publish(t, "notes", map[string]string{"index.html": "<h1>hi</h1>"})
	readTokens, readAPI := m.issueOAuth(t, auth.ScopeRead)
	writeTokens, writeAPI := m.issueOAuth(t, auth.ScopeRead+" "+auth.ScopeWrite)
	cliKey := m.apiKey(t, "laptop")
	cookie, _ := m.login(t)

	doReq := func(method, path, authHeader string, body []byte, ct string, c *http.Cookie) *http.Response {
		r := httptest.NewRequest(method, adminURL+"/api/v1"+path, bytes.NewReader(body))
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		if authHeader != "" {
			r.Header.Set("Authorization", authHeader)
		}
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		m.h.ServeHTTP(w, r)
		return w.Result()
	}

	// Raw MCP access tokens, refresh tokens, and browser cookies are rejected on the Sites API.
	for name, resp := range map[string]*http.Response{
		"raw access token": doReq("GET", "/sites", "Bearer "+readTokens.AccessToken, nil, "", nil),
		"refresh token":    doReq("GET", "/sites", "Bearer "+writeTokens.RefreshToken, nil, "", nil),
		"browser cookie":   doReq("GET", "/sites", "", nil, "", cookie),
	} {
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, resp.StatusCode)
		}
	}

	// Duplicate Authorization headers are rejected.
	dup := httptest.NewRequest("GET", adminURL+"/api/v1/sites", nil)
	dup.Header.Add("Authorization", "Bearer "+readAPI)
	dup.Header.Add("Authorization", "Bearer "+readAPI)
	w := httptest.NewRecorder()
	m.h.ServeHTTP(w, dup)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("duplicate Authorization header: got %d, want 401", w.Code)
	}

	// Read-only exchanged API token reads Sites, limits, files, archive, and HEAD.
	for _, tc := range []struct {
		method, path string
	}{
		{"GET", "/limits"},
		{"GET", "/sites"},
		{"GET", "/sites/notes"},
		{"GET", "/sites/notes/files"},
		{"GET", "/sites/notes/files/index.html"},
		{"HEAD", "/sites/notes/files/index.html"},
		{"GET", "/sites/notes/archive"},
		{"HEAD", "/sites/notes/archive"},
	} {
		if resp := doReq(tc.method, tc.path, "bearer "+readAPI, nil, "", nil); resp.StatusCode != http.StatusOK {
			t.Errorf("%s %s with read API token: got %d", tc.method, tc.path, resp.StatusCode)
		}
	}

	// Read-only exchanged API token cannot write Sites (403 insufficient_scope).
	patchBody, _ := json.Marshal(map[string]any{"name": "Changed"})
	gz := tarGz(t, map[string]string{"index.html": "v2"}).Bytes()
	for name, resp := range map[string]*http.Response{
		"PATCH":  doReq("PATCH", "/sites/notes", "Bearer "+readAPI, patchBody, "application/json", nil),
		"PUT":    doReq("PUT", "/sites/notes?kind=folder", "Bearer "+readAPI, gz, "application/gzip", nil),
		"DELETE": doReq("DELETE", "/sites/notes", "Bearer "+readAPI, nil, "", nil),
	} {
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body(resp), `"code":"insufficient_scope"`) {
			t.Errorf("read token %s: got %d, want 403 insufficient_scope", name, resp.StatusCode)
		}
	}

	// Exchanged MCP tokens (even with write scope) cannot view, rename, or revoke CLI keys.
	for _, tc := range []struct {
		method, path string
	}{
		{"GET", "/cli/key"},
		{"PATCH", "/cli/key"},
		{"POST", "/cli/logout"},
	} {
		if resp := doReq(tc.method, tc.path, "Bearer "+writeAPI, patchBody, "application/json", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("write API token %s %s: got %d, want 401", tc.method, tc.path, resp.StatusCode)
		}
	}

	// Write exchanged API token can update, upload, and delete Sites.
	if resp := doReq("PATCH", "/sites/notes", "Bearer "+writeAPI, patchBody, "application/json", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("write token PATCH: got %d", resp.StatusCode)
	}
	if resp := doReq("PUT", "/sites/notes?kind=folder", "Bearer "+writeAPI, gz, "application/gzip", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("write token PUT: got %d", resp.StatusCode)
	}

	// Revoking one connection stops its API token immediately while leaving the other working.
	if err := m.oauth.Revoke(context.Background(), writeTokens.RefreshToken, "client-1"); err != nil {
		t.Fatal(err)
	}
	if resp := doReq("DELETE", "/sites/notes", "Bearer "+writeAPI, nil, "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked write token DELETE: got %d, want 401", resp.StatusCode)
	}
	if resp := doReq("GET", "/sites", "Bearer "+readAPI, nil, "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("unrevoked read token GET: got %d, want 200", resp.StatusCode)
	}

	// CLI keys still work on both CLI and Site routes.
	if resp := doReq("GET", "/cli/key", "Bearer "+cliKey, nil, "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("CLI key GET /cli/key: got %d", resp.StatusCode)
	}
	if resp := doReq("DELETE", "/sites/notes", "Bearer "+cliKey, nil, "", nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("CLI key DELETE: got %d", resp.StatusCode)
	}
}

func TestDisabledMCPRejectsExchangedAPITokens(t *testing.T) {
	m := newMCPAPIServer(t, false)
	_, readAPI := m.issueOAuth(t, auth.ScopeRead)
	if resp := m.api("GET", "/sites", readAPI, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled MCP accepted exchanged API token: got %d", resp.StatusCode)
	}
}

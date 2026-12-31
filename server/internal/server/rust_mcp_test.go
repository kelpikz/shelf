package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kelpikz/shelf/server/internal/auth"
	"github.com/kelpikz/shelf/server/internal/config"
	"github.com/kelpikz/shelf/server/internal/sites"
	"github.com/kelpikz/shelf/server/internal/store"
)

const mcpResource = "https://mcp.example.com/mcp"

// mcpTest is a real server and a real shelf-mcp program that uses it.
type mcpTest struct {
	*testServer
	oauth *auth.OAuth
	url   string // the admin host
	mcp   string // the address of shelf-mcp
}

// newMCP needs the built program: set SHELF_MCP_TEST_BIN to its absolute path.
func newMCP(t *testing.T) *mcpTest {
	t.Helper()
	binary := os.Getenv("SHELF_MCP_TEST_BIN")
	if binary == "" {
		t.Skip("set SHELF_MCP_TEST_BIN to the built shelf-mcp binary")
	}
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	oauth := auth.NewOAuth(db)
	m := &mcpTest{
		testServer: &testServer{sites: sites.New(db, dir), sessions: auth.NewSessions(db), cli: auth.NewCLI(db)},
		oauth:      oauth,
	}
	m.cli.PollEvery = 0
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { m.h.ServeHTTP(w, r) }))
	t.Cleanup(fixture.Close)
	m.url = fixture.URL
	cfg := config.Config{
		OwnerEmail:        owner,
		OwnerGitHubID:     1,
		AdminURL:          m.url,
		FilesURL:          filesURL,
		DataDir:           dir,
		MCPResourceURL:    mcpResource,
		MCPExchangeSecret: testMCPSecret,
	}
	m.h = New(cfg, fakeGitHub{}, m.sessions, m.cli, m.sites, oauth)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bind := l.Addr().String()
	l.Close()
	m.mcp = "http://" + bind
	cmd := exec.Command(binary)
	cmd.Dir = t.TempDir() // no .env here
	cmd.Env = append(os.Environ(),
		"SHELF_URL="+m.url,
		"SHELF_MCP_URL="+mcpResource,
		"SHELF_MCP_BIND="+bind,
		"SHELF_MCP_SECRET="+testMCPSecret,
		"NO_PROXY=*", "no_proxy=*", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=",
	)
	var logs bytes.Buffer
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		if t.Failed() {
			t.Logf("shelf-mcp: %s", logs.String())
		}
	})
	for range 600 { // 30 s: a container starts slowly
		if c, err := net.Dial("tcp", bind); err == nil {
			c.Close()
			return m
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("shelf-mcp did not start")
	return nil
}

type oauthConn struct {
	clientID string
	tokens   auth.OAuthTokens
}

// connect does the OAuth login of an AI app, with the Owner's approval, and
// returns its client ID and tokens.
func (m *mcpTest) connectConn(t *testing.T, scope string) oauthConn {
	t.Helper()
	cookie, csrf := m.login(t)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path string, form url.Values, asOwner bool) *http.Response {
		t.Helper()
		r, _ := http.NewRequest(method, m.url+path, strings.NewReader(form.Encode()))
		if method == "POST" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if asOwner {
			r.Header.Set("Origin", m.url)
			r.Header.Set("Cookie", cookie.Name+"="+cookie.Value)
		}
		resp, err := noRedirect.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	verifier, callback := strings.Repeat("v", 43), "https://client.example.com/callback"
	registered, err := http.Post(m.url+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Test app","redirect_uris":["`+callback+`"]}`))
	if err != nil {
		t.Fatal(err)
	}
	client := decode[struct {
		ID string `json:"client_id"`
	}](t, registered).ID
	sum := sha256.Sum256([]byte(verifier))
	page := body(do("GET", "/oauth/authorize?"+url.Values{
		"response_type": {"code"}, "client_id": {client}, "redirect_uri": {callback}, "resource": {mcpResource},
		"scope": {scope}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}.Encode(), nil, true))
	found := regexp.MustCompile(`name="request" value="([^"]+)"`).FindStringSubmatch(page)
	if found == nil {
		t.Fatalf("no approval page: %s", page)
	}
	resp := do("POST", "/oauth/authorize", url.Values{"csrf": {csrf}, "request": {found[1]}, "decision": {"approve"}}, true)
	resp.Body.Close()
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || back.Query().Get("code") == "" {
		t.Fatalf("approval: %d %v", resp.StatusCode, back)
	}
	tokens := decode[auth.OAuthTokens](t, do("POST", "/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {client}, "redirect_uri": {callback}, "resource": {mcpResource},
		"code": {back.Query().Get("code")}, "code_verifier": {verifier},
	}, false))
	return oauthConn{clientID: client, tokens: tokens}
}

func (m *mcpTest) connect(t *testing.T, scope string) string {
	t.Helper()
	return m.connectConn(t, scope).tokens.AccessToken
}

type toolResult struct {
	StructuredContent map[string]any
	Content           []struct{ Text string }
	IsError           bool
}

func (r toolResult) text() string {
	if len(r.Content) == 0 {
		return ""
	}
	return r.Content[0].Text
}

func (m *mcpTest) rpc(t *testing.T, token, method string, params map[string]any) (*http.Response, []byte) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	r, _ := http.NewRequest("POST", m.mcp+"/mcp", bytes.NewReader(b))
	r.Host = "mcp.example.com"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-06-18")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func (m *mcpTest) call(t *testing.T, token, tool string, args map[string]any) toolResult {
	t.Helper()
	params := map[string]any{"name": tool}
	if args != nil {
		params["arguments"] = args
	}
	resp, raw := m.rpc(t, token, "tools/call", params)
	var reply struct {
		Result toolResult
		Error  any
	}
	if err := json.Unmarshal(raw, &reply); err != nil || resp.StatusCode != 200 || reply.Error != nil {
		t.Fatalf("%s: %d %s", tool, resp.StatusCode, raw)
	}
	return reply.Result
}

func (m *mcpTest) callStatus(t *testing.T, token, tool string, args map[string]any, wantStatus int, wantWWWAuth string) {
	t.Helper()
	params := map[string]any{"name": tool}
	if args != nil {
		params["arguments"] = args
	}
	resp, raw := m.rpc(t, token, "tools/call", params)
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s: got HTTP %d %s, want %d", tool, resp.StatusCode, raw, wantStatus)
	}
	if wantWWWAuth != "" && !strings.Contains(resp.Header.Get("WWW-Authenticate"), wantWWWAuth) {
		t.Fatalf("%s: WWW-Authenticate %q missing %q", tool, resp.Header.Get("WWW-Authenticate"), wantWWWAuth)
	}
}

// ok is a call that must work.
func (m *mcpTest) ok(t *testing.T, token, tool string, args map[string]any) map[string]any {
	t.Helper()
	r := m.call(t, token, tool, args)
	if r.IsError {
		t.Fatalf("%s %v: %s", tool, args, r.text())
	}
	return r.StructuredContent
}

// refused is a call that must give a tool error with this text.
func (m *mcpTest) refused(t *testing.T, token, tool string, args map[string]any, text string) {
	t.Helper()
	if r := m.call(t, token, tool, args); !r.IsError || !strings.Contains(r.text(), text) {
		t.Fatalf("%s %v: want error %q, got %+v", tool, args, text, r)
	}
}

func TestRustMCPAuthAndIsolation(t *testing.T) {
	m := newMCP(t)
	ctx := context.Background()
	m.publish(t, "notes", map[string]string{"index.html": "hi"})

	// Zero CLI keys exist; both read-only and write OAuth connections work immediately.
	reader := m.connectConn(t, "shelf:read")
	writer := m.connectConn(t, "shelf:read shelf:write")
	if keys, err := m.cli.Keys(ctx); err != nil || len(keys) != 0 {
		t.Fatalf("unexpected CLI keys: %v %v", keys, err)
	}

	// Tool discovery exposes only these 12 tools.
	resp, raw := m.rpc(t, reader.tokens.AccessToken, "tools/list", map[string]any{})
	if resp.StatusCode != 200 {
		t.Fatalf("tools/list: %d %s", resp.StatusCode, raw)
	}
	var listed struct {
		Result struct {
			Tools []struct{ Name string }
		}
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(listed.Result.Tools))
	for _, tool := range listed.Result.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	wantTools := []string{
		"shelf_check",
		"shelf_delete",
		"shelf_fetch",
		"shelf_info",
		"shelf_list",
		"shelf_list_files",
		"shelf_put_file",
		"shelf_set_archived",
		"shelf_set_info",
		"shelf_set_visibility",
		"shelf_status",
		"shelf_upload",
	}
	if !slices.Equal(names, wantTools) {
		t.Fatalf("tools/list: got %v, want %v", names, wantTools)
	}

	// Status reports the connection and server with no credentials or CLI key fields.
	status := m.call(t, reader.tokens.AccessToken, "shelf_status", nil)
	if s := status.StructuredContent; s["authenticated"] != true || s["server"] != m.url || s["scope"] != "shelf:read" || s["logged_in"] != nil {
		t.Fatalf("status: %v", s)
	}
	if strings.Contains(status.text(), reader.tokens.AccessToken) || strings.Contains(status.text(), testMCPSecret) {
		t.Fatal("status leaked a credential")
	}

	// Raw MCP token cannot call the public Sites API directly.
	directReq, _ := http.NewRequest("GET", m.url+"/api/v1/sites", nil)
	directReq.Header.Set("Authorization", "Bearer "+writer.tokens.AccessToken)
	directResp, err := http.DefaultClient.Do(directReq)
	if err != nil {
		t.Fatal(err)
	}
	directResp.Body.Close()
	if directResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("direct Sites API with raw MCP token: got %d, want 401", directResp.StatusCode)
	}

	// Reader lists Sites, writer changes Sites, and reader still cannot write (HTTP 403).
	if sitesList := m.ok(t, reader.tokens.AccessToken, "shelf_list", nil)["sites"].([]any); len(sitesList) != 1 {
		t.Fatalf("reader list: %v", sitesList)
	}
	m.ok(t, writer.tokens.AccessToken, "shelf_set_info", map[string]any{"path": "notes", "name": "Updated"})
	m.callStatus(t, reader.tokens.AccessToken, "shelf_set_info", map[string]any{"path": "notes", "name": "Blocked"}, http.StatusForbidden, "insufficient_scope")

	// Revoking writer blocks writer with HTTP 401 while leaving reader working.
	if err := m.oauth.Revoke(ctx, writer.tokens.RefreshToken, writer.clientID); err != nil {
		t.Fatal(err)
	}
	m.callStatus(t, writer.tokens.AccessToken, "shelf_list", nil, http.StatusUnauthorized, "invalid_token")
	m.ok(t, reader.tokens.AccessToken, "shelf_list", nil)
}

func TestRustMCPManagesSites(t *testing.T) {
	m := newMCP(t)
	ctx := context.Background()
	token := m.connect(t, "shelf:write shelf:read") // the order does not matter
	m.publish(t, "draft", map[string]string{"index.html": "draft"})
	get := func() sites.Site {
		t.Helper()
		site, found, err := m.sites.Get(ctx, "draft")
		if err != nil || !found {
			t.Fatalf("Site: %v %v", found, err)
		}
		return site
	}
	path := func(more map[string]any) map[string]any {
		args := map[string]any{"path": "draft"}
		for k, v := range more {
			args[k] = v
		}
		return args
	}
	count := func(all bool) int {
		t.Helper()
		return len(m.ok(t, token, "shelf_list", map[string]any{"all": all})["sites"].([]any))
	}

	for _, v := range []sites.Visibility{sites.Public, sites.Unlisted, sites.Private} {
		m.ok(t, token, "shelf_set_visibility", path(map[string]any{"visibility": string(v)}))
		if got := get().Visibility; got != v {
			t.Fatalf("Visibility: want %s, got %s", v, got)
		}
	}

	m.ok(t, token, "shelf_set_archived", path(map[string]any{"archived": true}))
	if !get().Archived || count(false) != 0 || count(true) != 1 {
		t.Fatal("archive")
	}
	m.ok(t, token, "shelf_set_archived", path(map[string]any{"archived": false}))
	if get().Archived || count(false) != 1 {
		t.Fatal("unarchive")
	}

	m.ok(t, token, "shelf_set_info", path(map[string]any{"name": "Koi pond", "description": "Fish"}))
	m.ok(t, token, "shelf_set_info", path(map[string]any{"description": ""}))
	info := m.ok(t, token, "shelf_info", path(nil))["site"].(map[string]any)
	if info["name"] != "Koi pond" || info["description"] != "" || info["url"] != filesURL+"/draft/" {
		t.Fatalf("info: %v", info)
	}
	m.refused(t, token, "shelf_set_info", path(map[string]any{"name": " "}), "cannot be empty")
	m.refused(t, token, "shelf_info", map[string]any{"path": "missing"}, "No Site")

	// A read-only connection sees Sites but gets HTTP 403 insufficient_scope on write tools.
	reader := m.connect(t, "shelf:read")
	m.ok(t, reader, "shelf_list", nil)
	m.ok(t, reader, "shelf_info", path(nil))
	for tool, args := range map[string]map[string]any{
		"shelf_set_visibility": path(map[string]any{"visibility": "public"}),
		"shelf_set_archived":   path(map[string]any{"archived": true}),
		"shelf_set_info":       path(map[string]any{"name": "x"}),
		"shelf_delete":         path(map[string]any{"confirm_path": "draft"}),
	} {
		m.callStatus(t, reader, tool, args, http.StatusForbidden, "insufficient_scope")
	}
	if s := get(); s.Visibility != sites.Private || s.Archived || s.Name != "Koi pond" {
		t.Fatalf("the read-only connection changed the Site: %+v", s)
	}

	m.refused(t, token, "shelf_delete", path(map[string]any{"confirm_path": "other"}), "Nothing was deleted")
	get()
	m.ok(t, token, "shelf_delete", path(map[string]any{"confirm_path": "draft"}))
	if _, found, _ := m.sites.Get(ctx, "draft"); found {
		t.Fatal("deleted Site remains")
	}
}

func TestRustMCPUploads(t *testing.T) {
	m := newMCP(t)
	ctx := context.Background()
	token := m.connect(t, "shelf:read shelf:write")
	type obj = map[string]any
	text := func(name, content string) obj { return obj{"name": name, "content": content} }
	args := func(kind string, more obj, files ...obj) obj {
		all := obj{"path": "site", "kind": kind, "files": files}
		for k, v := range more {
			all[k] = v
		}
		return all
	}
	check := func(allowSecrets bool, files ...obj) obj {
		t.Helper()
		return m.ok(t, token, "shelf_check", obj{"kind": "folder", "files": files, "allow_secrets": allowSecrets})
	}

	// Checks get limits directly from the server with only the OAuth login.
	if c := check(false, text("index.html", "hi"), text(".env", "x")); c["ready"] != true || c["limits_from"] != "server" || len(c["not_uploaded"].([]any)) != 1 {
		t.Fatalf("check: %v", c)
	}

	// Errors and warnings stop the upload.
	secret := text("app.js", "let t = \"ghp_"+strings.Repeat("a", 36)+"\"")
	index := text("index.html", "<h1>hi</h1>")
	if c := check(false, index, secret); c["ready"] != false {
		t.Fatalf("secret: %v", c)
	}
	m.refused(t, token, "shelf_upload", args("folder", nil, index, secret), "set allow_secrets to true")
	m.refused(t, token, "shelf_upload", args("folder", nil, text("a.html", "hi")), "no index.html")
	m.refused(t, token, "shelf_upload", args("folder", nil, text("index.html", "<img src='no.png'>")), "accept_warnings")
	m.refused(t, token, "shelf_upload", args("folder", obj{"name": " "}, index), "cannot be empty")
	if _, found, _ := m.sites.Get(ctx, "site"); found {
		t.Fatal("a refused upload made a Site")
	}

	// A folder with a binary file, a name, and a description.
	png := []byte{0x89, 'P', 'N', 'G', 0, 0xff, '\r', '\n'}
	up := m.ok(t, token, "shelf_upload", args("folder", obj{"name": "My Site", "description": "Test"},
		text("index.html", "<h1>héllo</h1><img src='img/a.png'>"),
		obj{"name": "img/a.png", "content": base64.StdEncoding.EncodeToString(png), "encoding": "base64"}))
	site, _, err := m.sites.Get(ctx, "site")
	if err != nil || up["replaced"] != false || site.Kind != sites.Folder || site.Visibility != sites.Private || site.Name != "My Site" || site.Description != "Test" {
		t.Fatalf("upload: %v %+v %v", up, site, err)
	}
	m.ok(t, token, "shelf_set_visibility", obj{"path": "site", "visibility": "public"})
	if got := body(m.get(filesURL + "/site/")); got != "<h1>héllo</h1><img src='img/a.png'>" {
		t.Fatalf("page: %q", got)
	}
	if got := body(m.get(filesURL + "/site/img/a.png")); got != string(png) {
		t.Fatalf("image: %q", got)
	}

	// A replacement needs replace, removes the old files, and keeps the settings.
	m.refused(t, token, "shelf_upload", args("file", nil, text("notes.txt", "new")), "set replace to true")
	// The server would refuse these only after the files are replaced.
	for _, info := range []obj{
		{"name": strings.Repeat("é", 81)},
		{"name": "two\nlines"},
		{"description": strings.Repeat("é", 281)},
		{"description": "two\nlines"},
	} {
		info["replace"] = true
		m.refused(t, token, "shelf_upload", args("file", info, text("notes.txt", "new")), "on one line")
	}
	if got, _, _ := m.sites.Get(ctx, "site"); got.Version() != site.Version() {
		t.Fatal("a refused replacement changed the files")
	}
	longest := strings.Repeat("é", 280)
	m.ok(t, token, "shelf_upload", args("file", obj{"replace": true, "description": longest + "\n"}, text("notes.txt", "new")))
	site, _, _ = m.sites.Get(ctx, "site")
	if site.Kind != sites.File || site.Visibility != sites.Public || site.Name != "My Site" || site.Description != longest {
		t.Fatalf("replacement: %+v", site)
	}
	if got := body(m.get(filesURL + "/site")); got != "new" {
		t.Fatalf("file: %q", got)
	}

	// More than the 4 MiB default of the MCP library.
	big := strings.Repeat("0123456789abcdef", 6<<20/16)
	m.ok(t, token, "shelf_upload", args("folder", obj{"replace": true}, index, text("big.txt", big)))
	if got := body(m.get(filesURL + "/site/big.txt")); got != big {
		t.Fatalf("big file: %d bytes", len(got))
	}

	reader := m.connect(t, "shelf:read")
	m.callStatus(t, reader, "shelf_upload", args("folder", obj{"replace": true}, index), http.StatusForbidden, "insufficient_scope")
}

func TestRustMCPFetch(t *testing.T) {
	m := newMCP(t)
	ctx := context.Background()
	type obj = map[string]any
	reader := m.connect(t, "shelf:read") // a read-only connection works immediately with zero CLI keys

	png := string([]byte{0x89, 'P', 'N', 'G', 0, 0xff, '\r', '\n'})
	site := map[string]string{"index.html": "<h1>héllo</h1>", "css/a.css": "h1 {color: green}", "docs/x/y.txt": "deep\n"}
	docs := map[string]string{"docs/x/y.txt": "deep\n"}
	many := map[string]string{"index.html": "many"}
	for i := range 39 {
		many[fmt.Sprintf("notes/%02d.txt", i)] = fmt.Sprintf("note %d", i)
	}
	pictures := map[string]string{"index.html": "<img src='img/a.png'>", "img/a.png": png}
	m.publish(t, "site", site) // a new Site is Private
	m.publish(t, "many", many)
	m.publish(t, "pictures", pictures)
	m.publish(t, "one", map[string]string{"notes.txt": "one"})
	m.publish(t, "old", site)
	if err := m.sites.SetVisibility(ctx, "many", sites.Public); err != nil {
		t.Fatal(err)
	}
	if err := m.sites.SetArchived(ctx, "old", true); err != nil {
		t.Fatal(err)
	}

	// list gives the files as name to size, and the names in order.
	list := func(args obj) (obj, map[string]int, []string) {
		t.Helper()
		reply := m.ok(t, reader, "shelf_list_files", args)
		sizes, names := map[string]int{}, []string{}
		for _, f := range reply["files"].([]any) {
			file := f.(obj)
			name := file["name"].(string)
			sizes[name] = int(file["size"].(float64))
			names = append(names, name)
		}
		return reply, sizes, names
	}
	for _, tc := range []struct {
		args obj
		want map[string]string
	}{
		{obj{"path": "site"}, site},
		{obj{"path": "site", "folder": "docs"}, docs},
		{obj{"path": "many"}, many},
		{obj{"path": "one"}, map[string]string{"notes.txt": "one"}},
		{obj{"path": "old"}, site},
	} {
		reply, sizes, names := list(tc.args)
		want := map[string]int{}
		for name, content := range tc.want {
			want[name] = len(content)
		}
		if !maps.Equal(sizes, want) || len(names) != len(want) || reply["total"] != float64(len(want)) || reply["next_cursor"] != nil {
			t.Errorf("list %v: %v", tc.args, reply)
		}
		if got := reply["site"].(obj)["path"]; got != tc.args["path"] {
			t.Errorf("list %v: Site %v", tc.args, got)
		}
	}

	// The pages join to the full list: no file two times, and none missing.
	var joined []string
	var pages []int
	args := obj{"path": "many", "limit": 15}
	for range 10 { // a cursor that does not move must not run for ever
		reply, _, names := list(args)
		joined, pages = append(joined, names...), append(pages, len(names))
		if reply["total"] != 40.0 {
			t.Errorf("page total: %v", reply["total"])
		}
		if reply["next_cursor"] == nil {
			break
		}
		args["cursor"] = reply["next_cursor"]
	}
	if want := slices.Sorted(maps.Keys(many)); !slices.Equal(joined, want) || !slices.Equal(pages, []int{15, 15, 10}) {
		t.Errorf("pages %v: %v", pages, joined)
	}

	// fetch gives the files as name to content, and the names that were omitted.
	fetch := func(args obj) (obj, map[string]string, []string) {
		t.Helper()
		reply := m.ok(t, reader, "shelf_fetch", args)
		files, omitted := map[string]string{}, []string{}
		for _, f := range reply["files"].([]any) {
			file := f.(obj)
			name, content := file["name"].(string), file["content"].(string)
			if file["encoding"] == "base64" {
				b, err := base64.StdEncoding.DecodeString(content)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				content = string(b)
			} else if file["encoding"] != "text" {
				t.Errorf("%s: encoding %v", name, file["encoding"])
			}
			if _, again := files[name]; again || file["size"] != float64(len(content)) {
				t.Errorf("%s: size %v, or it is there two times", name, file["size"])
			}
			files[name] = content
		}
		for _, f := range reply["omitted"].([]any) {
			omitted = append(omitted, f.(obj)["name"].(string))
		}
		return reply, files, omitted
	}
	for _, tc := range []struct {
		args    obj
		want    map[string]string
		omitted []string
	}{
		{args: obj{"path": "site"}, want: site},
		{args: obj{"path": "many"}, want: many}, // no limit of 32 files
		{args: obj{"path": "site", "folder": "docs"}, want: docs},
		{args: obj{"path": "site", "file": "docs/x/y.txt"}, want: docs},
		{args: obj{"path": "one"}, want: map[string]string{"notes.txt": "one"}},
		{args: obj{"path": "old"}, want: site},
		{args: obj{"path": "pictures"}, want: map[string]string{"index.html": pictures["index.html"]}, omitted: []string{"img/a.png"}},
		{args: obj{"path": "pictures", "file": "img/a.png"}, want: map[string]string{}, omitted: []string{"img/a.png"}},
		{args: obj{"path": "pictures", "include_binary": true}, want: pictures},
		{args: obj{"path": "pictures", "file": "img/a.png", "include_binary": true}, want: map[string]string{"img/a.png": png}},
	} {
		reply, files, omitted := fetch(tc.args)
		if !maps.Equal(files, tc.want) || !slices.Equal(omitted, tc.omitted) || reply["complete"] != (len(tc.omitted) == 0) || reply["path"] != tc.args["path"] {
			t.Errorf("fetch %v: %v", tc.args, reply)
		}
	}
	reply, _, _ := fetch(obj{"path": "pictures", "include_binary": true})
	for _, f := range reply["files"].([]any) {
		if file := f.(obj); file["name"] == "img/a.png" && file["encoding"] != "base64" {
			t.Errorf("binary file: %v", file)
		}
	}

	for _, tool := range []string{"shelf_list_files", "shelf_fetch"} {
		m.refused(t, reader, tool, obj{"path": "missing"}, "No Site at this path.")
		m.refused(t, reader, tool, obj{"path": "site", "folder": "nope"}, "Folder not found.")
	}
	m.refused(t, reader, "shelf_fetch", obj{"path": "site", "file": "nope.txt"}, "File not found.")
	m.refused(t, reader, "shelf_fetch", obj{"path": "site", "file": "docs"}, "is a folder")
	m.refused(t, reader, "shelf_fetch", obj{"path": "site", "folder": "docs", "file": "index.html"}, "not both")
}

func TestRustMCPPut(t *testing.T) {
	m := newMCP(t)
	type obj = map[string]any
	token := m.connect(t, "shelf:read shelf:write")
	const index, day1, day2, photo = "<h1>héllo</h1>", "{\"day\":1}\r\n", `{"day":2}`, "\x89PNG\x00\xff\r\n"
	m.publish(t, "news", map[string]string{"index.html": index})
	m.publish(t, "one", map[string]string{"notes.txt": "one"})
	before := m.setNews(t)

	day := func(content string, replace bool) obj {
		return obj{"path": "news", "file": "data/2026-12-31.json", "content": content, "replace": replace}
	}
	put := func(args obj, size int, replaced bool) {
		t.Helper()
		got := m.ok(t, token, "shelf_put_file", args)
		site := got["site"].(obj)
		if got["file"] != args["file"] || got["url"] != filesURL+"/news/"+args["file"].(string) || got["bytes"] != float64(size) ||
			got["replaced"] != replaced || (got["note"] != nil) != replaced || site["path"] != "news" || site["name"] != before.Name || site["visibility"] != "public" {
			t.Errorf("put %v: %v", args["file"], got)
		}
	}
	put(day(day1, false), len(day1), false)
	put(obj{"path": "news", "file": "img/a.png", "content": base64.StdEncoding.EncodeToString([]byte(photo)), "encoding": "base64"}, len(photo), false)
	want := map[string]string{"index.html": index, "data/2026-12-31.json": day1, "img/a.png": photo}
	m.checkNews(t, before, want)

	// The refusals change no file.
	added, _, _ := m.sites.Get(context.Background(), "news")
	reader := m.connect(t, "shelf:read")
	m.refused(t, token, "shelf_put_file", day(day2, false), "set replace to true")
	m.callStatus(t, reader, "shelf_put_file", day(day2, true), http.StatusForbidden, "insufficient_scope")
	m.refused(t, token, "shelf_put_file", obj{"path": "one", "file": "a.txt", "content": "a"}, "This Site is one file.")
	m.refused(t, token, "shelf_put_file", obj{"path": "missing", "file": "a.txt", "content": "a"}, "No Site at this path.")
	if now, _, _ := m.sites.Get(context.Background(), "news"); now.Version() != added.Version() {
		t.Error("a refused file changed the Site")
	}
	m.checkNews(t, before, want)

	put(day(day2, true), len(day2), true)
	want["data/2026-12-31.json"] = day2
	m.checkNews(t, before, want)

	// The read tools see the added files.
	sizes := map[string]int{}
	for _, f := range m.ok(t, reader, "shelf_list_files", obj{"path": "news"})["files"].([]any) {
		sizes[f.(obj)["name"].(string)] = int(f.(obj)["size"].(float64))
	}
	if !maps.Equal(sizes, map[string]int{"index.html": len(index), "data/2026-12-31.json": len(day2), "img/a.png": len(photo)}) {
		t.Errorf("list: %v", sizes)
	}
	fetched := map[string]string{}
	for _, f := range m.ok(t, reader, "shelf_fetch", obj{"path": "news", "include_binary": true})["files"].([]any) {
		content := f.(obj)["content"].(string)
		if f.(obj)["encoding"] == "base64" {
			b, err := base64.StdEncoding.DecodeString(content)
			if err != nil {
				t.Fatal(err)
			}
			content = string(b)
		}
		fetched[f.(obj)["name"].(string)] = content
	}
	if !maps.Equal(fetched, want) {
		t.Errorf("fetch: %q\nwant:  %q", fetched, want)
	}
}

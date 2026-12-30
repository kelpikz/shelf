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
	"path/filepath"
	"regexp"
	"runtime"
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
	url     string // the admin host
	mcp     string // the address of shelf-mcp
	keyFile string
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
	m := &mcpTest{
		testServer: &testServer{sites: sites.New(db, dir), sessions: auth.NewSessions(db), cli: auth.NewCLI(db)},
		keyFile:    filepath.Join(t.TempDir(), "key.json"),
	}
	m.cli.PollEvery = 0
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { m.h.ServeHTTP(w, r) }))
	t.Cleanup(fixture.Close)
	m.url = fixture.URL
	cfg := config.Config{OwnerEmail: owner, OwnerGitHubID: 1, AdminURL: m.url, FilesURL: filesURL, DataDir: dir,
		MCPResourceURL: mcpResource}
	m.h = New(cfg, fakeGitHub{}, m.sessions, m.cli, m.sites, auth.NewOAuth(db))

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bind := l.Addr().String()
	l.Close()
	m.mcp = "http://" + bind
	cmd := exec.Command(binary)
	cmd.Dir = t.TempDir() // no .env here
	cmd.Env = append(os.Environ(), "SHELF_URL="+m.url, "SHELF_MCP_URL="+mcpResource, "SHELF_MCP_BIND="+bind,
		"SHELF_MCP_KEY_FILE="+m.keyFile,
		"NO_PROXY=*", "no_proxy=*", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=")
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

// connect does the OAuth login of an AI app, with the Owner's approval, and
// gives the access token.
func (m *mcpTest) connect(t *testing.T, scope string) string {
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
	return tokens.AccessToken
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

func (m *mcpTest) call(t *testing.T, token, tool string, args map[string]any) toolResult {
	t.Helper()
	params := map[string]any{"name": tool}
	if args != nil {
		params["arguments"] = args
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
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
	var reply struct {
		Result toolResult
		Error  any
	}
	if err := json.Unmarshal(raw, &reply); err != nil || resp.StatusCode != 200 || reply.Error != nil {
		t.Fatalf("%s: %d %s", tool, resp.StatusCode, raw)
	}
	return reply.Result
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

// shelfLogin logs shelf-mcp in to the server with the Owner's approval.
func (m *mcpTest) shelfLogin(t *testing.T, token string) {
	t.Helper()
	start := m.ok(t, token, "shelf_login", nil)
	if start["verification_uri"] != m.url+"/cli/approve" {
		t.Fatalf("login: %v", start)
	}
	if err := m.cli.Approve(context.Background(), start["user_code"].(string), ""); err != nil {
		t.Fatal(err)
	}
	if done := m.ok(t, token, "shelf_login_finish", nil); done["status"] != "logged_in" || done["device_name"] != "Shelf MCP" {
		t.Fatalf("finish: %v", done)
	}
}

func TestRustMCPLogin(t *testing.T) {
	m := newMCP(t)
	ctx := context.Background()
	token := m.connect(t, "shelf:read shelf:write")

	if s := m.ok(t, token, "shelf_status", nil); s["authenticated"] != true || s["logged_in"] != false || s["server"] != m.url {
		t.Fatalf("status before login: %v", s)
	}
	m.refused(t, token, "shelf_list", nil, "shelf_login")
	m.refused(t, token, "shelf_login_finish", nil, "No login is open")

	start := m.ok(t, token, "shelf_login", nil)
	if err := m.cli.Deny(ctx, start["user_code"].(string)); err != nil {
		t.Fatal(err)
	}
	m.refused(t, token, "shelf_login_finish", nil, "denied")

	// shelf_login checks an open login: the same code while it waits, a new
	// code after a denial, and the key after an approval.
	start = m.ok(t, token, "shelf_login", nil)
	if again := m.ok(t, token, "shelf_login", nil); again["user_code"] != start["user_code"] {
		t.Fatalf("a second shelf_login changed the code: %v", again)
	}
	if err := m.cli.Deny(ctx, start["user_code"].(string)); err != nil {
		t.Fatal(err)
	}
	next := m.ok(t, token, "shelf_login", nil)
	if next["user_code"] == start["user_code"] {
		t.Fatal("shelf_login gave a denied code again")
	}
	if err := m.cli.Approve(ctx, next["user_code"].(string), ""); err != nil {
		t.Fatal(err)
	}
	if done := m.ok(t, token, "shelf_login", nil); done["status"] != "logged_in" {
		t.Fatalf("shelf_login after the approval: %v", done)
	}

	m.shelfLogin(t, token)
	m.shelfLogin(t, token) // replaces the first key
	keys, err := m.cli.Keys(ctx)
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys after two logins: %v %v", keys, err)
	}
	saved, err := os.ReadFile(m.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(m.keyFile); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("key file: %v %v", info, err)
	}
	var file struct{ Key string }
	if err := json.Unmarshal(saved, &file); err != nil || !strings.HasPrefix(file.Key, auth.KeyPrefix) {
		t.Fatalf("key file: %v", err)
	}

	m.ok(t, token, "shelf_set_device_name", map[string]any{"name": "Droplet"})
	status := m.call(t, token, "shelf_status", nil)
	if s := status.StructuredContent; s["logged_in"] != true || s["device_name"] != "Droplet" {
		t.Fatalf("status: %v", s)
	}
	if strings.Contains(status.text(), file.Key) || strings.Contains(status.text(), token) {
		t.Fatal("status shows a credential")
	}

	// The Owner cancels the key on the Admin page.
	if err := m.cli.Revoke(ctx, keys[0].ID); err != nil {
		t.Fatal(err)
	}
	if s := m.ok(t, token, "shelf_status", nil); s["logged_in"] != false {
		t.Fatalf("status after cancel: %v", s)
	}
	m.refused(t, token, "shelf_list", nil, "Call shelf_login")

	m.shelfLogin(t, token)
	m.ok(t, token, "shelf_logout", nil)
	if keys, _ := m.cli.Keys(ctx); len(keys) != 0 {
		t.Fatalf("keys after logout: %v", keys)
	}
	if _, err := os.Stat(m.keyFile); !os.IsNotExist(err) {
		t.Fatalf("key file after logout: %v", err)
	}
}

func TestRustMCPManagesSites(t *testing.T) {
	m := newMCP(t)
	ctx := context.Background()
	token := m.connect(t, "shelf:write shelf:read") // the order does not matter
	m.shelfLogin(t, token)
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

	// A read-only connection sees Sites but changes nothing.
	reader := m.connect(t, "shelf:read")
	m.ok(t, reader, "shelf_list", nil)
	m.ok(t, reader, "shelf_info", path(nil))
	for tool, args := range map[string]map[string]any{
		"shelf_set_visibility":  path(map[string]any{"visibility": "public"}),
		"shelf_set_archived":    path(map[string]any{"archived": true}),
		"shelf_set_info":        path(map[string]any{"name": "x"}),
		"shelf_delete":          path(map[string]any{"confirm_path": "draft"}),
		"shelf_set_device_name": {"name": "x"},
		"shelf_login":           nil,
		"shelf_login_finish":    nil,
		"shelf_logout":          nil,
	} {
		m.refused(t, reader, tool, args, "can only read")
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

	// The checks need no login.
	if c := check(false, text("index.html", "hi")); c["ready"] != true || c["limits_from"] != "defaults" {
		t.Fatalf("check without a login: %v", c)
	}
	m.refused(t, token, "shelf_upload", args("folder", nil, text("index.html", "hi")), "shelf_login")
	m.shelfLogin(t, token)
	if c := check(false, text("index.html", "hi"), text(".env", "x")); c["limits_from"] != "server" || len(c["not_uploaded"].([]any)) != 1 {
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
	m.refused(t, reader, "shelf_upload", args("folder", obj{"replace": true}, index), "can only read")
}

func TestRustMCPFetch(t *testing.T) {
	m := newMCP(t)
	ctx := context.Background()
	type obj = map[string]any
	m.shelfLogin(t, m.connect(t, "shelf:read shelf:write"))
	reader := m.connect(t, "shelf:read") // a read-only connection can do all of this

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

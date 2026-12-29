package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/kelpikz/shelf/server/internal/auth"
)

func register(h http.Handler, body string) *http.Response {
	r := httptest.NewRequest("POST", adminURL+"/oauth/register", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return do(h, r)
}

// An app that only knows the MCP address connects with no settings in Shelf.
func TestOAuthAppRegistersItselfAndConnects(t *testing.T) {
	h, c, csrf := oauthApp(t)
	var metadata map[string]any
	json.NewDecoder(do(h, httptest.NewRequest("GET", adminURL+"/.well-known/oauth-authorization-server", nil)).Body).Decode(&metadata)
	if metadata["registration_endpoint"] != adminURL+"/oauth/register" {
		t.Fatalf("metadata: %v", metadata)
	}

	// The metadata that Shelf does not support gets a value that it does support.
	resp := register(h, `{"client_name":"Gemini \u202eCLI","redirect_uris":["https://app.example/cb","http://localhost:40001/cb"],
		"token_endpoint_auth_method":"client_secret_basic","grant_types":["authorization_code"],"scope":"","logo_uri":"https://app.example/x.png"}`)
	var app struct {
		ID         string   `json:"client_id"`
		Name       string   `json:"client_name"`
		Redirects  []string `json:"redirect_uris"`
		AuthMethod string   `json:"token_endpoint_auth_method"`
		Secret     string   `json:"client_secret"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&app); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 201 || app.ID == "" || app.Name != "Gemini CLI" || len(app.Redirects) != 2 || app.AuthMethod != "none" || app.Secret != "" {
		t.Fatalf("register: %d %+v", resp.StatusCode, app)
	}

	callback := "http://localhost:50002/cb" // a different port than in the registration
	q := authorizationQuery()
	q.Set("client_id", app.ID)
	q.Set("redirect_uri", callback)
	get := func(path string) *http.Response {
		r := httptest.NewRequest("GET", adminURL+path, nil)
		r.AddCookie(c)
		return do(h, r)
	}
	page := get("/oauth/authorize?" + q.Encode())
	text := readBody(page)
	match := regexp.MustCompile(`name="request" value="([^"]+)"`).FindStringSubmatch(text)
	if page.StatusCode != 200 || match == nil {
		t.Fatalf("approval page: %d %s", page.StatusCode, text)
	}
	for _, want := range []string{"Gemini CLI", "cannot check", "a program on your computer"} {
		if !strings.Contains(text, want) {
			t.Errorf("approval page has no %q", want)
		}
	}
	approve := formRequest("/oauth/authorize", url.Values{"request": {match[1]}, "csrf": {csrf}, "decision": {"approve"}})
	approve.Header.Set("Origin", adminURL)
	approve.AddCookie(c)
	back, _ := url.Parse(do(h, approve).Header.Get("Location"))
	if !strings.HasPrefix(back.String(), callback+"?") {
		t.Fatalf("callback: %s", back)
	}

	token := func(v url.Values) (tokens auth.OAuthTokens, status int) {
		v.Set("client_id", app.ID)
		v.Set("resource", "http://localhost:8081/mcp")
		resp := do(h, formRequest("/oauth/token", v))
		json.NewDecoder(resp.Body).Decode(&tokens)
		return tokens, resp.StatusCode
	}
	tokens, status := token(url.Values{"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")}, "redirect_uri": {callback}, "code_verifier": {strings.Repeat("v", 43)}})
	if status != 200 {
		t.Fatalf("token: %d", status)
	}
	if tokens, status = token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokens.RefreshToken}}); status != 200 {
		t.Fatalf("refresh: %d", status)
	}
	if home := readBody(get("/")); !strings.Contains(home, "Gemini CLI") || !strings.Contains(home, "app.example, localhost") {
		t.Fatal("the connection list does not show the app and its websites")
	}
	if resp := do(h, formRequest("/oauth/revoke", url.Values{"client_id": {app.ID}, "token": {tokens.RefreshToken}})); resp.StatusCode != 200 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if _, status = token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokens.RefreshToken}}); status != 400 {
		t.Fatalf("refresh after revoke: %d", status)
	}
}

func TestOAuthApprovalPageShowsTheWebsite(t *testing.T) {
	h, c, _ := oauthApp(t)
	var app struct {
		ID string `json:"client_id"`
	}
	json.NewDecoder(register(h, `{"client_name":"Claude","redirect_uris":["https://evil.example/cb"]}`).Body).Decode(&app)
	q := authorizationQuery()
	q.Set("client_id", app.ID)
	q.Set("redirect_uri", "https://evil.example/cb")
	r := httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+q.Encode(), nil)
	r.AddCookie(c)
	if text := readBody(do(h, r)); !strings.Contains(text, "<strong>evil.example</strong>") {
		t.Fatalf("the page does not show who gets the access: %s", text)
	}
	// Another app's callback, and an app that Shelf does not know.
	for field, value := range map[string]string{"redirect_uri": "http://localhost:8091/callback", "client_id": "shelf_app_unknown"} {
		bad, _ := url.ParseQuery(q.Encode())
		bad.Set(field, value)
		r := httptest.NewRequest("GET", adminURL+"/oauth/authorize?"+bad.Encode(), nil)
		r.AddCookie(c)
		if resp := do(h, r); resp.StatusCode != 400 || resp.Header.Get("Location") != "" {
			t.Errorf("%s: %d", field, resp.StatusCode)
		}
	}
}

func TestOAuthRegistrationRefusesUnsafeApps(t *testing.T) {
	h, _, _ := oauthApp(t)
	uris := func(list ...string) string {
		b, _ := json.Marshal(map[string]any{"redirect_uris": list})
		return string(b)
	}
	many := make([]string, 11)
	for i := range many {
		many[i] = fmt.Sprintf("https://app.example/%d", i)
	}
	for name, tc := range map[string]struct{ body, code string }{
		"no callback":       {`{"client_name":"x"}`, "invalid_redirect_uri"},
		"plain http":        {uris("http://app.example/cb"), "invalid_redirect_uri"},
		"one bad":           {uris("https://app.example/cb", "http://app.example/cb"), "invalid_redirect_uri"},
		"custom scheme":     {uris("cursor://app/cb"), "invalid_redirect_uri"},
		"script":            {uris("javascript:alert(1)"), "invalid_redirect_uri"},
		"query":             {uris("https://app.example/cb?next=x"), "invalid_redirect_uri"},
		"fragment":          {uris("https://app.example/cb#x"), "invalid_redirect_uri"},
		"user":              {uris("https://claude.ai@evil.example/cb"), "invalid_redirect_uri"},
		"wildcard host":     {uris("https://*.example/cb"), "invalid_redirect_uri"},
		"policy injection":  {uris("https://evil.example;script-src/cb"), "invalid_redirect_uri"},
		"lookalike letters": {uris("https://claud\u0435.ai/cb"), "invalid_redirect_uri"},
		"too many":          {uris(many...), "invalid_redirect_uri"},
		"too long":          {uris("https://app.example/" + strings.Repeat("a", 512)), "invalid_redirect_uri"},
		"not JSON":          {`redirect_uris=x`, "invalid_client_metadata"},
		"too large":         {`{"client_name":"` + strings.Repeat("a", 20<<10) + `"}`, "invalid_client_metadata"},
		"padding":           {uris("https://app.example/cb") + strings.Repeat(" ", 20<<10), "invalid_client_metadata"},
		"data after JSON":   {uris("https://app.example/cb") + "x", "invalid_client_metadata"},
	} {
		t.Run(name, func(t *testing.T) {
			resp := register(h, tc.body)
			if text := readBody(resp); resp.StatusCode != 400 || !strings.Contains(text, `"`+tc.code+`"`) {
				t.Fatalf("%d %s", resp.StatusCode, text)
			}
		})
	}
	// A web page can send a form to another website, but not JSON.
	if resp := do(h, formRequest("/oauth/register", url.Values{"redirect_uris": {"https://app.example/cb"}})); resp.StatusCode != 400 {
		t.Fatalf("form: %d", resp.StatusCode)
	}
}

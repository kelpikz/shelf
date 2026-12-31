package admin

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/kelpikz/shelf/server/internal/auth"
)

const oauthNextCookie = "__Host-shelf_oauth_next"

const (
	scopeRead  = auth.ScopeRead
	scopeWrite = auth.ScopeWrite
)

// oauthScope gives the scope in one fixed order. Each grant can read; write is optional.
func oauthScope(raw string) (string, bool) {
	switch raw {
	case scopeRead:
		return scopeRead, true
	case scopeRead + " " + scopeWrite, scopeWrite + " " + scopeRead:
		return scopeRead + " " + scopeWrite, true
	}
	return "", false
}

func canWrite(scope string) bool {
	return auth.HasScope(scope, scopeWrite)
}

func (a *App) loginContinuation(r *http.Request) string {
	if c, err := r.Cookie(oauthNextCookie); err == nil && a.mcpEnabled() {
		if q, err := url.ParseQuery(c.Value); err == nil {
			client, err := a.OAuth.Client(r.Context(), q.Get("client_id"))
			if err == nil && a.validOAuthRequest(client, q) {
				return "/oauth/authorize?" + q.Encode()
			}
		}
	}
	return viewContinuation(r)
}

func oauthJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func oauthError(w http.ResponseWriter, status int, code string) {
	oauthJSON(w, status, map[string]string{"error": code})
}

func oauthErrorText(w http.ResponseWriter, code, text string) {
	oauthJSON(w, 400, map[string]string{"error": code, "error_description": text})
}

// oauthClient finds the app, and answers the request on an error.
func (a *App) oauthClient(w http.ResponseWriter, r *http.Request, id string) (auth.OAuthClient, bool) {
	client, err := a.OAuth.Client(r.Context(), id)
	if errors.Is(err, auth.ErrOAuthClient) {
		oauthErrorText(w, "invalid_client", "Shelf does not know this app. Remove Shelf from the app, then add it again.")
		return client, false
	}
	if err != nil {
		a.serverError(w, err)
		return client, false
	}
	return client, true
}

func (a *App) oauthMetadata(w http.ResponseWriter, r *http.Request) {
	oauthJSON(w, 200, map[string]any{
		"issuer": a.AdminURL, "authorization_endpoint": a.AdminURL + "/oauth/authorize",
		"token_endpoint": a.AdminURL + "/oauth/token", "revocation_endpoint": a.AdminURL + "/oauth/revoke",
		"registration_endpoint":    a.AdminURL + "/oauth/register",
		"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"},
		"revocation_endpoint_auth_methods_supported": []string{"none"}, "scopes_supported": []string{scopeRead, scopeWrite},
		"authorization_response_iss_parameter_supported": true,
	})
}

func uniqueValues(values url.Values) bool {
	for _, v := range values {
		if len(v) != 1 {
			return false
		}
	}
	return true
}

func validOAuthSecret(s string, minLen, maxLen int) bool {
	if len(s) < minLen || len(s) > maxLen {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~", c)) {
			return false
		}
	}
	return true
}

// oauthRegister lets an app register itself (RFC 7591), so that it needs no
// settings here. It has no login: the Owner approves each connection.
func (a *App) oauthRegister(w http.ResponseWriter, r *http.Request) {
	var app struct {
		Name      string   `json:"client_name"`
		Redirects []string `json:"redirect_uris"`
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil || mediaType != "application/json" || readErr != nil || json.Unmarshal(body, &app) != nil {
		oauthErrorText(w, "invalid_client_metadata", "Send a JSON object of 16 KB or less.")
		return
	}
	unsafe := func(callback string) bool { return !auth.SafeCallback(callback) }
	if len(app.Redirects) == 0 || len(app.Redirects) > 10 || slices.ContainsFunc(app.Redirects, unsafe) {
		oauthErrorText(w, "invalid_redirect_uri", "Give 1 to 10 callbacks. Each one must use HTTPS, or HTTP on localhost, and must not have a query.")
		return
	}
	client, err := a.OAuth.Register(r.Context(), oauthClientName(app.Name), app.Redirects)
	if err != nil {
		a.serverError(w, err)
		return
	}
	oauthJSON(w, 201, map[string]any{
		"client_id": client.ID, "client_id_issued_at": a.OAuth.Now().Unix(),
		"client_name": client.Name, "redirect_uris": client.RedirectURIs,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": "none", "scope": scopeRead + " " + scopeWrite,
	})
}

// oauthClientName removes the characters that can hide or reorder text on the
// approval page.
func oauthClientName(raw string) string {
	name := []rune(strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return -1
	}, raw)))
	if len(name) == 0 {
		return "Unnamed app"
	}
	return string(name[:min(len(name), 80)])
}

func (a *App) validOAuthRequest(client auth.OAuthClient, q url.Values) bool {
	challenge, err := base64.RawURLEncoding.DecodeString(q.Get("code_challenge"))
	_, scopeOK := oauthScope(q.Get("scope"))
	return uniqueValues(q) && q.Get("response_type") == "code" &&
		client.Allows(q.Get("redirect_uri")) && q.Get("resource") == a.MCPResource &&
		scopeOK && q.Get("code_challenge_method") == "S256" && err == nil && len(challenge) == 32 && len(q.Get("code_challenge")) == 43 &&
		len(q.Get("state")) <= 512
}

func (a *App) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	if !isPageVisit(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(r.URL.RawQuery) > 4096 {
		oauthError(w, 400, "invalid_request")
		return
	}
	client, ok := a.oauthClient(w, r, q.Get("client_id"))
	if !ok {
		return
	}
	if !a.validOAuthRequest(client, q) {
		oauthError(w, 400, "invalid_request")
		return
	}
	sess, ok := a.session(w, r)
	if !ok {
		// Store nothing before the login: Visitors could fill the pending requests.
		http.SetCookie(w, &http.Cookie{Name: oauthNextCookie, Value: q.Encode(), Path: "/", MaxAge: 600, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	scope, _ := oauthScope(q.Get("scope"))
	id, err := a.OAuth.Start(r.Context(), auth.OAuthRequest{ClientID: client.ID, RedirectURI: q.Get("redirect_uri"), Resource: q.Get("resource"), Scope: scope, State: q.Get("state"), Challenge: q.Get("code_challenge")})
	if err != nil {
		a.serverError(w, err)
		return
	}
	// Keep the same-origin policy from securityHeaders. A no-referrer
	// consent page makes browser form POSTs send Origin: null.
	allowOAuthCallback(w, q.Get("redirect_uri"))
	callback, _ := url.Parse(q.Get("redirect_uri"))
	a.render(w, 200, "oauth.html", map[string]any{
		"Request": id, "Client": client.Name,
		"Host": callback.Host, "OnComputer": callback.Scheme == "http", "Redirect": q.Get("redirect_uri"),
		"CSRF": sess.CSRF, "CanWrite": canWrite(scope),
	})
}

func oauthForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.URL.RawQuery != "" || err != nil || mediaType != "application/x-www-form-urlencoded" || r.ParseForm() != nil || !uniqueValues(r.PostForm) {
		oauthError(w, 400, "invalid_request")
		return false
	}
	return true
}

func (a *App) oauthDecision(w http.ResponseWriter, r *http.Request) {
	if !oauthForm(w, r) {
		return
	}
	if _, ok := a.checkPost(w, r); !ok {
		return
	}
	id := r.PostForm.Get("request")
	if !validOAuthSecret(id, 43, 43) {
		oauthError(w, 400, "invalid_request")
		return
	}
	pending, err := a.OAuth.Pending(r.Context(), id)
	if errors.Is(err, auth.ErrOAuthGrant) {
		oauthError(w, 400, "invalid_request")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	client, ok := a.oauthClient(w, r, pending.ClientID)
	if !ok {
		return
	}
	if pending.Resource != a.MCPResource || !client.Allows(pending.RedirectURI) {
		oauthError(w, 400, "invalid_request")
		return
	}
	result := url.Values{"iss": {a.AdminURL}}
	if pending.State != "" {
		result.Set("state", pending.State)
	}
	switch r.PostForm.Get("decision") {
	case "approve":
		code, _, err := a.OAuth.Approve(r.Context(), id)
		if err != nil {
			oauthError(w, 400, "invalid_request")
			return
		}
		result.Set("code", code)
	case "deny":
		if err := a.OAuth.Deny(r.Context(), id); err != nil {
			a.serverError(w, err)
			return
		}
		result.Set("error", "access_denied")
	default:
		oauthError(w, 400, "invalid_request")
		return
	}
	clearCookie(w, oauthNextCookie)
	w.Header().Set("Referrer-Policy", "no-referrer")
	allowOAuthCallback(w, pending.RedirectURI)
	target, _ := url.Parse(pending.RedirectURI)
	target.RawQuery = result.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

// Browsers can apply the consent page's form-action policy to a POST redirect.
// Allow only the checked callback origin for this one approval page.
func allowOAuthCallback(w http.ResponseWriter, callback string) {
	u, err := url.Parse(callback)
	if err != nil {
		return
	}
	origin := u.Scheme + "://" + u.Host
	policy := w.Header().Get("Content-Security-Policy")
	w.Header().Set("Content-Security-Policy", strings.Replace(policy, "form-action 'self';", "form-action 'self' "+origin+";", 1))
}

func (a *App) oauthToken(w http.ResponseWriter, r *http.Request) {
	if !oauthForm(w, r) {
		return
	}
	f := r.PostForm
	if r.Header.Get("Authorization") != "" {
		oauthError(w, 400, "invalid_client")
		return
	}
	client, ok := a.oauthClient(w, r, f.Get("client_id"))
	if !ok {
		return
	}
	if f.Get("resource") != a.MCPResource {
		oauthError(w, 400, "invalid_target")
		return
	}
	var tokens auth.OAuthTokens
	var err error
	switch f.Get("grant_type") {
	case "authorization_code":
		if !validOAuthSecret(f.Get("code"), 43, 43) || !validOAuthSecret(f.Get("code_verifier"), 43, 128) || !client.Allows(f.Get("redirect_uri")) {
			oauthError(w, 400, "invalid_grant")
			return
		}
		tokens, err = a.OAuth.Exchange(r.Context(), f.Get("code"), client.ID, f.Get("redirect_uri"), f.Get("resource"), f.Get("code_verifier"))
	case "refresh_token":
		tokens, err = a.OAuth.Refresh(r.Context(), f.Get("refresh_token"), client.ID, f.Get("resource"))
	default:
		oauthError(w, 400, "unsupported_grant_type")
		return
	}
	if errors.Is(err, auth.ErrOAuthGrant) {
		oauthError(w, 400, "invalid_grant")
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	oauthJSON(w, 200, tokens)
}

func (a *App) oauthRevoke(w http.ResponseWriter, r *http.Request) {
	if !oauthForm(w, r) {
		return
	}
	if r.Header.Get("Authorization") != "" {
		oauthError(w, 400, "invalid_client")
		return
	}
	client, ok := a.oauthClient(w, r, r.PostForm.Get("client_id"))
	if !ok {
		return
	}
	if err := a.OAuth.Revoke(r.Context(), r.PostForm.Get("token"), client.ID); err != nil {
		a.serverError(w, err)
		return
	}
	oauthJSON(w, 200, map[string]any{})
}

// oauthSession checks an opaque token online. Only the holder can inspect it.
// This is not a CLI key endpoint and never accepts browser cookies.
func (a *App) oauthSession(w http.ResponseWriter, r *http.Request) {
	token, ok := a.sessionRequest(w, r)
	if !ok {
		return
	}
	session, err := a.OAuth.Check(r.Context(), token, a.MCPResource)
	if errors.Is(err, auth.ErrOAuthGrant) {
		oauthChallenge(w)
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	oauthJSON(w, 200, map[string]any{"iss": a.AdminURL, "sub": strconv.FormatInt(a.OwnerGitHubID, 10), "aud": session.Resource, "scope": session.Scope, "expires_at": session.ExpiresAt})
}

// oauthExchange verifies the MCP's shared secret and the app's OAuth token,
// then issues a short-lived API credential bound to the same OAuth grant.
func (a *App) oauthExchange(w http.ResponseWriter, r *http.Request) {
	secrets := r.Header.Values("X-Shelf-MCP-Secret")
	if a.MCPSecret == "" || len(secrets) != 1 || !auth.Equal(secrets[0], a.MCPSecret) {
		oauthError(w, 403, "invalid_client")
		return
	}
	token, ok := a.sessionRequest(w, r)
	if !ok {
		return
	}
	session, apiToken, apiExpiresAt, err := a.OAuth.ExchangeForAPI(r.Context(), token, a.MCPResource)
	if errors.Is(err, auth.ErrOAuthGrant) {
		oauthChallenge(w)
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	oauthJSON(w, 200, map[string]any{
		"iss":            a.AdminURL,
		"sub":            strconv.FormatInt(a.OwnerGitHubID, 10),
		"aud":            session.Resource,
		"scope":          session.Scope,
		"expires_at":     session.ExpiresAt,
		"api_token":      apiToken,
		"api_expires_at": apiExpiresAt,
	})
}

func (a *App) sessionRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !uniqueValues(q) || len(q) != 1 || q.Get("resource") != a.MCPResource {
		oauthError(w, 400, "invalid_target")
		return "", false
	}
	token, ok := auth.BearerToken(r.Header.Values("Authorization"))
	if !ok {
		oauthChallenge(w)
		return "", false
	}
	return token, true
}

func oauthChallenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	oauthError(w, 401, "invalid_token")
}

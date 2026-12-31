package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kelpikz/shelf/server/internal/store"
)

func newOAuthTest(t *testing.T) *OAuth {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	o := NewOAuth(db)
	now := time.Now()
	o.Now = func() time.Time { return now }
	return o
}

func oauthRequest() (OAuthRequest, string) {
	v := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(v))
	return OAuthRequest{ClientID: "local", RedirectURI: "http://localhost:8091/callback", Resource: "http://localhost:8081/mcp", Scope: "shelf:read", State: "state", Challenge: base64.RawURLEncoding.EncodeToString(sum[:])}, v
}

func issueOAuth(t *testing.T, o *OAuth) (OAuthRequest, OAuthTokens) {
	t.Helper()
	r, v := oauthRequest()
	ctx := context.Background()
	pending, err := o.Start(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := o.Approve(ctx, pending)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := o.Exchange(ctx, code, r.ClientID, r.RedirectURI, r.Resource, v)
	if err != nil {
		t.Fatal(err)
	}
	return r, tokens
}

func TestOAuthCodeIsBoundToPKCEClientRedirectAndResource(t *testing.T) {
	o := newOAuthTest(t)
	ctx := context.Background()
	r, verifier := oauthRequest()
	for _, field := range []string{"verifier", "client", "redirect", "resource"} {
		t.Run(field, func(t *testing.T) {
			pending, _ := o.Start(ctx, r)
			code, _, err := o.Approve(ctx, pending)
			if err != nil {
				t.Fatal(err)
			}
			client, redirect, resource, v := r.ClientID, r.RedirectURI, r.Resource, verifier
			switch field {
			case "verifier":
				v = strings.Repeat("x", 43)
			case "client":
				client = "other"
			case "redirect":
				redirect += "/other"
			case "resource":
				resource += "/other"
			}
			if _, err := o.Exchange(ctx, code, client, redirect, resource, v); !errors.Is(err, ErrOAuthGrant) {
				t.Fatalf("accepted wrong %s: %v", field, err)
			}
			if _, err := o.Exchange(ctx, code, r.ClientID, r.RedirectURI, r.Resource, verifier); err != nil {
				t.Fatal(err)
			}
			if _, err := o.Exchange(ctx, code, r.ClientID, r.RedirectURI, r.Resource, verifier); !errors.Is(err, ErrOAuthGrant) {
				t.Fatal("code replay accepted")
			}
		})
	}
}

func TestOAuthRefreshRotationReplayAndRevocation(t *testing.T) {
	o := newOAuthTest(t)
	r, tokens := issueOAuth(t, o)
	ctx := context.Background()
	if _, err := o.Check(ctx, tokens.AccessToken, r.Resource); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Check(ctx, tokens.AccessToken, "other"); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("wrong audience accepted")
	}
	next, err := o.Refresh(ctx, tokens.RefreshToken, r.ClientID, r.Resource)
	if err != nil {
		t.Fatal(err)
	}
	if next.RefreshToken == tokens.RefreshToken {
		t.Fatal("refresh token did not rotate")
	}
	if _, err := o.Refresh(ctx, tokens.RefreshToken, r.ClientID, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("refresh replay accepted")
	}
	if _, err := o.Check(ctx, next.AccessToken, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("refresh replay did not revoke grant")
	}
	_, tokens = issueOAuth(t, o)
	if err := o.Revoke(ctx, tokens.RefreshToken, r.ClientID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Check(ctx, tokens.AccessToken, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("revoked grant still works")
	}
}

func TestOAuthExpiryAndNoPlaintextCredentials(t *testing.T) {
	o := newOAuthTest(t)
	r, tokens := issueOAuth(t, o)
	var count int
	if err := o.db.QueryRow("SELECT count(*) FROM oauth_tokens WHERE token_hash IN (?,?)", tokens.AccessToken, tokens.RefreshToken).Scan(&count); err != nil || count != 0 {
		t.Fatalf("plaintext tokens stored: %d %v", count, err)
	}
	now := o.Now().Add(o.AccessTTL)
	o.Now = func() time.Time { return now }
	if _, err := o.Check(context.Background(), tokens.AccessToken, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("expired access token accepted")
	}
	next, err := o.Refresh(context.Background(), tokens.RefreshToken, r.ClientID, r.Resource)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(o.GrantTTL)
	if _, err := o.Refresh(context.Background(), next.RefreshToken, r.ClientID, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("expired grant accepted")
	}
}

func TestOAuthRequestAndCodeExpiry(t *testing.T) {
	o := newOAuthTest(t)
	ctx := context.Background()
	r, verifier := oauthRequest()
	id, err := o.Start(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	now := o.Now().Add(10 * time.Minute)
	o.Now = func() time.Time { return now }
	if _, err := o.Pending(ctx, id); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("expired pending request accepted")
	}
	id, err = o.Start(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := o.Approve(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if _, err := o.Exchange(ctx, code, r.ClientID, r.RedirectURI, r.Resource, verifier); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("expired code accepted")
	}
}

func TestOAuthRevokeAll(t *testing.T) {
	o := newOAuthTest(t)
	ctx := context.Background()
	r, first := issueOAuth(t, o)
	_, second := issueOAuth(t, o)
	request, err := o.Start(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := o.Start(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := o.Approve(ctx, approved)
	if err != nil {
		t.Fatal(err)
	}

	if n, err := o.RevokeAll(ctx); err != nil || n != 2 {
		t.Fatalf("RevokeAll: %d, %v", n, err)
	}
	for _, tokens := range []OAuthTokens{first, second} {
		if _, err := o.Check(ctx, tokens.AccessToken, r.Resource); !errors.Is(err, ErrOAuthGrant) {
			t.Errorf("access token still works: %v", err)
		}
		if _, err := o.Refresh(ctx, tokens.RefreshToken, r.ClientID, r.Resource); !errors.Is(err, ErrOAuthGrant) {
			t.Errorf("refresh token still works: %v", err)
		}
	}
	_, verifier := oauthRequest()
	if _, err := o.Exchange(ctx, code, r.ClientID, r.RedirectURI, r.Resource, verifier); !errors.Is(err, ErrOAuthGrant) {
		t.Errorf("approved code still works: %v", err)
	}
	if _, err := o.Pending(ctx, request); !errors.Is(err, ErrOAuthGrant) {
		t.Errorf("waiting request still works: %v", err)
	}
}

func TestOAuthExchangeForAPIAndRevocation(t *testing.T) {
	o := newOAuthTest(t)
	ctx := context.Background()
	r, tokens := issueOAuth(t, o)

	sess, apiToken, apiExp, err := o.ExchangeForAPI(ctx, tokens.AccessToken, r.Resource)
	if err != nil {
		t.Fatal(err)
	}
	if !IsAPIToken(apiToken) || len(apiToken) != len(OAuthAPIPrefix)+RandomTokenLen {
		t.Fatalf("unexpected api token format: %q", apiToken)
	}
	if apiExp != o.Now().Add(o.ExchangeTTL).Unix() || sess.Scope != ScopeRead {
		t.Fatalf("unexpected exchange result: exp=%d sess=%+v", apiExp, sess)
	}
	// CLI keys (49 chars) never match IsAPIToken (53 chars), even with a matching prefix.
	if IsAPIToken(KeyPrefix + "api_" + strings.Repeat("a", 39)) {
		t.Fatal("CLI-length key matched IsAPIToken")
	}
	if IsAPIToken(tokens.AccessToken) || IsAPIToken(tokens.RefreshToken) {
		t.Fatal("OAuth token matched IsAPIToken")
	}

	got, err := o.CheckAPIToken(ctx, apiToken, r.Resource)
	if err != nil || got.Scope != ScopeRead || got.Resource != r.Resource {
		t.Fatalf("CheckAPIToken: %+v %v", got, err)
	}
	if _, err := o.CheckAPIToken(ctx, apiToken, "https://other.example/mcp"); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("wrong audience accepted")
	}
	if _, err := o.CheckAPIToken(ctx, tokens.AccessToken, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("raw MCP access token accepted as API token")
	}
	if _, err := o.CheckAPIToken(ctx, tokens.RefreshToken, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("refresh token accepted as API token")
	}

	// Revocation immediately invalidates the exchanged API token.
	if err := o.Revoke(ctx, tokens.RefreshToken, r.ClientID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CheckAPIToken(ctx, apiToken, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("revoked grant still accepted API token")
	}

	// Expiry is bounded by ExchangeTTL, not the shorter remaining access token TTL,
	// so an upload that starts just before access expiry can still finish.
	_, tokens2 := issueOAuth(t, o)
	_, apiToken2, _, err := o.ExchangeForAPI(ctx, tokens2.AccessToken, r.Resource)
	if err != nil {
		t.Fatal(err)
	}
	now := o.Now().Add(o.ExchangeTTL)
	o.Now = func() time.Time { return now }
	if _, err := o.CheckAPIToken(ctx, apiToken2, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("expired API token accepted")
	}

	// An exchange 2 seconds before access token expiry still gets the full ExchangeTTL.
	now = o.Now().Add(o.AccessTTL - o.ExchangeTTL - 2*time.Second)
	o.Now = func() time.Time { return now }
	_, apiToken3, apiExp3, err := o.ExchangeForAPI(ctx, tokens2.AccessToken, r.Resource)
	if err != nil {
		t.Fatal(err)
	}
	if apiExp3 != o.Now().Add(o.ExchangeTTL).Unix() {
		t.Fatalf("apiExp %d != now+ExchangeTTL %d", apiExp3, o.Now().Add(o.ExchangeTTL).Unix())
	}
	// After the access token expires, the in-flight API token still works until ExchangeTTL.
	now = o.Now().Add(10 * time.Second)
	o.Now = func() time.Time { return now }
	if _, err := o.CheckAPIToken(ctx, apiToken3, r.Resource); err != nil {
		t.Fatalf("in-flight API token rejected early: %v", err)
	}

	// Revocation by a separate process (such as logout-all) that does not share
	// o's in-memory map must still invalidate the API token via the SQLite check.
	otherProcess := NewOAuth(o.db)
	otherProcess.Now = o.Now
	if _, err := otherProcess.RevokeAll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CheckAPIToken(ctx, apiToken3, r.Resource); !errors.Is(err, ErrOAuthGrant) {
		t.Fatal("API token survived out-of-process revocation")
	}

	// Exchange near grant expiry caps apiExp at the grant's expiry.
	_, tokens4 := issueOAuth(t, o)
	tokens4, err = o.Refresh(ctx, tokens4.RefreshToken, r.ClientID, r.Resource)
	if err != nil {
		t.Fatal(err)
	}
	grantEnd := o.Now().Add(o.GrantTTL)
	now = grantEnd.Add(-10 * time.Second)
	o.Now = func() time.Time { return now }
	tokens4, err = o.Refresh(ctx, tokens4.RefreshToken, r.ClientID, r.Resource)
	if err != nil {
		t.Fatal(err)
	}
	_, _, apiExp4, err := o.ExchangeForAPI(ctx, tokens4.AccessToken, r.Resource)
	if err != nil {
		t.Fatal(err)
	}
	if apiExp4 != grantEnd.Unix() {
		t.Fatalf("apiExp %d != grantEnd %d", apiExp4, grantEnd.Unix())
	}
}

func TestBearerTokenParsing(t *testing.T) {
	for _, tc := range []struct {
		headers []string
		want    string
		ok      bool
	}{
		{[]string{"Bearer abc"}, "abc", true},
		{[]string{"bearer abc"}, "abc", true},
		{[]string{"BEARER abc"}, "abc", true},
		{nil, "", false},
		{[]string{"Bearer abc", "Bearer def"}, "", false},
		{[]string{"Basic abc"}, "", false},
		{[]string{"Bearer "}, "", false},
		{[]string{"Bearer a b"}, "", false},
		{[]string{"Bearer " + strings.Repeat("a", 257)}, "", false},
	} {
		got, ok := BearerToken(tc.headers)
		if ok != tc.ok || got != tc.want {
			t.Errorf("BearerToken(%q) = (%q, %v), want (%q, %v)", tc.headers, got, ok, tc.want, tc.ok)
		}
	}
}

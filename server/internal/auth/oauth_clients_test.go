package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOAuthClientAllowsOnlyItsCallbacks(t *testing.T) {
	c := OAuthClient{RedirectURIs: []string{"https://app.example/callback", "http://localhost:3118/callback"}}
	for redirect, want := range map[string]bool{
		"https://app.example/callback":        true,
		"http://localhost:3118/callback":      true,
		"http://localhost:50123/callback":     true, // a desktop app takes a free port
		"http://localhost/callback":           true,
		"https://app.example:8443/callback":   false,
		"https://app.example/callback/other":  false,
		"https://app.example/callback?x=1":    false,
		"http://app.example/callback":         false,
		"http://127.0.0.1:3118/callback":      false,
		"http://localhost:3118/other":         false,
		"http://localhost:3118/callback?x=1":  false,
		"http://localhost.evil.test/callback": false,
		"http://user@localhost:3118/callback": false,
		"http://localhost:3118/callback#":     false,
		"http://localhost:/callback":          false,
		"":                                    false,
	} {
		if got := c.Allows(redirect); got != want {
			t.Errorf("Allows(%q) = %v, want %v", redirect, got, want)
		}
	}
}

func TestOAuthClientsLastOnlyAfterApproval(t *testing.T) {
	o := newOAuthTest(t)
	ctx := context.Background()
	register := func(name string) OAuthClient {
		t.Helper()
		c, err := o.Register(ctx, name, []string{"https://app.example/callback"})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	known := func(c OAuthClient) bool {
		t.Helper()
		got, err := o.Client(ctx, c.ID)
		if err != nil && !errors.Is(err, ErrOAuthClient) {
			t.Fatal(err)
		}
		return err == nil && got.Name == c.Name && got.Allows("https://app.example/callback")
	}

	approved, ignored := register("approved"), register("ignored")
	if !known(approved) || !known(ignored) {
		t.Fatal("a new app is not known")
	}
	r, _ := oauthRequest()
	r.ClientID = approved.ID
	id, err := o.Start(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Approve(ctx, id); err != nil {
		t.Fatal(err)
	}

	// A flood removes the oldest apps that wait, not the approved ones or the newest.
	if _, err := o.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
		INSERT INTO oauth_clients(id,name,redirect_uris,created_at) SELECT 'flood'||i,'','[]',? FROM n`, maxWaitingClients, o.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	newest := register("newest")
	if known(ignored) || !known(newest) || !known(approved) {
		t.Fatalf("after a flood: ignored %v, newest %v, approved %v", known(ignored), known(newest), known(approved))
	}
	var count int
	if err := o.db.QueryRow("SELECT count(*) FROM oauth_clients WHERE approved=0").Scan(&count); err != nil || count != maxWaitingClients {
		t.Fatalf("waiting apps: %d %v", count, err)
	}

	now := o.Now().Add(24 * time.Hour)
	o.Now = func() time.Time { return now }
	if known(newest) || !known(approved) {
		t.Fatalf("after a day: newest %v, approved %v", known(newest), known(approved))
	}
}

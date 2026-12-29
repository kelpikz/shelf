package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kelpikz/shelf/server/internal/utils"
)

var ErrOAuthClient = errors.New("unknown OAuth client")

const (
	maxWaitingClients = 1000
	waitingClientTTL  = 24 * time.Hour
)

// OAuthClient is an MCP app. An app that registered itself chose its own name.
type OAuthClient struct {
	ID, Name     string
	RedirectURIs []string
}

// The host goes into a Content-Security-Policy, and the Owner reads it to
// decide. So it has only lower-case ASCII, without wildcards or a user part.
var callbackPattern = regexp.MustCompile(`^(https://[a-z0-9.-]+|http://localhost|http://127\.0\.0\.1)(:[0-9]{1,5})?(/[^?#]*)?$`)

// SafeCallback checks a callback that an app registers for itself.
func SafeCallback(raw string) bool {
	_, err := url.Parse(raw)
	return err == nil && len(raw) <= 512 && utils.IsASCII(raw) && callbackPattern.MatchString(raw)
}

// Allows is true for a registered callback. The port of a loopback callback is
// free, because desktop apps take a new one for each login (RFC 8252, 7.3).
func (c OAuthClient) Allows(redirect string) bool {
	if slices.Contains(c.RedirectURIs, redirect) {
		return true
	}
	loopback := withoutLoopbackPort(redirect)
	return loopback != "" && SafeCallback(redirect) && slices.ContainsFunc(c.RedirectURIs, func(registered string) bool {
		return withoutLoopbackPort(registered) == loopback
	})
}

// withoutLoopbackPort gives "" for a callback that is not on this computer.
func withoutLoopbackPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") {
		return ""
	}
	u.Host = u.Hostname()
	return u.String()
}

// Hosts lists the hosts of the callbacks, for display.
func (c OAuthClient) Hosts() string {
	var hosts []string
	for _, raw := range c.RedirectURIs {
		if u, err := url.Parse(raw); err == nil && !slices.Contains(hosts, u.Hostname()) {
			hosts = append(hosts, u.Hostname())
		}
	}
	return strings.Join(hosts, ", ")
}

// Register stores an app without a login. The app gets no access: each
// connection needs the approval of the Owner. The caller checks the callbacks.
func (o *OAuth) Register(ctx context.Context, name string, redirects []string) (OAuthClient, error) {
	c := OAuthClient{ID: "shelf_app_" + RandomToken(), Name: name, RedirectURIs: redirects}
	uris, err := json.Marshal(redirects)
	if err != nil {
		return c, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	// Remove the oldest waiting apps instead of refusing a new one. A flood
	// must not stop the Owner from connecting an app.
	if _, err = tx.ExecContext(ctx, `DELETE FROM oauth_clients WHERE approved=0 AND (created_at<=? OR id IN (
		SELECT id FROM oauth_clients WHERE approved=0 ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET ?))`,
		o.waitingSince(), maxWaitingClients-1); err != nil {
		return c, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO oauth_clients(id,name,redirect_uris,created_at) VALUES(?,?,?,?)`, c.ID, name, string(uris), o.Now().Unix()); err != nil {
		return c, err
	}
	return c, tx.Commit()
}

func (o *OAuth) waitingSince() int64 { return o.Now().Add(-waitingClientTTL).Unix() }

// Client finds an app that registered itself.
func (o *OAuth) Client(ctx context.Context, id string) (OAuthClient, error) {
	c := OAuthClient{ID: id}
	var uris string
	err := o.db.QueryRowContext(ctx, `SELECT name,redirect_uris FROM oauth_clients WHERE id=? AND (approved=1 OR created_at>?)`, id, o.waitingSince()).Scan(&c.Name, &uris)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrOAuthClient
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(uris), &c.RedirectURIs)
}

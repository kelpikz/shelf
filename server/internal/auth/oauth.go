package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	ScopeRead         = "shelf:read"
	ScopeWrite        = "shelf:write"
	OAuthAccessPrefix = "shelf_mcp_"
	OAuthAPIPrefix    = "shelf_api_"
	RandomTokenLen    = 43
	maxAPITokens      = 1024
)

var ErrOAuthGrant = errors.New("invalid or expired OAuth grant")

// HasScope checks for an exact space-separated scope word.
func HasScope(scope, want string) bool {
	return slices.Contains(strings.Fields(scope), want)
}

// IsAPIToken reports whether token has the exact format of an exchanged MCP API token.
// CLI keys have a different length, so valid CLI keys never match this check.
func IsAPIToken(token string) bool {
	return strings.HasPrefix(token, OAuthAPIPrefix) && len(token) == len(OAuthAPIPrefix)+RandomTokenLen
}

// BearerToken extracts a single Bearer credential from Authorization headers.
// Duplicate headers, other schemes, spaces, or overly long tokens fail.
func BearerToken(headers []string) (string, bool) {
	if len(headers) != 1 {
		return "", false
	}
	scheme, token, ok := strings.Cut(headers[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > 256 || strings.ContainsAny(token, " \t\r\n") {
		return "", false
	}
	return token, true
}

type OAuthRequest struct {
	ClientID, RedirectURI, Resource, Scope, State, Challenge string
}

type OAuthTokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

type OAuthSession struct {
	Scope     string `json:"scope"`
	Resource  string `json:"aud"`
	ExpiresAt int64  `json:"expires_at"`
}

type apiTokenRecord struct {
	grantID   string
	resource  string
	scope     string
	expiresAt int64
}

// OAuth stores only hashes of codes, tokens, and pending request handles.
// Browser handlers must verify the Owner and ask for approval before Approve.
type OAuth struct {
	db                               *sql.DB
	mu                               sync.Mutex
	Now                              func() time.Time
	AccessTTL, GrantTTL, ExchangeTTL time.Duration
	apiTokens                        map[string]apiTokenRecord
}

func NewOAuth(db *sql.DB) *OAuth {
	return &OAuth{db: db, Now: time.Now, AccessTTL: 15 * time.Minute, GrantTTL: 30 * 24 * time.Hour, ExchangeTTL: 5 * time.Minute}
}

func (o *OAuth) Start(ctx context.Context, r OAuthRequest) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	id := RandomToken()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Expired requests are never usable. Bound accumulation from repeated starts.
	for _, table := range []string{"oauth_requests", "oauth_codes", "oauth_grants"} {
		if _, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE expires_at <= ?", o.Now().Unix()); err != nil {
			return "", err
		}
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM oauth_requests").Scan(&count); err != nil {
		return "", err
	}
	if count >= 100 {
		return "", errors.New("too many pending OAuth requests")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO oauth_requests VALUES(?,?,?,?,?,?,?,?)`, hash(id), r.ClientID, r.RedirectURI, r.Resource, r.Scope, r.State, r.Challenge, o.Now().Add(10*time.Minute).Unix())
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (o *OAuth) Pending(ctx context.Context, id string) (OAuthRequest, error) {
	var r OAuthRequest
	err := o.db.QueryRowContext(ctx, `SELECT client_id,redirect_uri,resource,scope,state,challenge FROM oauth_requests WHERE request_hash=? AND expires_at>?`, hash(id), o.Now().Unix()).Scan(&r.ClientID, &r.RedirectURI, &r.Resource, &r.Scope, &r.State, &r.Challenge)
	return r, grantError(err)
}

func (o *OAuth) Approve(ctx context.Context, id string) (string, OAuthRequest, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return "", OAuthRequest{}, err
	}
	defer tx.Rollback()
	var r OAuthRequest
	err = tx.QueryRowContext(ctx, `DELETE FROM oauth_requests WHERE request_hash=? AND expires_at>? RETURNING client_id,redirect_uri,resource,scope,state,challenge`, hash(id), o.Now().Unix()).Scan(&r.ClientID, &r.RedirectURI, &r.Resource, &r.Scope, &r.State, &r.Challenge)
	if err != nil {
		return "", r, grantError(err)
	}
	code := RandomToken()
	_, err = tx.ExecContext(ctx, `INSERT INTO oauth_codes VALUES(?,?,?,?,?,?,?)`, hash(code), r.ClientID, r.RedirectURI, r.Resource, r.Scope, r.Challenge, o.Now().Add(time.Minute).Unix())
	if err != nil {
		return "", r, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE oauth_clients SET approved=1 WHERE id=?", r.ClientID); err != nil {
		return "", r, err
	}
	return code, r, tx.Commit()
}

func (o *OAuth) Deny(ctx context.Context, id string) error {
	_, err := o.db.ExecContext(ctx, "DELETE FROM oauth_requests WHERE request_hash=?", hash(id))
	return err
}

func (o *OAuth) Exchange(ctx context.Context, code, client, redirect, resource, verifier string) (OAuthTokens, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return OAuthTokens{}, err
	}
	defer tx.Rollback()
	var r OAuthRequest
	err = tx.QueryRowContext(ctx, `DELETE FROM oauth_codes WHERE code_hash=? AND expires_at>? RETURNING client_id,redirect_uri,resource,scope,challenge`, hash(code), o.Now().Unix()).Scan(&r.ClientID, &r.RedirectURI, &r.Resource, &r.Scope, &r.Challenge)
	if err != nil {
		return OAuthTokens{}, grantError(err)
	}
	sum := sha256.Sum256([]byte(verifier))
	if r.ClientID != client || r.RedirectURI != redirect || r.Resource != resource || !Equal(r.Challenge, base64.RawURLEncoding.EncodeToString(sum[:])) {
		return OAuthTokens{}, ErrOAuthGrant
	}
	id := RandomToken()
	expires := o.Now().Add(o.GrantTTL).Unix()
	_, err = tx.ExecContext(ctx, `INSERT INTO oauth_grants(id,client_id,resource,scope,expires_at) VALUES(?,?,?,?,?)`, id, client, resource, r.Scope, expires)
	if err != nil {
		return OAuthTokens{}, err
	}
	tokens, err := o.issue(ctx, tx, id, r.Scope, expires)
	if err != nil {
		return OAuthTokens{}, err
	}
	return tokens, tx.Commit()
}

func (o *OAuth) issue(ctx context.Context, tx *sql.Tx, id, scope string, grantExpiry int64) (OAuthTokens, error) {
	now := o.Now().Unix()
	expires := min(o.Now().Add(o.AccessTTL).Unix(), grantExpiry)
	t := OAuthTokens{AccessToken: OAuthAccessPrefix + RandomToken(), RefreshToken: "shelf_refresh_" + RandomToken(), TokenType: "Bearer", ExpiresIn: expires - now, Scope: scope}
	_, err := tx.ExecContext(ctx, `INSERT INTO oauth_tokens(token_hash,grant_id,kind,expires_at) VALUES(?,?,'access',?),(?,?,'refresh',?)`, hash(t.AccessToken), id, expires, hash(t.RefreshToken), id, grantExpiry)
	return t, err
}

func (o *OAuth) Refresh(ctx context.Context, token, client, resource string) (OAuthTokens, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return OAuthTokens{}, err
	}
	defer tx.Rollback()
	var id, scope string
	var expiry int64
	var used int
	err = tx.QueryRowContext(ctx, `SELECT g.id,g.scope,g.expires_at,t.used FROM oauth_tokens t JOIN oauth_grants g ON g.id=t.grant_id WHERE t.token_hash=? AND t.kind='refresh' AND g.client_id=? AND g.resource=? AND g.revoked=0 AND t.expires_at>? AND g.expires_at>?`, hash(token), client, resource, o.Now().Unix(), o.Now().Unix()).Scan(&id, &scope, &expiry, &used)
	if err != nil {
		return OAuthTokens{}, grantError(err)
	}
	if used != 0 {
		if _, err = tx.ExecContext(ctx, "UPDATE oauth_grants SET revoked=1 WHERE id=?", id); err != nil {
			return OAuthTokens{}, err
		}
		if err = tx.Commit(); err != nil {
			return OAuthTokens{}, err
		}
		o.dropGrantTokensLocked(id)
		return OAuthTokens{}, ErrOAuthGrant
	}
	result, err := tx.ExecContext(ctx, "UPDATE oauth_tokens SET used=1 WHERE token_hash=? AND used=0", hash(token))
	if err != nil {
		return OAuthTokens{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return OAuthTokens{}, err
	}
	if n != 1 {
		return OAuthTokens{}, ErrOAuthGrant
	}
	tokens, err := o.issue(ctx, tx, id, scope, expiry)
	if err != nil {
		return OAuthTokens{}, err
	}
	return tokens, tx.Commit()
}

func (o *OAuth) Check(ctx context.Context, token, resource string) (OAuthSession, error) {
	var s OAuthSession
	err := o.db.QueryRowContext(ctx, `SELECT g.scope,g.resource,t.expires_at FROM oauth_tokens t JOIN oauth_grants g ON g.id=t.grant_id WHERE t.token_hash=? AND t.kind='access' AND t.used=0 AND t.expires_at>? AND g.expires_at>? AND g.revoked=0 AND g.resource=?`, hash(token), o.Now().Unix(), o.Now().Unix(), resource).Scan(&s.Scope, &s.Resource, &s.ExpiresAt)
	return s, grantError(err)
}

// ExchangeForAPI verifies an MCP access token and issues a short-lived API
// credential kept only in process memory and bound to the same OAuth grant.
func (o *OAuth) ExchangeForAPI(ctx context.Context, accessToken, resource string) (OAuthSession, string, int64, error) {
	now := o.Now().Unix()
	var grantID string
	var s OAuthSession
	err := o.db.QueryRowContext(ctx, `SELECT g.id,g.scope,g.resource,t.expires_at FROM oauth_tokens t JOIN oauth_grants g ON g.id=t.grant_id WHERE t.token_hash=? AND t.kind='access' AND t.used=0 AND t.expires_at>? AND g.expires_at>? AND g.revoked=0 AND g.resource=?`, hash(accessToken), now, now, resource).Scan(&grantID, &s.Scope, &s.Resource, &s.ExpiresAt)
	if err != nil {
		return OAuthSession{}, "", 0, grantError(err)
	}
	ttl := o.ExchangeTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	apiExp := min(o.Now().Add(ttl).Unix(), s.ExpiresAt)
	if apiExp <= now {
		return OAuthSession{}, "", 0, ErrOAuthGrant
	}
	apiToken := OAuthAPIPrefix + RandomToken()

	o.mu.Lock()
	if o.apiTokens == nil {
		o.apiTokens = make(map[string]apiTokenRecord)
	}
	for k, rec := range o.apiTokens {
		if rec.expiresAt <= now {
			delete(o.apiTokens, k)
		}
	}
	if len(o.apiTokens) >= maxAPITokens {
		var oldestKey string
		var oldestExp int64
		first := true
		for k, rec := range o.apiTokens {
			if first || rec.expiresAt < oldestExp {
				oldestKey, oldestExp, first = k, rec.expiresAt, false
			}
		}
		if !first {
			delete(o.apiTokens, oldestKey)
		}
	}
	o.apiTokens[hash(apiToken)] = apiTokenRecord{
		grantID:   grantID,
		resource:  s.Resource,
		scope:     s.Scope,
		expiresAt: apiExp,
	}
	o.mu.Unlock()
	return s, apiToken, apiExp, nil
}

// CheckAPIToken checks a short-lived API credential and verifies in SQLite
// that its OAuth grant is still active and not revoked.
func (o *OAuth) CheckAPIToken(ctx context.Context, token, resource string) (OAuthSession, error) {
	if !IsAPIToken(token) || resource == "" {
		return OAuthSession{}, ErrOAuthGrant
	}
	now := o.Now().Unix()
	h := hash(token)
	o.mu.Lock()
	rec, ok := o.apiTokens[h]
	if ok && rec.expiresAt <= now {
		delete(o.apiTokens, h)
		ok = false
	}
	o.mu.Unlock()
	if !ok || rec.resource != resource {
		return OAuthSession{}, ErrOAuthGrant
	}
	var scope, res string
	err := o.db.QueryRowContext(ctx, `SELECT g.scope,g.resource FROM oauth_grants g WHERE g.id=? AND g.revoked=0 AND g.expires_at>? AND g.resource=?`, rec.grantID, now, resource).Scan(&scope, &res)
	if errors.Is(err, sql.ErrNoRows) {
		o.mu.Lock()
		delete(o.apiTokens, h)
		o.mu.Unlock()
		return OAuthSession{}, ErrOAuthGrant
	}
	if err != nil {
		return OAuthSession{}, err
	}
	if scope != rec.scope || res != rec.resource {
		return OAuthSession{}, ErrOAuthGrant
	}
	return OAuthSession{Scope: scope, Resource: res, ExpiresAt: rec.expiresAt}, nil
}

func (o *OAuth) dropGrantTokensLocked(grantID string) {
	for k, rec := range o.apiTokens {
		if rec.grantID == grantID {
			delete(o.apiTokens, k)
		}
	}
}

func (o *OAuth) Revoke(ctx context.Context, token, client string) error {
	rows, err := o.db.QueryContext(ctx, `UPDATE oauth_grants SET revoked=1 WHERE client_id=? AND id IN (SELECT grant_id FROM oauth_tokens WHERE token_hash=?) RETURNING id`, client, hash(token))
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) > 0 {
		o.mu.Lock()
		for _, id := range ids {
			o.dropGrantTokensLocked(id)
		}
		o.mu.Unlock()
	}
	return nil
}

func grantError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOAuthGrant
	}
	return err
}

package auth

import (
	"context"
	"encoding/json"
	"time"
)

type OAuthConnection struct {
	ID, Scope string
	Client    OAuthClient
	ExpiresAt time.Time
}

// Connections includes a grant whose app has no record, so the Owner can still cancel it.
func (o *OAuth) Connections(ctx context.Context) ([]OAuthConnection, error) {
	rows, err := o.db.QueryContext(ctx, `SELECT g.id,g.client_id,coalesce(c.name,g.client_id),coalesce(c.redirect_uris,'[]'),g.scope,g.expires_at
		FROM oauth_grants g LEFT JOIN oauth_clients c ON c.id=g.client_id
		WHERE g.revoked=0 AND g.expires_at>? ORDER BY g.expires_at DESC LIMIT 100`, o.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []OAuthConnection
	for rows.Next() {
		var c OAuthConnection
		var uris string
		var expires int64
		if err := rows.Scan(&c.ID, &c.Client.ID, &c.Client.Name, &uris, &c.Scope, &expires); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(uris), &c.Client.RedirectURIs); err != nil {
			return nil, err
		}
		c.ExpiresAt = time.Unix(expires, 0)
		result = append(result, c)
	}
	return result, rows.Err()
}

// RevokeConnection requires an Owner browser session at the caller.
func (o *OAuth) RevokeConnection(ctx context.Context, id string) error {
	if _, err := o.db.ExecContext(ctx, "UPDATE oauth_grants SET revoked=1 WHERE id=?", id); err != nil {
		return err
	}
	o.mu.Lock()
	o.dropGrantTokensLocked(id)
	o.mu.Unlock()
	return nil
}

// RevokeAll ends every connection and drops the waiting requests and codes,
// which could still become connections. It returns the number of connections.
func (o *OAuth) RevokeAll(ctx context.Context) (int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM oauth_requests; DELETE FROM oauth_codes"); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, "UPDATE oauth_grants SET revoked=1 WHERE revoked=0 AND expires_at>?", o.Now().Unix())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	o.apiTokens = nil
	return n, nil
}

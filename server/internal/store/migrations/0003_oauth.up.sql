CREATE TABLE oauth_requests (
	request_hash TEXT PRIMARY KEY,
	client_id    TEXT NOT NULL,
	redirect_uri TEXT NOT NULL,
	resource     TEXT NOT NULL,
	scope        TEXT NOT NULL,
	state        TEXT NOT NULL,
	challenge    TEXT NOT NULL,
	expires_at   INTEGER NOT NULL
);

CREATE TABLE oauth_codes (
	code_hash    TEXT PRIMARY KEY,
	client_id    TEXT NOT NULL,
	redirect_uri TEXT NOT NULL,
	resource     TEXT NOT NULL,
	scope        TEXT NOT NULL,
	challenge    TEXT NOT NULL,
	expires_at   INTEGER NOT NULL
);

CREATE TABLE oauth_grants (
	id         TEXT PRIMARY KEY,
	client_id  TEXT NOT NULL,
	resource   TEXT NOT NULL,
	scope      TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	revoked    INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE oauth_tokens (
	token_hash TEXT PRIMARY KEY,
	grant_id   TEXT NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
	kind       TEXT NOT NULL CHECK(kind IN ('access','refresh')),
	expires_at INTEGER NOT NULL,
	used       INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX oauth_tokens_grant ON oauth_tokens(grant_id);

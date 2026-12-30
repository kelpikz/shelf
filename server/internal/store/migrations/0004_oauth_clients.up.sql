CREATE TABLE oauth_clients (
	id            TEXT PRIMARY KEY,
	name          TEXT NOT NULL,
	redirect_uris TEXT NOT NULL, -- JSON array
	created_at    INTEGER NOT NULL,
	approved      INTEGER NOT NULL DEFAULT 0
);

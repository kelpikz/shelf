-- Frozen copy of the production database shape (user_version 1). Never edit.
CREATE TABLE IF NOT EXISTS sessions (
	id_hash         TEXT PRIMARY KEY,
	csrf            TEXT NOT NULL,
	display_name    TEXT NOT NULL,
	avatar_url      TEXT NOT NULL,
	created_at      INTEGER NOT NULL,
	renewed_at      INTEGER NOT NULL,
	idle_expires_at INTEGER NOT NULL,
	max_expires_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sites (
	id          INTEGER PRIMARY KEY,
	path        TEXT NOT NULL UNIQUE,
	kind        TEXT NOT NULL,             -- "file" or "folder"
	file        TEXT NOT NULL,             -- the file name of a one-file Site
	folder      TEXT NOT NULL,             -- the folder in DATA_DIR/sites
	visibility  TEXT NOT NULL,             -- "public" or "private"
	archived    INTEGER NOT NULL,
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL           -- the last upload
);

CREATE TABLE IF NOT EXISTS view_codes (
 id_hash TEXT PRIMARY KEY,
 browser_hash TEXT NOT NULL,
 session_hash TEXT NOT NULL REFERENCES sessions(id_hash) ON DELETE CASCADE,
 expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS view_sessions (
 id_hash TEXT PRIMARY KEY,
 session_hash TEXT NOT NULL REFERENCES sessions(id_hash) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS cli_logins (
	device_hash TEXT PRIMARY KEY,          -- hash of the secret device code
	user_code   TEXT NOT NULL UNIQUE,      -- the short code, without the dash
	device_name TEXT NOT NULL,
	ip          TEXT NOT NULL,
	status      TEXT NOT NULL,             -- "pending", "approved", or "denied"
	created_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL,
	polled_at   INTEGER NOT NULL           -- 0 before the first poll
);

CREATE TABLE IF NOT EXISTS cli_keys (
	id           INTEGER PRIMARY KEY AUTOINCREMENT, -- never reused: a stale Cancel form must not hit a newer key
	key_hash     TEXT NOT NULL UNIQUE,
	device_name  TEXT NOT NULL,
	created_at   INTEGER NOT NULL,
	expires_at   INTEGER NOT NULL,
	last_used_at INTEGER NOT NULL
);
INSERT INTO sites (path, kind, file, folder, visibility, archived, created_at, updated_at) VALUES ('notes', 'folder', '', 'f1', 'public', 0, 1, 1);
ALTER TABLE sites ADD COLUMN name TEXT NOT NULL DEFAULT '';
ALTER TABLE sites ADD COLUMN description TEXT NOT NULL DEFAULT '';
UPDATE sites SET name = path;
PRAGMA user_version = 1;

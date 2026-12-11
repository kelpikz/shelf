// Package store opens the SQLite database and creates the tables.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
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
`

// migrations change the tables made by schema. Never edit or reorder a
// step; append a new one. PRAGMA user_version holds the count of steps run.
var migrations = []string{
	`ALTER TABLE sites ADD COLUMN name TEXT NOT NULL DEFAULT '';
	 ALTER TABLE sites ADD COLUMN description TEXT NOT NULL DEFAULT '';
	 UPDATE sites SET name = path;`,
}

// Open opens (or creates) shelf.db in dataDir.
func Open(dataDir string) (*sql.DB, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	file := filepath.Join(dataDir, "shelf.db")
	_, statErr := os.Stat(file)
	isNew := errors.Is(statErr, fs.ErrNotExist)
	dsn := "file:" + file +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("create tables: %w", err)
	}
	if err := migrate(db, file, isNew); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// migrate runs the pending migrations. On a database with data, it first
// writes a backup next to it, and stops if the backup fails.
func migrate(db *sql.DB, file string, isNew bool) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version >= len(migrations) {
		return nil
	}
	if !isNew {
		backup := fmt.Sprintf("%s.bak-%d", file, time.Now().Unix())
		if _, err := db.Exec(`VACUUM INTO ?`, backup); err != nil {
			return fmt.Errorf("backup before migration failed, nothing changed: %w", err)
		}
		log.Printf("store: backup %s before migration", backup)
	}
	for i := version; i < len(migrations); i++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	return nil
}

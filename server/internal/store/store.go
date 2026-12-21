// Package store opens the SQLite database, runs the migrations, and makes
// and restores backups. See migrate.go for the rules of a migration.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

const dbFile = "shelf.db"

// Open opens (or creates) shelf.db in dataDir. It first puts in place a
// backup that StageRestore got ready, then runs the pending migrations.
func Open(dataDir string) (*sql.DB, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	if err := applyRestore(dataDir); err != nil {
		return nil, fmt.Errorf("restore: %w", err)
	}
	ms, err := loadMigrations(migrationsFS())
	if err != nil {
		return nil, err
	}
	file := filepath.Join(dataDir, dbFile)
	_, statErr := os.Stat(file)
	isNew := errors.Is(statErr, fs.ErrNotExist)
	db, err := openFile(file)
	if err != nil {
		return nil, err
	}
	if err := migrate(db, dataDir, isNew, ms); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// OpenExisting opens shelf.db without a restore or a migration, for the
// shelf-db tool.
func OpenExisting(dataDir string) (*sql.DB, error) {
	file := filepath.Join(dataDir, dbFile)
	if _, err := os.Stat(file); err != nil {
		return nil, err
	}
	return openFile(file)
}

func openFile(file string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+filepath.ToSlash(file)+
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
}

func openReadOnly(file string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+filepath.ToSlash(file)+"?mode=ro&_pragma=busy_timeout(5000)")
}

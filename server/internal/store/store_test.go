package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// A database from before the migrations keeps its rows, gets the new
// columns, and leaves a backup.
func TestOpenMigratesOldDatabase(t *testing.T) {
	dir := t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(dir, "shelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO sites (path, kind, file, folder, visibility, archived, created_at, updated_at)
		VALUES ('notes', 'folder', '', 'f1', 'public', 0, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var path, name, description string
	if err := db.QueryRow(`SELECT path, name, description FROM sites`).Scan(&path, &name, &description); err != nil {
		t.Fatal(err)
	}
	if path != "notes" || name != "notes" || description != "" {
		t.Fatalf("got %q %q %q", path, name, description)
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "shelf.db.bak-*"))
	if len(backups) != 1 {
		t.Fatalf("want 1 backup, got %v", backups)
	}

	// A second start has nothing to migrate, so it makes no new backup.
	db.Close()
	db2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	db2.Close()
	if backups, _ := filepath.Glob(filepath.Join(dir, "shelf.db.bak-*")); len(backups) != 1 {
		t.Fatalf("want 1 backup after restart, got %v", backups)
	}
}

func TestOpenNewDatabaseMakesNoBackup(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`SELECT name, description FROM sites`); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".db" && !isWAL(e.Name()) {
			t.Fatalf("unexpected file %s", e.Name())
		}
	}
}

func isWAL(name string) bool {
	return name == "shelf.db-wal" || name == "shelf.db-shm"
}

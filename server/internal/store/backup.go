package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

// Backups go to DATA_DIR/backups as <kind>-<UTC time>.db. Kinds:
// auto (before a migration; only the newest autoBackupsKept stay), manual,
// before-down, and before-restore. Only auto backups are removed.
const (
	backupDir   = "backups"
	restoreFile = "restore.db"
)

// Backup makes a manual backup and returns its path. The server can run.
func Backup(db *sql.DB, dataDir string) (string, error) {
	return backup(db, dataDir, "manual")
}

func backup(db *sql.DB, dataDir, kind string) (string, error) {
	dir := filepath.Join(dataDir, backupDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	base := filepath.Join(dir, kind+"-"+time.Now().UTC().Format("20060102-150405"))
	path := base + ".db"
	for i := 2; exists(path); i++ {
		path = base + "-" + strconv.Itoa(i) + ".db"
	}
	// VACUUM INTO copies a consistent snapshot, with the WAL.
	if _, err := db.Exec(`VACUUM INTO ?`, path); err != nil {
		return "", err
	}
	if err := check(path); err != nil {
		os.Remove(path)
		return "", fmt.Errorf("backup %s: %w", path, err)
	}
	return path, nil
}

func check(file string) error {
	db, err := openReadOnly(file)
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRow(`PRAGMA quick_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("quick_check: %s", result)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Backups lists the backup files, oldest name first.
func Backups(dataDir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dataDir, backupDir, "*.db"))
	sort.Strings(files)
	return files, err
}

func pruneAuto(dataDir string, keep int) error {
	files, err := filepath.Glob(filepath.Join(dataDir, backupDir, "auto-*.db"))
	if err != nil {
		return err
	}
	sort.Strings(files)
	for len(files) > keep {
		if err := os.Remove(files[0]); err != nil {
			return err
		}
		files = files[1:]
	}
	return nil
}

// StageRestore checks a backup and copies it to DATA_DIR/restore.db. The
// next Open puts it in place of shelf.db. name is a file in DATA_DIR/backups
// or a path. It returns the path of the backup it used.
func StageRestore(dataDir, name string) (string, error) {
	src := name
	if filepath.Base(name) == name {
		src = filepath.Join(dataDir, backupDir, name)
	}
	if _, err := os.Stat(src); err != nil {
		return "", err
	}
	if err := check(src); err != nil {
		return "", err
	}
	db, err := openReadOnly(src)
	if err != nil {
		return "", err
	}
	defer db.Close()
	ms, err := loadMigrations(migrationsFS())
	if err != nil {
		return "", err
	}
	if _, err := makePlan(db, ms); err != nil {
		return "", fmt.Errorf("this server cannot use the backup: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return "", err
	}
	// Copy to a temp name first, so a half copy is never used.
	tmp := filepath.Join(dataDir, restoreFile+".tmp")
	if err := removeIfExists(tmp); err != nil {
		return "", err
	}
	if _, err := db.Exec(`VACUUM INTO ?`, tmp); err != nil {
		return "", err
	}
	dst := filepath.Join(dataDir, restoreFile)
	if err := removeIfExists(dst); err != nil {
		return "", err
	}
	return src, os.Rename(tmp, dst)
}

// RestoreReady reports if a restore waits for the next start.
func RestoreReady(dataDir string) bool {
	return exists(filepath.Join(dataDir, restoreFile))
}

// applyRestore saves the current database as a before-restore backup, then
// puts restore.db in its place. If it stops halfway, the next start
// finishes the job.
func applyRestore(dataDir string) error {
	staged := filepath.Join(dataDir, restoreFile)
	if !exists(staged) {
		return nil
	}
	file := filepath.Join(dataDir, dbFile)
	if exists(file) {
		db, err := openFile(file)
		if err != nil {
			return err
		}
		path, err := backup(db, dataDir, "before-restore")
		db.Close()
		if err != nil {
			return fmt.Errorf("backup failed, nothing changed: %w", err)
		}
		log.Printf("store: saved the current database as %s", path)
		for _, f := range []string{file, file + "-wal", file + "-shm"} {
			if err := removeIfExists(f); err != nil {
				return err
			}
		}
	}
	if err := os.Rename(staged, file); err != nil {
		return err
	}
	log.Printf("store: restored the database from %s", restoreFile)
	return nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

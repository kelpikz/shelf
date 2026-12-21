package store

// Migration rules:
//   - Each step is migrations/NNNN_name.up.sql. Numbers start at 0001 and have
//     no gaps. Every step after 0001 also has NNNN_name.down.sql.
//   - Never change or delete an up file after it is on main. CI checks this,
//     and the server refuses a step whose checksum changed. To fix a step,
//     add a new one. A down file can still be fixed.
//   - schema_migrations has one row for each step that ran.

import (
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

func migrationsFS() fs.FS {
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// legacySteps maps the user_version of a database from before
// schema_migrations to the steps it already has. Version 1 is production.
// Version 0 runs 0001 again; its CREATE TABLE IF NOT EXISTS keeps the rows.
var legacySteps = map[int]int{0: 0, 1: 2}

const autoBackupsKept = 5

type migration struct {
	version  int
	name     string
	up, down string
	checksum string // of up, with LF line ends
}

var migrationName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.(up|down)\.sql$`)

func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	byVersion := map[int]*migration{}
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migrations: bad file name %q", e.Name())
		}
		version, _ := strconv.Atoi(m[1])
		body, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		cur := byVersion[version]
		if cur == nil {
			cur = &migration{version: version, name: m[2]}
			byVersion[version] = cur
		}
		if cur.name != m[2] {
			return nil, fmt.Errorf("migrations: two steps with number %04d", version)
		}
		if m[3] == "up" {
			cur.up = string(body)
		} else {
			cur.down = string(body)
		}
	}
	if len(byVersion) == 0 {
		return nil, errors.New("migrations: no files")
	}
	ms := make([]migration, 0, len(byVersion))
	for v := 1; v <= len(byVersion); v++ {
		m := byVersion[v]
		switch {
		case m == nil:
			return nil, fmt.Errorf("migrations: step %04d is missing", v)
		case m.up == "":
			return nil, fmt.Errorf("migrations: %04d_%s has no up file", v, m.name)
		case v > 1 && m.down == "":
			return nil, fmt.Errorf("migrations: %04d_%s has no down file", v, m.name)
		}
		sum := sha256.Sum256([]byte(strings.ReplaceAll(m.up, "\r\n", "\n")))
		m.checksum = hex.EncodeToString(sum[:])
		ms = append(ms, *m)
	}
	return ms, nil
}

type appliedStep struct {
	version   int
	name      string
	checksum  string
	appliedAt int64
}

type plan struct {
	applied   []appliedStep // rows in schema_migrations
	needTable bool          // schema_migrations does not exist yet
	adopt     int           // steps to mark as done without running them
	pending   []migration
}

type querier interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

// makePlan only reads. It returns an error if the database does not match
// the migration files.
func makePlan(q querier, ms []migration) (plan, error) {
	var p plan
	var has int
	if err := q.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&has); err != nil {
		return p, err
	}
	if has == 0 {
		var version int
		if err := q.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
			return p, err
		}
		done, ok := legacySteps[version]
		if !ok {
			return p, fmt.Errorf("database user_version %d is unknown; restore a backup", version)
		}
		p.needTable, p.adopt, p.pending = true, done, ms[done:]
		return p, nil
	}
	rows, err := q.Query(`SELECT version, name, checksum, applied_at FROM schema_migrations ORDER BY version`)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var a appliedStep
		if err := rows.Scan(&a.version, &a.name, &a.checksum, &a.appliedAt); err != nil {
			return p, err
		}
		p.applied = append(p.applied, a)
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	for i, a := range p.applied {
		switch {
		case a.version != i+1:
			return p, fmt.Errorf("schema_migrations: step %04d is missing", i+1)
		case a.version > len(ms):
			return p, fmt.Errorf("database has step %04d_%s, which this server does not know; the database is newer than the server", a.version, a.name)
		case a.name != ms[i].name:
			return p, fmt.Errorf("database step %04d is %q, but the file is %q", a.version, a.name, ms[i].name)
		case a.checksum != ms[i].checksum:
			return p, fmt.Errorf("migration %04d_%s was changed after it ran; add a new step instead", a.version, a.name)
		}
	}
	p.pending = ms[len(p.applied):]
	return p, nil
}

const createTable = `CREATE TABLE schema_migrations (
	version    INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	checksum   TEXT NOT NULL,
	applied_at INTEGER NOT NULL
)`

// migrate makes a backup (if the database existed) and runs the pending
// steps, each in its own transaction. If the backup fails, nothing changes.
func migrate(db *sql.DB, dataDir string, isNew bool, ms []migration) error {
	p, err := makePlan(db, ms)
	if err != nil {
		return err
	}
	if !p.needTable && len(p.pending) == 0 {
		return nil
	}
	if !isNew {
		path, err := backup(db, dataDir, "auto")
		if err != nil {
			return fmt.Errorf("backup before migration failed, nothing changed: %w", err)
		}
		log.Printf("store: backup %s before migration", path)
	}
	if p.needTable {
		err := inTx(db, func(tx *sql.Tx) error {
			if _, err := tx.Exec(createTable); err != nil {
				return err
			}
			for _, m := range ms[:p.adopt] {
				if err := record(tx, m); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("create schema_migrations: %w", err)
		}
	}
	for _, m := range p.pending {
		err := inTx(db, func(tx *sql.Tx) error {
			if _, err := tx.Exec(m.up); err != nil {
				return err
			}
			return record(tx, m)
		})
		if err != nil {
			return fmt.Errorf("migration %04d_%s: %w", m.version, m.name, err)
		}
		log.Printf("store: ran migration %04d_%s", m.version, m.name)
	}
	if !isNew {
		if err := pruneAuto(dataDir, autoBackupsKept); err != nil {
			log.Printf("store: remove old backups: %v", err)
		}
	}
	return nil
}

func record(tx *sql.Tx, m migration) error {
	_, err := tx.Exec(`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`,
		m.version, m.name, m.checksum, time.Now().Unix())
	return err
}

func inTx(db *sql.DB, f func(*sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Step is one migration, as the shelf-db tool shows it.
type Step struct {
	Version   int
	Name      string
	State     string    // "done", "marked done at next start", or "pending"
	AppliedAt time.Time // zero if not done
}

// Steps shows every migration file and its state in db. It only reads.
func Steps(db *sql.DB) ([]Step, error) {
	ms, err := loadMigrations(migrationsFS())
	if err != nil {
		return nil, err
	}
	p, err := makePlan(db, ms)
	if err != nil {
		return nil, err
	}
	steps := make([]Step, len(ms))
	for i, m := range ms {
		steps[i] = Step{Version: m.version, Name: m.name, State: "pending"}
		if i < len(p.applied) {
			steps[i].State = "done"
			steps[i].AppliedAt = time.Unix(p.applied[i].appliedAt, 0)
		} else if i < p.adopt {
			steps[i].State = "marked done at next start"
		}
	}
	return steps, nil
}

// Down undoes the last step that ran, after a backup. Stop the server first.
// It returns the step and the backup path.
func Down(db *sql.DB, dataDir string) (Step, string, error) {
	ms, err := loadMigrations(migrationsFS())
	if err != nil {
		return Step{}, "", err
	}
	p, err := makePlan(db, ms)
	if err != nil {
		return Step{}, "", err
	}
	if p.needTable {
		return Step{}, "", errors.New("the database has no schema_migrations yet; start the server once first")
	}
	n := len(p.applied)
	if n <= 1 {
		return Step{}, "", errors.New("step 0001 cannot be undone; restore a backup instead")
	}
	m := ms[n-1]
	path, err := backup(db, dataDir, "before-down")
	if err != nil {
		return Step{}, "", fmt.Errorf("backup failed, nothing changed: %w", err)
	}
	err = inTx(db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(m.down); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM schema_migrations WHERE version = ?`, m.version)
		return err
	})
	if err != nil {
		return Step{}, path, fmt.Errorf("undo %04d_%s: %w", m.version, m.name, err)
	}
	return Step{Version: m.version, Name: m.name, State: "pending"}, path, nil
}

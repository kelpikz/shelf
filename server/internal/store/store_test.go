package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	_ "modernc.org/sqlite"
)

// fixture makes shelf.db in a new dir from a frozen testdata file.
func fixture(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	db := rawDB(t, filepath.Join(dir, "shelf.db"))
	defer db.Close()
	if _, err := db.Exec(string(body)); err != nil {
		t.Fatal(err)
	}
	return dir
}

func rawDB(t *testing.T, file string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // Windows cannot delete an open file
	return db
}

func exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func embedded(t *testing.T) []migration {
	t.Helper()
	ms, err := loadMigrations(migrationsFS())
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// tables describes every table and index, without schema_migrations.
func tables(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT type, name, tbl_name FROM sqlite_master
		WHERE name NOT LIKE 'sqlite_%' AND name != 'schema_migrations' ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	var objects [][3]string
	for rows.Next() {
		var o [3]string
		if err := rows.Scan(&o[0], &o[1], &o[2]); err != nil {
			t.Fatal(err)
		}
		objects = append(objects, o)
	}
	rows.Close()
	var b strings.Builder
	for _, o := range objects {
		fmt.Fprintf(&b, "%s %s on %s\n", o[0], o[1], o[2])
		if o[0] != "table" {
			continue
		}
		cols, err := db.Query(`SELECT name, type, "notnull", coalesce(dflt_value, ''), pk FROM pragma_table_info(?)`, o[1])
		if err != nil {
			t.Fatal(err)
		}
		for cols.Next() {
			var name, typ, dflt string
			var notnull, pk int
			if err := cols.Scan(&name, &typ, &notnull, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "  %s %s notnull=%d default=%s pk=%d\n", name, typ, notnull, dflt, pk)
		}
		cols.Close()
	}
	return b.String()
}

// steps lists the schema_migrations rows as "1 base, 2 site_info".
func steps(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT version, name FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v int
		var name string
		if err := rows.Scan(&v, &name); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d %s", v, name))
	}
	return strings.Join(out, ", ")
}

// allSteps is what steps returns after every embedded migration ran.
func allSteps(ms []migration) string {
	var out []string
	for _, m := range ms {
		out = append(out, fmt.Sprintf("%d %s", m.version, m.name))
	}
	return strings.Join(out, ", ")
}

// schemaAfter runs the up files of ms on an empty database.
func schemaAfter(t *testing.T, ms []migration) string {
	t.Helper()
	db := rawDB(t, filepath.Join(t.TempDir(), "x.db"))
	defer db.Close()
	for _, m := range ms {
		exec(t, db, m.up)
	}
	return tables(t, db)
}

func backups(t *testing.T, dir, pattern string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "backups", pattern))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func siteName(t *testing.T, db *sql.DB) string {
	t.Helper()
	var name string
	if err := db.QueryRow(`SELECT name FROM sites WHERE path = 'notes'`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestOpenNewDatabase(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	defer db.Close()
	ms := embedded(t)
	if got := steps(t, db); got != allSteps(ms) {
		t.Fatalf("steps: %s", got)
	}
	if got := backups(t, dir, "*"); len(got) != 0 {
		t.Fatalf("a new database needs no backup, got %v", got)
	}
}

// Production has user_version 1: steps 1 and 2 are marked, none runs again.
func TestOpenAdoptsProductionDatabase(t *testing.T) {
	dir := fixture(t, "v1.sql")
	db := open(t, dir)
	if got := steps(t, db); !strings.HasPrefix(got, "1 base, 2 site_info") {
		t.Fatalf("steps: %s", got)
	}
	if got := siteName(t, db); got != "notes" {
		t.Fatalf("site name %q", got)
	}
	if got := backups(t, dir, "auto-*.db"); len(got) != 1 {
		t.Fatalf("want 1 backup, got %v", got)
	}
	db.Close()

	// A second start has nothing to do, so it makes no new backup.
	open(t, dir).Close()
	if got := backups(t, dir, "auto-*.db"); len(got) != 1 {
		t.Fatalf("want 1 backup after restart, got %v", got)
	}
}

func TestOpenMigratesVersionZeroDatabase(t *testing.T) {
	dir := fixture(t, "v0.sql")
	db := open(t, dir)
	defer db.Close()
	if got := steps(t, db); got != allSteps(embedded(t)) {
		t.Fatalf("steps: %s", got)
	}
	if got := siteName(t, db); got != "notes" {
		t.Fatalf("site name %q", got)
	}
}

func TestUpgradedDatabaseMatchesNewDatabase(t *testing.T) {
	want := schemaAfter(t, embedded(t))
	fresh := open(t, t.TempDir())
	defer fresh.Close()
	if got := tables(t, fresh); got != want {
		t.Fatalf("new database:\n%s\nwant:\n%s", got, want)
	}
	for _, name := range []string{"v0.sql", "v1.sql"} {
		db := open(t, fixture(t, name))
		if got := tables(t, db); got != want {
			t.Errorf("%s upgraded:\n%s\nwant:\n%s", name, got, want)
		}
		db.Close()
	}
}

// snapshot is the tables, the steps, and the backups, to show nothing changed.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	db := rawDB(t, filepath.Join(dir, "shelf.db"))
	defer db.Close()
	s := tables(t, db)
	var has int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'schema_migrations'`).Scan(&has); err != nil {
		t.Fatal(err)
	}
	if has == 1 {
		rows, err := db.Query(`SELECT version, name, checksum FROM schema_migrations ORDER BY version`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var v int
			var name, sum string
			if err := rows.Scan(&v, &name, &sum); err != nil {
				t.Fatal(err)
			}
			s += fmt.Sprintf("row %d %s %s\n", v, name, sum)
		}
		rows.Close()
	}
	return s + fmt.Sprint(backups(t, dir, "*"))
}

func TestOpenRefusesAndChangesNothing(t *testing.T) {
	newDB := func(t *testing.T, change string, args ...any) string {
		dir := t.TempDir()
		db := open(t, dir)
		exec(t, db, change, args...)
		db.Close()
		return dir
	}
	cases := map[string]func(t *testing.T) string{
		"unknown user_version": func(t *testing.T) string {
			dir := fixture(t, "v1.sql")
			db := rawDB(t, filepath.Join(dir, "shelf.db"))
			exec(t, db, `PRAGMA user_version = 2`)
			db.Close()
			return dir
		},
		"database is newer": func(t *testing.T) string {
			return newDB(t, `INSERT INTO schema_migrations VALUES (?, 'future', 'x', 1)`, len(embedded(t))+1)
		},
		"old step was changed": func(t *testing.T) string {
			return newDB(t, `UPDATE schema_migrations SET checksum = 'x' WHERE version = 1`)
		},
		"step has another name": func(t *testing.T) string {
			return newDB(t, `UPDATE schema_migrations SET name = 'other' WHERE version = 2`)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			before := snapshot(t, dir)
			if db, err := Open(dir); err == nil {
				db.Close()
				t.Fatal("want an error")
			}
			if after := snapshot(t, dir); after != before {
				t.Fatalf("changed:\n%s\nwant:\n%s", after, before)
			}
		})
	}
}

func TestOpenStopsWhenBackupFails(t *testing.T) {
	dir := fixture(t, "v1.sql")
	// A file where the backups folder must go.
	if err := os.WriteFile(filepath.Join(dir, "backups"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	if db, err := Open(dir); err == nil {
		db.Close()
		t.Fatal("want an error")
	}
	if after := snapshot(t, dir); after != before {
		t.Fatalf("changed:\n%s\nwant:\n%s", after, before)
	}
}

// Each down file must give back the tables from before its up file.
func TestDownUndoesEachStep(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	ms := embedded(t)
	for n := len(ms); n >= 2; n-- {
		step, backup, err := Down(db, dir)
		if err != nil {
			t.Fatal(err)
		}
		if step.Version != n || backup == "" {
			t.Fatalf("undid %d (backup %q), want %d", step.Version, backup, n)
		}
		if got, want := tables(t, db), schemaAfter(t, ms[:n-1]); got != want {
			t.Fatalf("after down %d:\n%s\nwant:\n%s", n, got, want)
		}
	}
	if _, _, err := Down(db, dir); err == nil {
		t.Fatal("step 1 must not be undone")
	}
	if got := backups(t, dir, "before-down-*.db"); len(got) != len(ms)-1 {
		t.Fatalf("want %d backups, got %v", len(ms)-1, got)
	}
	db.Close()

	// Up again.
	db = open(t, dir)
	defer db.Close()
	if got, want := tables(t, db), schemaAfter(t, ms); got != want {
		t.Fatalf("after up:\n%s\nwant:\n%s", got, want)
	}
	if got := steps(t, db); got != allSteps(ms) {
		t.Fatalf("steps: %s", got)
	}
}

func TestRestore(t *testing.T) {
	dir := fixture(t, "v1.sql")
	db := open(t, dir)
	backup, err := Backup(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `UPDATE sites SET name = 'after backup'`)
	db.Close()

	if _, err := StageRestore(dir, filepath.Base(backup)); err != nil {
		t.Fatal(err)
	}
	db = open(t, dir)
	defer db.Close()
	if got := siteName(t, db); got != "notes" {
		t.Fatalf("site name %q, want the one from the backup", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "restore.db")); !os.IsNotExist(err) {
		t.Fatalf("restore.db must be gone: %v", err)
	}
	saved := backups(t, dir, "before-restore-*.db")
	if len(saved) != 1 {
		t.Fatalf("want 1 before-restore backup, got %v", saved)
	}
	old := rawDB(t, saved[0])
	defer old.Close()
	if got := siteName(t, old); got != "after backup" {
		t.Fatalf("saved database has %q", got)
	}
}

func TestStageRestoreRefusesUnusableBackup(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	exec(t, db, `INSERT INTO schema_migrations VALUES (?, 'future', 'x', 1)`, len(embedded(t))+1)
	db.Close()
	if _, err := StageRestore(t.TempDir(), filepath.Join(dir, "shelf.db")); err == nil {
		t.Fatal("want an error for a database from a newer server")
	}
}

func TestPruneKeepsNewestAutoBackups(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{"manual-20260101-000000.db"}
	for i := 1; i <= 7; i++ {
		names = append(names, fmt.Sprintf("auto-20260101-00000%d.db", i))
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, "backups", n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneAuto(dir, 5); err != nil {
		t.Fatal(err)
	}
	got := backups(t, dir, "*")
	var base []string
	for _, f := range got {
		base = append(base, filepath.Base(f))
	}
	want := "auto-20260101-000003.db auto-20260101-000004.db auto-20260101-000005.db " +
		"auto-20260101-000006.db auto-20260101-000007.db manual-20260101-000000.db"
	if strings.Join(base, " ") != want {
		t.Fatalf("got %v", base)
	}
}

func TestLoadMigrationsRejectsBadSets(t *testing.T) {
	up := &fstest.MapFile{Data: []byte("SELECT 1;")}
	cases := map[string]fstest.MapFS{
		"gap":           {"0001_a.up.sql": up, "0003_c.up.sql": up, "0003_c.down.sql": up},
		"duplicate":     {"0001_a.up.sql": up, "0002_b.up.sql": up, "0002_b.down.sql": up, "0002_c.up.sql": up, "0002_c.down.sql": up},
		"missing down":  {"0001_a.up.sql": up, "0002_b.up.sql": up},
		"down, no up":   {"0001_a.up.sql": up, "0002_b.down.sql": up},
		"bad name":      {"0001_a.up.sql": up, "2_b.up.sql": up},
		"capital name":  {"0001_A.up.sql": up},
		"other file":    {"0001_a.up.sql": up, "notes.txt": up},
		"no migrations": {},
	}
	for name, fsys := range cases {
		if _, err := loadMigrations(fsys); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	ok := fstest.MapFS{"0001_a.up.sql": up, "0002_b.up.sql": up, "0002_b.down.sql": up}
	if _, err := loadMigrations(ok); err != nil {
		t.Fatalf("valid set: %v", err)
	}
}

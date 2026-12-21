// Command shelf-db shows the migrations, and makes, restores, and undoes
// database changes. It needs only DATA_DIR. It never runs a migration; the
// server does that at start.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/kelpikz/shelf/server/internal/config"
	"github.com/kelpikz/shelf/server/internal/store"
)

const usage = `Usage: shelf-db <command>

  status           Show the migrations, the backups, and a waiting restore.
  backup           Make a backup in DATA_DIR/backups. The server can run.
  restore <file>   Get a backup ready. The server uses it at the next start.
                   <file> is a name from "shelf-db status" or a path.
  down --yes       Undo the last migration, after a backup.
                   Stop the server first.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "shelf-db:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	dir, err := config.LoadDataDir()
	if err != nil {
		return err
	}
	switch {
	case args[0] == "status" && len(args) == 1:
		return status(dir)
	case args[0] == "backup" && len(args) == 1:
		db, err := store.OpenExisting(dir)
		if err != nil {
			return err
		}
		defer db.Close()
		path, err := store.Backup(db, dir)
		if err != nil {
			return err
		}
		fmt.Println("Backup:", path)
		return nil
	case args[0] == "restore" && len(args) == 2:
		src, err := store.StageRestore(dir, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("Ready to restore %s.\nRestart the server. It saves the current database as a backup first.\n"+
			"Warning: Sites uploaded or replaced after this backup are lost, with their files.\n"+
			"Upload them again after the restart.\n", src)
		return nil
	case args[0] == "down" && len(args) == 1:
		return down(dir, false)
	case args[0] == "down" && len(args) == 2 && args[1] == "--yes":
		return down(dir, true)
	}
	fmt.Fprint(os.Stderr, usage)
	return fmt.Errorf("unknown command %q", args)
}

func status(dir string) error {
	db, err := store.OpenExisting(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	fmt.Println("Database:", filepath.Join(dir, "shelf.db"))
	steps, err := store.Steps(db)
	if err != nil {
		fmt.Println("Problem:", err)
	}
	for _, s := range steps {
		line := fmt.Sprintf("  %04d %-20s %s", s.Version, s.Name, s.State)
		if !s.AppliedAt.IsZero() {
			line += " " + s.AppliedAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		fmt.Println(line)
	}
	files, err := store.Backups(dir)
	if err != nil {
		return err
	}
	fmt.Printf("Backups (%s):\n", filepath.Join(dir, "backups"))
	if len(files) == 0 {
		fmt.Println("  none")
	}
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			return err
		}
		fmt.Printf("  %-36s %8.1f MB\n", filepath.Base(f), float64(info.Size())/1e6)
	}
	if store.RestoreReady(dir) {
		fmt.Println("A restore is ready. The server uses it at the next start.")
	}
	return nil
}

func down(dir string, yes bool) error {
	db, err := store.OpenExisting(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	if !yes {
		steps, err := store.Steps(db)
		if err != nil {
			return err
		}
		last := ""
		for _, s := range steps {
			if s.State == "done" {
				last = fmt.Sprintf("%04d_%s", s.Version, s.Name)
			}
		}
		fmt.Printf("This undoes %s. Data in what it removes is lost (a backup is made first).\n"+
			"Stop the server, then run: shelf-db down --yes\n", last)
		return nil
	}
	step, backup, err := store.Down(db, dir)
	if err != nil {
		return err
	}
	fmt.Printf("Undid %04d_%s. Backup: %s\n", step.Version, step.Name, backup)
	return nil
}

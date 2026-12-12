package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/ismoilovdevml/hangar/internal/db"
	"github.com/ismoilovdevml/hangar/internal/db/backup"
	"github.com/ismoilovdevml/hangar/internal/version"
)

// dbCmd is `hangar db backup|restore`: a logical backup of the database
// without pg_dump, and its restore into an empty database.
func dbCmd(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "backup" && args[0] != "restore") {
		_, _ = fmt.Fprintln(stderr, "usage: hangar db backup [--config FILE] -o FILE | hangar db restore [--config FILE] FILE")
		return flag.ErrHelp
	}
	action := args[0]
	fs := flag.NewFlagSet("db "+action, flag.ContinueOnError)
	out := fs.String("o", "", "backup: the file to write (- for standard output)")
	cfg, log, err := loadConfig(fs, args[1:], stderr)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := db.Open(ctx, cfg.Database.URL, db.PoolOptions{MaxConns: 4})
	if err != nil {
		return err
	}
	defer pool.Close()

	switch action {
	case "backup":
		if *out == "" || fs.NArg() != 0 {
			return fmt.Errorf("give the file to write with -o (- for standard output)")
		}
		w := stdout
		var f *os.File
		if *out != "-" {
			if f, err = os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err != nil { //nolint:gosec // the operator names the output file
				return err
			}
			w = f
		}
		m, err := backup.Dump(ctx, pool, w, version.Get().Version)
		if f != nil {
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				_ = os.Remove(*out) //nolint:gosec // the file this command created
			}
		}
		if err != nil {
			return err
		}
		var rows int64
		for _, t := range m.Tables {
			rows += t.Rows
		}
		log.Info("database backed up", "file", *out, "tables", len(m.Tables), "rows", rows, "schema_version", m.SchemaVersion)
		return nil
	default:
		if fs.NArg() != 1 {
			return fmt.Errorf("give the backup file to restore")
		}
		f, err := os.Open(fs.Arg(0)) //nolint:gosec // the operator names the backup
		if err != nil {
			return err
		}
		defer f.Close()
		m, err := backup.Restore(ctx, pool, f, func(ctx context.Context, v int64) error {
			mg, err := db.NewMigrator(pool)
			if err != nil {
				return err
			}
			defer func() { _ = mg.Close() }()
			return mg.UpTo(ctx, v, log)
		})
		if err != nil {
			return err
		}
		log.Info("database restored", "file", fs.Arg(0), "tables", len(m.Tables), "schema_version", m.SchemaVersion, "backed_up_at", m.CreatedAt,
			"next", "start the server with --migrate to apply newer migrations")
		return nil
	}
}

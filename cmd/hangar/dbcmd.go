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
	"github.com/ismoilovdevml/hangar/internal/secrets"
	"github.com/ismoilovdevml/hangar/internal/version"
)

// backupKeys are the secret keys a backup is sealed with (the first) and
// opened with (all, for backups made before a key rotation).
func backupKeys(current string, previous []string) ([][]byte, error) {
	var out [][]byte
	for i, s := range append([]string{current}, previous...) {
		if s == "" {
			continue
		}
		k, err := secrets.ParseKey(s)
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("security.secret_key: %w", err)
			}
			return nil, fmt.Errorf("security.previous_secret_keys[%d]: %w", i-1, err)
		}
		out = append(out, k)
	}
	return out, nil
}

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
	encrypt := fs.Bool("encrypt", true, "backup: seal the file with a key derived from security.secret_key")
	allowPlain := fs.Bool("allow-unencrypted", false, "restore: read a backup that is not encrypted although security.secret_key is set")
	cfg, log, err := loadConfig(fs, args[1:], stderr)
	if err != nil {
		return err
	}
	keys, err := backupKeys(cfg.Security.SecretKey, cfg.Security.PreviousSecretKeys)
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
		var sealer io.WriteCloser
		if *encrypt {
			if len(keys) == 0 {
				return fmt.Errorf("--encrypt needs security.secret_key (HANGAR_SECRET_KEY); give --encrypt=false for a plain backup")
			}
			if sealer, err = backup.Encrypt(w, keys[0]); err != nil {
				return err
			}
			w = sealer
		}
		m, err := backup.Dump(ctx, pool, w, version.Get().Version)
		if err == nil && sealer != nil {
			err = sealer.Close()
		}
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
		log.Info("database backed up", "file", *out, "tables", len(m.Tables), "rows", rows, "schema_version", m.SchemaVersion, "encrypted", *encrypt)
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
		archive, err := backup.OpenArchive(f, keys, *allowPlain)
		if err != nil {
			return err
		}
		m, err := backup.Restore(ctx, pool, archive, func(ctx context.Context, v int64) error {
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

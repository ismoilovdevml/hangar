// Package backup writes and restores a logical copy of Hangar's database:
// every table of its schema as COPY text, from one consistent snapshot,
// in a gzip-compressed tar that needs no pg_dump (the server image has
// none).
//
// Layout of the archive:
//
//	MANIFEST.json      schema version, tables in load order, partitions, sequences
//	tables/<name>.copy each table's rows (COPY text format)
//
// A restore needs an empty database of the same Hangar build or a newer
// one: it applies the migrations up to the archive's schema version, empties
// the tables the migrations seeded, and loads the rows in foreign-key order
// with user triggers off (the triggers that maintain counters would count
// rows that already carry their counts), recreates audit partitions and
// sets every sequence where it was. Newer migrations then run as on any
// upgrade.
//
// Blobs are not in the archive: they stay in the blob stores, which are
// content-addressed and kept for storage.gc.grace_period after the last
// reference goes, so a database restored from a backup younger than that
// finds every blob it references.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// FormatVersion is the archive layout written by Dump.
const FormatVersion = 1

const migrationTable = "goose_db_version"

// Manifest describes an archive.
type Manifest struct {
	Format        int         `json:"format"`
	SchemaVersion int64       `json:"schema_version"`
	Hangar        string      `json:"hangar,omitempty"`
	CreatedAt     time.Time   `json:"created_at"`
	Tables        []Table     `json:"tables"`
	Partitions    []Partition `json:"partitions,omitempty"`
	Sequences     []Sequence  `json:"sequences,omitempty"`
}

// Table is one table in load order.
type Table struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Rows    int64    `json:"rows"`
}

// Partition is a partition of a partitioned table, recreated before the
// rows are loaded so they land where they were.
type Partition struct {
	Name   string `json:"name"`
	Parent string `json:"parent"`
	Bound  string `json:"bound"`
}

// Sequence is a sequence's position.
type Sequence struct {
	Name      string `json:"name"`
	LastValue int64  `json:"last_value"`
	IsCalled  bool   `json:"is_called"`
}

// Dump writes the archive of the database behind pool to w, from one
// repeatable-read snapshot, and returns its manifest. hangarVersion is
// recorded for reference.
func Dump(ctx context.Context, pool *pgxpool.Pool, w io.Writer, hangarVersion string) (*Manifest, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	m := &Manifest{Format: FormatVersion, Hangar: hangarVersion, CreatedAt: time.Now().UTC()}
	if err := tx.QueryRow(ctx, `SELECT COALESCE(max(version_id), 0) FROM `+migrationTable+` WHERE is_applied`).Scan(&m.SchemaVersion); err != nil {
		return nil, fmt.Errorf("schema version: %w", err)
	}
	if m.Tables, err = tables(ctx, tx); err != nil {
		return nil, err
	}
	if m.Partitions, err = partitions(ctx, tx); err != nil {
		return nil, err
	}
	if m.Sequences, err = sequences(ctx, tx); err != nil {
		return nil, err
	}

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	// The rows go to temporary files first: a tar entry needs its size up
	// front, and the manifest (written first, so a restore streams) needs
	// the row counts.
	sp, err := newSpool()
	if err != nil {
		return nil, err
	}
	defer sp.close()
	for i := range m.Tables {
		t := &m.Tables[i]
		f, err := sp.create(t.Name)
		if err != nil {
			return nil, err
		}
		q := `COPY (SELECT ` + columnList(t.Columns) + ` FROM ` + ident(t.Name) + `) TO STDOUT`
		tag, err := tx.Conn().PgConn().CopyTo(ctx, f, q)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, fmt.Errorf("copy %s: %w", t.Name, err)
		}
		t.Rows = tag.RowsAffected()
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeEntry(tw, "MANIFEST.json", int64(len(manifest)), strings.NewReader(string(manifest)), m.CreatedAt); err != nil {
		return nil, err
	}
	for _, t := range m.Tables {
		f, size, err := sp.open(t.Name)
		if err != nil {
			return nil, err
		}
		err = writeEntry(tw, "tables/"+t.Name+".copy", size, f, m.CreatedAt)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return m, nil
}

// spool keeps each table's rows in a temporary file until the manifest,
// which needs every table's row count, is written.
type spool struct{ dir string }

func newSpool() (*spool, error) {
	dir, err := os.MkdirTemp("", "hangar-backup-*")
	if err != nil {
		return nil, err
	}
	return &spool{dir: dir}, nil
}

func (s *spool) path(table string) string { return filepath.Join(s.dir, table+".copy") }

// create opens a new file for a table's rows.
func (s *spool) create(table string) (*os.File, error) {
	return os.OpenFile(s.path(table), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

func (s *spool) open(table string) (*os.File, int64, error) {
	f, err := os.Open(s.path(table))
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

func (s *spool) close() { _ = os.RemoveAll(s.dir) }

func writeEntry(tw *tar.Writer, name string, size int64, r io.Reader, at time.Time) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size, ModTime: at, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := io.Copy(tw, r)
	return err
}

// tables lists the schema's tables (partitioned parents, not their
// partitions) with their stored columns, parents before the tables whose
// foreign keys reference them.
func tables(ctx context.Context, tx pgx.Tx) ([]Table, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.relname, array_agg(a.attname ORDER BY a.attnum)
		FROM pg_class c
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = ''
		WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		  AND c.relname <> $1
		GROUP BY c.relname ORDER BY c.relname`, migrationTable)
	if err != nil {
		return nil, err
	}
	byName := map[string]Table{}
	var names []string
	for rows.Next() {
		var t Table
		if err := rows.Scan(&t.Name, &t.Columns); err != nil {
			rows.Close()
			return nil, err
		}
		byName[t.Name] = t
		names = append(names, t.Name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	deps, err := foreignKeys(ctx, tx)
	if err != nil {
		return nil, err
	}
	order, err := topological(names, deps)
	if err != nil {
		return nil, err
	}
	out := make([]Table, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out, nil
}

// foreignKeys maps each table to the other tables its foreign keys reference.
func foreignKeys(ctx context.Context, tx pgx.Tx) (map[string][]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT
		       COALESCE(pc.relname, c.relname), COALESCE(pr.relname, r.relname)
		FROM pg_constraint k
		JOIN pg_class c ON c.oid = k.conrelid
		JOIN pg_class r ON r.oid = k.confrelid
		LEFT JOIN pg_inherits ic ON ic.inhrelid = c.oid
		LEFT JOIN pg_class pc ON pc.oid = ic.inhparent
		LEFT JOIN pg_inherits ir ON ir.inhrelid = r.oid
		LEFT JOIN pg_class pr ON pr.oid = ir.inhparent
		WHERE k.contype = 'f' AND c.relnamespace = current_schema()::regnamespace`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			return nil, err
		}
		if from != to {
			out[from] = append(out[from], to)
		}
	}
	return out, rows.Err()
}

// topological orders names so every table comes after those it references.
func topological(names []string, deps map[string][]string) ([]string, error) {
	const (
		unseen = iota
		visiting
		done
	)
	state := map[string]int{}
	var out []string
	var visit func(n string, path []string) error
	visit = func(n string, path []string) error {
		switch state[n] {
		case done:
			return nil
		case visiting:
			return fmt.Errorf("foreign keys form a cycle: %s", strings.Join(append(path, n), " -> "))
		}
		state[n] = visiting
		ds := slices.Clone(deps[n])
		slices.Sort(ds)
		for _, d := range ds {
			if slices.Contains(names, d) {
				if err := visit(d, append(path, n)); err != nil {
					return err
				}
			}
		}
		state[n] = done
		out = append(out, n)
		return nil
	}
	for _, n := range names {
		if err := visit(n, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func partitions(ctx context.Context, tx pgx.Tx) ([]Partition, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.relname, p.relname, pg_get_expr(c.relpartbound, c.oid)
		FROM pg_class c
		JOIN pg_inherits i ON i.inhrelid = c.oid
		JOIN pg_class p ON p.oid = i.inhparent
		WHERE c.relispartition AND c.relkind IN ('r', 'p') AND c.relnamespace = current_schema()::regnamespace
		ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Partition
	for rows.Next() {
		var p Partition
		if err := rows.Scan(&p.Name, &p.Parent, &p.Bound); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func sequences(ctx context.Context, tx pgx.Tx) ([]Sequence, error) {
	rows, err := tx.Query(ctx, `
		SELECT sequencename, COALESCE(last_value, 1), last_value IS NOT NULL
		FROM pg_sequences WHERE schemaname = current_schema() ORDER BY sequencename`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sequence
	for rows.Next() {
		var s Sequence
		if err := rows.Scan(&s.Name, &s.LastValue, &s.IsCalled); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Migrate brings an empty schema to a version: db.Migrator.UpTo.
type Migrate func(ctx context.Context, version int64) error

// ErrNotEmpty is returned when the target database already holds data.
var ErrNotEmpty = errors.New("the database is not empty: restore into a new database")

// Restore loads an archive read from r into the database behind pool,
// which must have no applied migrations: migrate brings it to the
// archive's schema version first. It returns the archive's manifest.
func Restore(ctx context.Context, pool *pgxpool.Pool, r io.Reader, migrate Migrate) (*Manifest, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("not a Hangar database backup: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	hdr, err := tr.Next()
	if err != nil || hdr.Name != "MANIFEST.json" {
		return nil, fmt.Errorf("not a Hangar database backup: no MANIFEST.json first")
	}
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(tr, 64<<20)).Decode(&m); err != nil {
		return nil, fmt.Errorf("MANIFEST.json: %w", err)
	}
	if m.Format != FormatVersion {
		return nil, fmt.Errorf("backup format %d: this build reads format %d", m.Format, FormatVersion)
	}

	var applied bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL AND EXISTS (SELECT 1 FROM `+migrationTable+` WHERE version_id > 0 AND is_applied)`,
		migrationTable).Scan(&applied); err != nil {
		// The migration table does not exist: an empty database.
		applied = false
	}
	if applied {
		return nil, ErrNotEmpty
	}
	if err := migrate(ctx, m.SchemaVersion); err != nil {
		return nil, fmt.Errorf("migrate to schema version %d: %w", m.SchemaVersion, err)
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, p := range m.Partitions {
		if !partitionBound.MatchString(p.Bound) {
			return nil, fmt.Errorf("partition %s: bound %q is not a range of literals", p.Name, p.Bound)
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+ident(p.Name)+` PARTITION OF `+ident(p.Parent)+` `+p.Bound); err != nil {
			return nil, fmt.Errorf("partition %s: %w", p.Name, err)
		}
	}
	all := make([]string, 0, len(m.Tables))
	for _, t := range m.Tables {
		all = append(all, ident(t.Name))
	}
	// User triggers stay off while the rows go in: the counters they keep
	// are in the rows already. Foreign keys are checked as usual.
	for _, t := range m.Tables {
		if _, err := tx.Exec(ctx, `ALTER TABLE `+ident(t.Name)+` DISABLE TRIGGER USER`); err != nil {
			return nil, fmt.Errorf("disable triggers of %s: %w", t.Name, err)
		}
	}
	if len(all) > 0 {
		if _, err := tx.Exec(ctx, `TRUNCATE `+strings.Join(all, ", ")+` CASCADE`); err != nil {
			return nil, fmt.Errorf("empty the seeded tables: %w", err)
		}
	}
	want := map[string]Table{}
	for _, t := range m.Tables {
		want["tables/"+t.Name+".copy"] = t
	}
	loaded := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the backup: %w", err)
		}
		t, ok := want[hdr.Name]
		if !ok {
			return nil, fmt.Errorf("unexpected entry %s in the backup", hdr.Name)
		}
		tag, err := tx.Conn().PgConn().CopyFrom(ctx, tr, `COPY `+ident(t.Name)+` (`+columnList(t.Columns)+`) FROM STDIN`)
		if err != nil {
			return nil, fmt.Errorf("load %s: %w", t.Name, err)
		}
		if tag.RowsAffected() != t.Rows {
			return nil, fmt.Errorf("load %s: %d rows, the manifest lists %d", t.Name, tag.RowsAffected(), t.Rows)
		}
		loaded++
	}
	if loaded != len(m.Tables) {
		return nil, fmt.Errorf("the backup holds %d of its %d tables: truncated", loaded, len(m.Tables))
	}
	for _, t := range m.Tables {
		if _, err := tx.Exec(ctx, `ALTER TABLE `+ident(t.Name)+` ENABLE TRIGGER USER`); err != nil {
			return nil, fmt.Errorf("enable triggers of %s: %w", t.Name, err)
		}
	}
	for _, s := range m.Sequences {
		if _, err := tx.Exec(ctx, `SELECT setval($1::regclass, $2, $3)`, ident(s.Name), s.LastValue, s.IsCalled); err != nil {
			return nil, fmt.Errorf("sequence %s: %w", s.Name, err)
		}
	}
	return &m, tx.Commit(ctx)
}

// partitionBound is what pg_get_expr writes for the bound of a range
// partition (Hangar partitions audit_events by month) or a default one.
// The bound goes into DDL as text, so a manifest that says anything else
// is refused rather than run.
var partitionBound = regexp.MustCompile(`^(DEFAULT|FOR VALUES FROM \((MINVALUE|'[0-9A-Za-z :.+\-]*')\) TO \((MAXVALUE|'[0-9A-Za-z :.+\-]*')\))$`)

func ident(name string) string { return pgx.Identifier{name}.Sanitize() }

func columnList(cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = ident(c)
	}
	return strings.Join(q, ", ")
}

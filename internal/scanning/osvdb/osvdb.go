// Package osvdb is an offline OSV advisory database: OSV's per-ecosystem
// exports (https://osv-vulnerabilities.storage.googleapis.com/{ecosystem}/all.zip)
// imported into PostgreSQL, and the scanner's advisory lookups
// (QueryBatch, Vuln) answered from them, for servers that cannot reach
// api.osv.dev (scanning.osv.source: offline).
//
// Matching follows the OSV schema: an advisory affects a query when one of
// its affected entries names the query's ecosystem and package (names
// normalized as the OSV API compares them) and lists the version or
// includes it in an ECOSYSTEM or SEMVER range. Withdrawn advisories never
// match.
package osvdb

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/scanning/osv"
)

// Source names the offline database in the scanning status.
const Source = "offline OSV database"

// DefaultExportURL is where OSV publishes its exports, one directory per
// ecosystem, each with all.zip.
const DefaultExportURL = "https://osv-vulnerabilities.storage.googleapis.com/"

const (
	// maxEntryBytes bounds one advisory file in an export.
	maxEntryBytes = 32 << 20
	// maxEntries bounds the advisories of one export (Debian's is the
	// largest, with some hundred thousand).
	maxEntries = 2_000_000
)

// datasetRE is a dataset name: an OSV ecosystem as its export directory
// names it ("PyPI", "crates.io", "Rocky Linux", "Debian").
var datasetRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._:-]{0,63}$`)

// ValidDataset reports whether name can name a dataset.
func ValidDataset(name string) bool { return datasetRE.MatchString(name) }

// Store holds the imported advisories.
type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// New returns the store on pool.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool, now: time.Now} }

// Dataset describes one imported export.
type Dataset struct {
	Name       string     `json:"name"`
	ImportedAt time.Time  `json:"imported_at"`
	ImportedBy string     `json:"imported_by"`
	SHA256     string     `json:"sha256"`
	Vulns      int        `json:"vulns"`
	Packages   int        `json:"packages"`
	Newest     *time.Time `json:"newest,omitempty"`
}

// Datasets lists the imported exports by name.
func (s *Store) Datasets(ctx context.Context) ([]Dataset, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, imported_at, imported_by, sha256, vulns, packages, newest FROM osv_datasets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Dataset, error) {
		var d Dataset
		err := r.Scan(&d.Name, &d.ImportedAt, &d.ImportedBy, &d.SHA256, &d.Vulns, &d.Packages, &d.Newest)
		return d, err
	})
}

// advisory is one parsed export entry.
type advisory struct {
	id       string
	modified *time.Time
	data     []byte
	packages map[[2]string]bool // ecosystem, normalized name
}

func parseAdvisory(data []byte) (advisory, error) {
	var v osv.Vuln
	if err := json.Unmarshal(data, &v); err != nil {
		return advisory{}, err
	}
	if v.ID == "" {
		return advisory{}, errors.New("no id")
	}
	a := advisory{id: v.ID, data: data, packages: map[[2]string]bool{}}
	if t, err := time.Parse(time.RFC3339, v.Modified); err == nil {
		a.modified = &t
	}
	for _, af := range v.Affected {
		if af.Package.Ecosystem == "" || af.Package.Name == "" {
			continue
		}
		a.packages[[2]string{af.Package.Ecosystem, osv.NormalizeName(af.Package.Ecosystem, af.Package.Name)}] = true
	}
	return a, nil
}

// ImportResult reports an import.
type ImportResult struct {
	Dataset
	Replaced bool `json:"replaced"`
}

// Import replaces dataset with the advisories of an OSV export (a zip of
// one JSON file per advisory), in one transaction: scans see the old or the
// new dataset, never a mix. size is the zip's length; r must be readable
// at any offset (a spooled file).
func (s *Store) Import(ctx context.Context, dataset string, r io.ReaderAt, size int64, by string) (*ImportResult, error) {
	if !ValidDataset(dataset) {
		return nil, fmt.Errorf("dataset %q: name an OSV ecosystem such as PyPI, npm or Debian: %w", dataset, core.ErrInvalid)
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, io.NewSectionReader(r, 0, size)); err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("not an OSV export (zip): %w: %w", err, core.ErrInvalid)
	}
	if len(zr.File) > maxEntries {
		return nil, fmt.Errorf("the export holds %d files, more than %d: %w", len(zr.File), maxEntries, core.ErrInvalid)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE osv_import_vulns (id text, modified timestamptz, data jsonb) ON COMMIT DROP`); err != nil {
		return nil, err
	}

	// Stream the advisories into the temporary table, keeping only the
	// package keys in memory.
	type pkgRow struct{ eco, name, id string }
	var (
		pkgs    []pkgRow
		newest  *time.Time
		files   = zr.File
		i       int
		readErr error
	)
	next := func() ([]any, error) {
		for ; i < len(files); i++ {
			f := files[i]
			if f.FileInfo().IsDir() || path.Ext(f.Name) != ".json" {
				continue
			}
			if f.UncompressedSize64 > maxEntryBytes {
				return nil, fmt.Errorf("%s: %d bytes, more than %d: %w", f.Name, f.UncompressedSize64, maxEntryBytes, core.ErrInvalid)
			}
			rc, err := f.Open()
			if err != nil {
				return nil, fmt.Errorf("%s: %w: %w", f.Name, err, core.ErrInvalid)
			}
			data, err := io.ReadAll(archive.Limit(rc, maxEntryBytes, f.Name))
			_ = rc.Close()
			if err != nil {
				return nil, fmt.Errorf("%s: %w: %w", f.Name, err, core.ErrInvalid)
			}
			a, err := parseAdvisory(data)
			if err != nil {
				return nil, fmt.Errorf("%s is no OSV advisory: %w: %w", f.Name, err, core.ErrInvalid)
			}
			for k := range a.packages {
				pkgs = append(pkgs, pkgRow{k[0], k[1], a.id})
			}
			if a.modified != nil && (newest == nil || a.modified.After(*newest)) {
				newest = a.modified
			}
			i++
			return []any{a.id, a.modified, string(a.data)}, nil
		}
		return nil, nil
	}
	n := 0
	src := pgx.CopyFromFunc(func() ([]any, error) {
		row, err := next()
		if err != nil {
			readErr = err
			return nil, err
		}
		if row != nil {
			n++
		}
		return row, nil
	})
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"osv_import_vulns"}, []string{"id", "modified", "data"}, src); err != nil {
		if readErr != nil {
			return nil, readErr
		}
		return nil, fmt.Errorf("load the export: %w", err)
	}
	if n == 0 {
		return nil, fmt.Errorf("the export holds no advisories (*.json): %w", core.ErrInvalid)
	}

	// The newest copy of an advisory wins; an advisory listed twice in one
	// export keeps one row.
	if _, err := tx.Exec(ctx, `INSERT INTO osv_vulns (id, modified, data)
		SELECT DISTINCT ON (id) id, modified, data FROM osv_import_vulns ORDER BY id, modified DESC NULLS LAST
		ON CONFLICT (id) DO UPDATE SET modified = EXCLUDED.modified, data = EXCLUDED.data
		WHERE osv_vulns.modified IS NULL OR EXCLUDED.modified IS NULL OR EXCLUDED.modified >= osv_vulns.modified`); err != nil {
		return nil, fmt.Errorf("store the advisories: %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM osv_affected WHERE dataset = $1`, dataset)
	if err != nil {
		return nil, err
	}
	replaced := tag.RowsAffected() > 0
	seen := map[pkgRow]bool{}
	rows := make([][]any, 0, len(pkgs))
	names := map[[2]string]bool{}
	for _, p := range pkgs {
		if seen[p] {
			continue
		}
		seen[p] = true
		names[[2]string{p.eco, p.name}] = true
		rows = append(rows, []any{dataset, p.eco, p.name, p.id})
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"osv_affected"}, []string{"dataset", "ecosystem", "name", "vuln_id"}, pgx.CopyFromRows(rows)); err != nil {
		return nil, fmt.Errorf("store the affected packages: %w", err)
	}
	// Advisories no dataset names any more go.
	if _, err := tx.Exec(ctx, `DELETE FROM osv_vulns v WHERE NOT EXISTS (SELECT 1 FROM osv_affected a WHERE a.vuln_id = v.id)`); err != nil {
		return nil, err
	}
	d := Dataset{Name: dataset, ImportedAt: s.now().UTC(), ImportedBy: by, SHA256: hex.EncodeToString(sum.Sum(nil)),
		Vulns: n, Packages: len(names), Newest: newest}
	if _, err := tx.Exec(ctx, `INSERT INTO osv_datasets (name, imported_at, imported_by, sha256, vulns, packages, newest)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (name) DO UPDATE SET imported_at = EXCLUDED.imported_at, imported_by = EXCLUDED.imported_by,
			sha256 = EXCLUDED.sha256, vulns = EXCLUDED.vulns, packages = EXCLUDED.packages, newest = EXCLUDED.newest`,
		d.Name, d.ImportedAt, d.ImportedBy, d.SHA256, d.Vulns, d.Packages, d.Newest); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &ImportResult{Dataset: d, Replaced: replaced}, nil
}

// Delete removes a dataset and the advisories only it named.
func (s *Store) Delete(ctx context.Context, dataset string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `DELETE FROM osv_datasets WHERE name = $1`, dataset)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("dataset %q: %w", dataset, core.ErrNotFound)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM osv_affected WHERE dataset = $1`, dataset); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM osv_vulns v WHERE NOT EXISTS (SELECT 1 FROM osv_affected a WHERE a.vuln_id = v.id)`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// QueryBatch implements the scanner's advisory lookup: the advisories that
// affect each query's package version, in query order.
func (s *Store) QueryBatch(ctx context.Context, queries []osv.Query) ([][]osv.VulnRef, error) {
	out := make([][]osv.VulnRef, len(queries))
	if len(queries) == 0 {
		return out, nil
	}
	ecos, names := make([]string, 0, len(queries)), make([]string, 0, len(queries))
	keyOf := func(q osv.Query) [2]string {
		return [2]string{q.Package.Ecosystem, osv.NormalizeName(q.Package.Ecosystem, q.Package.Name)}
	}
	seen := map[[2]string]bool{}
	for _, q := range queries {
		k := keyOf(q)
		if !seen[k] {
			seen[k] = true
			ecos, names = append(ecos, k[0]), append(names, k[1])
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT a.ecosystem, a.name, v.id, v.data
		FROM osv_affected a JOIN osv_vulns v ON v.id = a.vuln_id
		JOIN unnest($1::text[], $2::text[]) AS q(ecosystem, name) ON q.ecosystem = a.ecosystem AND q.name = a.name`, ecos, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byKey := map[[2]string][]*osv.Vuln{}
	parsed := map[string]*osv.Vuln{}
	for rows.Next() {
		var eco, name, id string
		var data []byte
		if err := rows.Scan(&eco, &name, &id, &data); err != nil {
			return nil, err
		}
		v, ok := parsed[id]
		if !ok {
			v = &osv.Vuln{}
			if err := json.Unmarshal(data, v); err != nil {
				return nil, fmt.Errorf("advisory %s: %w", id, err)
			}
			parsed[id] = v
		}
		byKey[[2]string{eco, name}] = append(byKey[[2]string{eco, name}], v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, q := range queries {
		k := keyOf(q)
		for _, v := range byKey[k] {
			if v.Withdrawn != "" {
				continue
			}
			for _, af := range v.Affected {
				if af.Package.Ecosystem == k[0] && osv.NormalizeName(k[0], af.Package.Name) == k[1] && af.Includes(k[0], q.Version) {
					out[i] = append(out[i], osv.VulnRef{ID: v.ID, Modified: v.Modified})
					break
				}
			}
		}
	}
	return out, nil
}

// Vuln implements the scanner's advisory lookup by id.
func (s *Store) Vuln(ctx context.Context, id string) (*osv.Vuln, error) {
	var data []byte
	err := s.pool.QueryRow(ctx, `SELECT data FROM osv_vulns WHERE id = $1`, id).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("advisory %s: %w", id, core.ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	var v osv.Vuln
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("advisory %s: %w", id, err)
	}
	return &v, nil
}

// ExportURL is the URL of an ecosystem's export under base.
func ExportURL(base, ecosystem string) string {
	return strings.TrimSuffix(base, "/") + "/" + strings.ReplaceAll(ecosystem, " ", "%20") + "/all.zip"
}

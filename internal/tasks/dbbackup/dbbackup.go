// Package dbbackup is the "db_backup" task: a scheduled backup of Hangar's
// database (internal/db/backup) stored as a file of a raw hosted
// repository, so it lives on that repository's blob store (an S3 bucket in
// another region, say), is downloaded with the repository's access rules
// and keeps the newest copies only.
//
// Credentials in the database are sealed with security.secret_key and
// passwords and tokens are stored as hashes, so a backup holds no secret in
// clear; restoring one needs the same secret_key to unseal them.
package dbbackup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/db/backup"
	"github.com/ismoilovdevml/hangar/internal/tasks"
)

// TaskType is the task type of a database backup.
const TaskType = "db_backup"

// Dir is the directory of the backups in the repository.
const Dir = "hangar-db"

const (
	defaultKeep = 7
	maxKeep     = 1000
)

// Config of a backup task.
type Config struct {
	// Repository is the raw hosted repository the backups are stored in.
	Repository string `json:"repository"`
	// Keep is how many backups are kept; older ones are deleted after a
	// successful run. 0 means the default, 7.
	Keep int `json:"keep,omitempty"`
	// Encrypt seals the backup with a key derived from security.secret_key
	// (default true); false stores it as a plain gzip tar.
	Encrypt *bool `json:"encrypt,omitempty"`
}

// Encrypted reports whether backups of c are encrypted.
func (c Config) Encrypted() bool { return c.Encrypt == nil || *c.Encrypt }

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// Parse decodes and checks a config, applying the default keep.
func Parse(raw json.RawMessage) (Config, error) {
	var c Config
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &c); err != nil {
			return c, fmt.Errorf("task config: %w", core.ErrInvalid)
		}
	}
	if !nameRE.MatchString(c.Repository) {
		return c, fmt.Errorf("repository: name the raw hosted repository to store the backups in: %w", core.ErrInvalid)
	}
	if c.Keep < 0 || c.Keep > maxKeep {
		return c, fmt.Errorf("keep: 1 to %d backups: %w", maxKeep, core.ErrInvalid)
	}
	if c.Keep == 0 {
		c.Keep = defaultKeep
	}
	return c, nil
}

// Backup runs backups.
type Backup struct {
	pool    *pgxpool.Pool
	repos   core.RepositoryService
	comps   core.ComponentService
	blobs   core.BlobStores
	authz   core.AuthZ
	version string
	secret  []byte
	log     *slog.Logger
}

// New returns the backup runner. authz may be nil (tests). secret is
// security.secret_key, which encrypted backups are sealed with (nil: none,
// and only unencrypted backups can be made).
func New(pool *pgxpool.Pool, repos core.RepositoryService, comps core.ComponentService, blobs core.BlobStores, authz core.AuthZ, version string, secret []byte, log *slog.Logger) *Backup {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Backup{pool: pool, repos: repos, comps: comps, blobs: blobs, authz: authz, version: version, secret: secret, log: log}
}

// Executor is the tasks.Executor of TaskType.
func (b *Backup) Executor() tasks.Executor { return executor{b} }

type executor struct{ b *Backup }

var _ tasks.ConfigHooks = executor{}

func (executor) Validate(raw json.RawMessage) error {
	_, err := Parse(raw)
	return err
}

func (e executor) PrepareConfig(ctx context.Context, _ string, raw, _ json.RawMessage) (json.RawMessage, error) {
	c, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	if err := e.b.Authorize(ctx, c); err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

func (e executor) AuthorizeRun(ctx context.Context, raw json.RawMessage) error {
	c, err := Parse(raw)
	if err != nil {
		return err
	}
	return e.b.Authorize(ctx, c)
}

func (executor) RedactConfig(raw json.RawMessage) json.RawMessage { return raw }

// Authorize checks that the caller may copy the whole database (it holds
// every account and setting: users and settings administration) into the
// repository (write and delete, for the old backups).
func (b *Backup) Authorize(ctx context.Context, c Config) error {
	if b.authz == nil {
		return nil
	}
	p := core.PrincipalFrom(ctx)
	for _, sys := range []string{core.SystemUsers, core.SystemSettings} {
		if err := b.authz.Authorize(ctx, p, core.ActionAdmin, core.SystemResource(sys)); err != nil {
			return err
		}
	}
	for _, a := range []core.Action{core.ActionWrite, core.ActionDelete} {
		if err := b.authz.Authorize(ctx, p, a, core.RepoResource(c.Repository)); err != nil {
			return err
		}
	}
	return nil
}

// Result is a run's summary (TaskRun.result).
type Result struct {
	Path          string   `json:"path"`
	Bytes         int64    `json:"bytes"`
	Tables        int      `json:"tables"`
	Rows          int64    `json:"rows"`
	SchemaVersion int64    `json:"schema_version"`
	Encrypted     bool     `json:"encrypted"`
	Deleted       []string `json:"deleted,omitempty"`
}

func (e executor) Execute(ctx context.Context, x *tasks.Exec) error {
	c, err := Parse(x.Task.Config)
	if err != nil {
		return err
	}
	res, err := e.b.Run(ctx, c, x.Progress)
	if res != nil {
		x.SetResult(res)
		x.Logf("Stored %s (%d bytes, %d tables, %d rows, schema version %d)", res.Path, res.Bytes, res.Tables, res.Rows, res.SchemaVersion)
		if len(res.Deleted) > 0 {
			x.Logf("Deleted older backups: %s", strings.Join(res.Deleted, ", "))
		}
	}
	return err
}

// Run writes one backup into c.Repository and deletes the ones beyond c.Keep.
func (b *Backup) Run(ctx context.Context, c Config, progress func(float64, string)) (*Result, error) {
	if progress == nil {
		progress = func(float64, string) {}
	}
	repo, err := b.repos.Get(ctx, c.Repository)
	if err != nil {
		return nil, fmt.Errorf("repository %s: %w", c.Repository, err)
	}
	if repo.Format != "raw" || repo.Type != core.RepoHosted {
		return nil, fmt.Errorf("repository %s is a %s %s repository; backups go to a raw hosted one: %w", repo.Name, repo.Format, repo.Type, core.ErrInvalid)
	}
	if repo.Config.AnonymousRead {
		return nil, fmt.Errorf("repository %s can be read anonymously; backups hold every user and token: %w", repo.Name, core.ErrInvalid)
	}
	if c.Encrypted() && len(b.secret) == 0 {
		return nil, fmt.Errorf("encrypted backups need security.secret_key; set it, or encrypt: false: %w", core.ErrInvalid)
	}
	tmp, err := os.CreateTemp("", "hangar-db-*.tar.gz")
	if err != nil {
		return nil, err
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	progress(0.05, "Reading the database")
	var w io.Writer = tmp
	var sealer io.WriteCloser
	if c.Encrypted() {
		if sealer, err = backup.Encrypt(tmp, b.secret); err != nil {
			return nil, err
		}
		w = sealer
	}
	m, err := backup.Dump(ctx, b.pool, w, b.version)
	if err == nil && sealer != nil {
		err = sealer.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("dump: %w", err)
	}
	res := &Result{Tables: len(m.Tables), SchemaVersion: m.SchemaVersion, Encrypted: c.Encrypted()}
	for _, t := range m.Tables {
		res.Rows += t.Rows
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	progress(0.6, fmt.Sprintf("Storing the backup of %d tables in %s", len(m.Tables), repo.Name))
	bs, err := b.blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	d, n, err := bs.Put(ctx, tmp)
	if err != nil {
		return nil, fmt.Errorf("store the backup: %w", err)
	}
	name := "hangar-db-" + m.CreatedAt.UTC().Format("20060102T150405Z") + ".tar.gz"
	ct := "application/gzip"
	if c.Encrypted() {
		name += ".enc"
		ct = "application/octet-stream"
	}
	res.Path, res.Bytes = Dir+"/"+name, n
	if _, _, err := b.comps.Publish(ctx, repo, core.PublishRequest{
		Component: &core.Component{Namespace: Dir, Name: name, Attributes: map[string]any{
			"schema_version": m.SchemaVersion, "tables": len(m.Tables), "rows": res.Rows, "hangar": b.version, "encrypted": c.Encrypted()}},
		Assets: []*core.Asset{{Path: res.Path, Kind: core.AssetContent, BlobDigest: d, Size: n,
			ContentType: ct, Checksums: map[string]string{"sha256": d.Hex()}}},
	}); err != nil {
		return res, fmt.Errorf("publish %s: %w", res.Path, err)
	}
	progress(0.9, "Deleting backups beyond the newest "+fmt.Sprint(c.Keep))
	res.Deleted, err = b.prune(ctx, repo, c.Keep)
	return res, err
}

// prune deletes the backups of repo beyond the newest keep (their names
// sort by time).
func (b *Backup) prune(ctx context.Context, repo *core.Repository, keep int) ([]string, error) {
	var paths []string
	q := core.AssetQuery{RepositoryID: repo.ID, PathPrefix: Dir + "/", Limit: core.MaxPageSize}
	for {
		page, err := b.comps.ListAssets(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, a := range page.Items {
			if strings.HasPrefix(a.Path, Dir+"/hangar-db-") && (strings.HasSuffix(a.Path, ".tar.gz") || strings.HasSuffix(a.Path, ".tar.gz.enc")) {
				paths = append(paths, a.Path)
			}
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	slices.Sort(paths)
	if len(paths) <= keep {
		return nil, nil
	}
	old := paths[:len(paths)-keep]
	for _, p := range old {
		if err := b.comps.DeleteAsset(ctx, repo, p); err != nil {
			return nil, fmt.Errorf("delete %s: %w", p, err)
		}
	}
	return old, nil
}

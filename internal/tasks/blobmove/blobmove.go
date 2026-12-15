// Package blobmove moves repositories to another blob store while they stay
// in use: the "blob_store_move" task behind POST /blob-stores/{name}/move-repositories.
//
// For each repository the run copies every blob its assets reference from
// the current store into the target (the bytes, then a blobs row without
// references, as an upload would leave it, so blob GC reclaims the copy if
// the move never completes), then calls repository.Service.MoveBlobStore.
// That switches the repository in one transaction, after checking under
// lock that the target has every blob; content published during the copy
// is copied and the switch tried again. Reads keep working throughout:
// before the switch from the old store, after it from the new one. The old
// store's copies lose their references and blob GC frees them after its
// grace period.
//
// A run is resumable: a repository already in the target is skipped, and a
// blob the target already holds is not copied again.
package blobmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/service/repository"
	"github.com/ismoilovdevml/hangar/internal/tasks"
)

// TaskType is the task type of a move.
const TaskType = "blob_store_move"

// Limits.
const (
	maxRepositories = 1000
	page            = 500
	// switchAttempts bounds the copy-and-switch rounds of one repository
	// that keeps receiving new content.
	switchAttempts = 10
)

// Config of a move task: the target store and the repositories to move.
type Config struct {
	Store        string   `json:"store"`
	Repositories []string `json:"repositories"`
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// Parse decodes and checks a config.
func Parse(raw json.RawMessage) (Config, error) {
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("task config: %w", core.ErrInvalid)
	}
	if c.Store == "" {
		return c, fmt.Errorf("store: name the blob store to move to: %w", core.ErrInvalid)
	}
	if len(c.Repositories) == 0 || len(c.Repositories) > maxRepositories {
		return c, fmt.Errorf("repositories: give 1 to %d: %w", maxRepositories, core.ErrInvalid)
	}
	for _, r := range c.Repositories {
		if !nameRE.MatchString(r) {
			return c, fmt.Errorf("repository %q: not a repository name: %w", r, core.ErrInvalid)
		}
	}
	slices.Sort(c.Repositories)
	c.Repositories = slices.Compact(c.Repositories)
	return c, nil
}

// TaskName is the name of the move task of store: one per target store.
func TaskName(store string) string {
	n := "move-to-" + store
	if len(n) > 63 {
		n = n[:63]
	}
	return strings.TrimRight(n, "-")
}

// Repos is what the mover needs of the repository service.
type Repos interface {
	Get(ctx context.Context, name string) (*core.Repository, error)
	RepositoryBlobs(ctx context.Context, id string, after core.Digest, limit int) ([]repository.BlobRef, error)
	MoveBlobStore(ctx context.Context, name, target string) error
}

// Mover runs moves.
type Mover struct {
	pool   *pgxpool.Pool
	repos  Repos
	stores func(ctx context.Context, name string) (core.BlobStore, error)
	authz  core.AuthZ
	log    *slog.Logger
}

// New returns a Mover. stores opens a blob store by name; authz checks who
// may start a move (nil allows everyone: tests).
func New(pool *pgxpool.Pool, repos Repos, stores func(context.Context, string) (core.BlobStore, error), authz core.AuthZ, log *slog.Logger) *Mover {
	if log == nil {
		log = slog.Default()
	}
	return &Mover{pool: pool, repos: repos, stores: stores, authz: authz, log: log}
}

// Executor is the tasks.Executor of TaskType.
func (m *Mover) Executor() tasks.Executor { return executor{m} }

type executor struct{ m *Mover }

func (executor) Validate(raw json.RawMessage) error {
	_, err := Parse(raw)
	return err
}

// PrepareConfig authorizes the caller: administrator of the blob stores and
// of every repository moved.
func (e executor) PrepareConfig(ctx context.Context, _ string, raw, _ json.RawMessage) (json.RawMessage, error) {
	c, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	if err := e.m.Authorize(ctx, c); err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

func (e executor) AuthorizeRun(ctx context.Context, raw json.RawMessage) error {
	c, err := Parse(raw)
	if err != nil {
		return err
	}
	return e.m.Authorize(ctx, c)
}

func (executor) RedactConfig(raw json.RawMessage) json.RawMessage { return raw }

// Authorize checks that the caller administers the blob stores and every
// repository of c.
func (m *Mover) Authorize(ctx context.Context, c Config) error {
	if m.authz == nil {
		return nil
	}
	p := core.PrincipalFrom(ctx)
	if err := m.authz.Authorize(ctx, p, core.ActionAdmin, core.SystemResource(core.SystemBlobStores)); err != nil {
		return err
	}
	if m.authz.Authorize(ctx, p, core.ActionAdmin, core.SystemResource(core.SystemRepos)) == nil {
		return nil
	}
	for _, r := range c.Repositories {
		if err := m.authz.Authorize(ctx, p, core.ActionAdmin, core.RepoResource(r)); err != nil {
			return err
		}
	}
	return nil
}

// Result is a run's summary (TaskRun.result).
type Result struct {
	Store       string   `json:"store"`
	Moved       []string `json:"moved"`
	Already     []string `json:"already_there,omitempty"`
	BlobsCopied int64    `json:"blobs_copied"`
	BytesCopied int64    `json:"bytes_copied"`
}

func (e executor) Execute(ctx context.Context, x *tasks.Exec) error {
	c, err := Parse(x.Task.Config)
	if err != nil {
		return err
	}
	dst, err := e.m.stores(ctx, c.Store)
	if err != nil {
		return fmt.Errorf("blob store %q: %w", c.Store, err)
	}
	res := Result{Store: c.Store, Moved: []string{}}
	for i, name := range c.Repositories {
		x.Progress(float64(i)/float64(len(c.Repositories)), "Moving "+name)
		moved, err := e.m.moveOne(ctx, x, name, c.Store, dst, &res, func(checked int) {
			x.Progress(float64(i)/float64(len(c.Repositories)), fmt.Sprintf("Moving %s: %d blobs copied or checked", name, checked))
		})
		if err != nil {
			x.SetResult(res)
			return fmt.Errorf("repository %q: %w", name, err)
		}
		if moved {
			res.Moved = append(res.Moved, name)
		} else {
			res.Already = append(res.Already, name)
		}
		x.SetResult(res)
	}
	x.Progress(1, fmt.Sprintf("Moved %d repositories to %s", len(res.Moved), c.Store))
	return nil
}

// moveOne copies the blobs of repository name into dst and switches it,
// reporting false when it was in store already.
func (m *Mover) moveOne(ctx context.Context, x *tasks.Exec, name, store string, dst core.BlobStore, res *Result, progress func(checked int)) (bool, error) {
	repo, err := m.repos.Get(ctx, name)
	if err != nil {
		return false, err
	}
	if repo.Type == core.RepoGroup || repo.BlobStore == "" {
		return false, fmt.Errorf("a group has no blob store of its own; move its members: %w", core.ErrInvalid)
	}
	if repo.BlobStore == store {
		x.Logf("%s: already in %s", name, store)
		return false, nil
	}
	src, err := m.stores(ctx, repo.BlobStore)
	if err != nil {
		return false, fmt.Errorf("blob store %q: %w", repo.BlobStore, err)
	}
	x.Logf("%s: copying from %s to %s", name, repo.BlobStore, store)
	var done int
	var after core.Digest
	refreshed := time.Now()
	for {
		refs, err := m.repos.RepositoryBlobs(ctx, repo.ID, after, page)
		if err != nil {
			return false, err
		}
		if len(refs) == 0 {
			break
		}
		for _, b := range refs {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if err := m.copyBlob(ctx, src, dst, store, b, res); err != nil {
				return false, err
			}
			done++
			if done%50 == 0 {
				progress(done)
			}
		}
		after = refs[len(refs)-1].Digest
		if time.Since(refreshed) > time.Hour {
			if err := m.refreshPins(ctx, repo.ID, store); err != nil {
				return false, err
			}
			refreshed = time.Now()
		}
	}
	if err := m.refreshPins(ctx, repo.ID, store); err != nil {
		return false, err
	}
	for attempt := 1; ; attempt++ {
		err := m.repos.MoveBlobStore(ctx, name, store)
		missing, ok := repository.IsMissingBlobs(err)
		if !ok {
			if err == nil {
				x.Logf("%s: now in %s", name, store)
			}
			return err == nil, err
		}
		if attempt == switchAttempts {
			return false, fmt.Errorf("still receiving new content after %d rounds; retry the move later: %w", attempt, err)
		}
		x.Logf("%s: %d blobs arrived during the copy; copying them", name, len(missing.Digests))
		for _, d := range missing.Digests {
			info, err := src.Stat(ctx, d)
			if err != nil {
				return false, fmt.Errorf("blob %s: %w", d, err)
			}
			if err := m.copyBlob(ctx, src, dst, store, repository.BlobRef{Digest: d, Size: info.Size}, res); err != nil {
				return false, err
			}
		}
	}
}

// copyBlob makes sure dst holds blob b and has a row for it: the bytes are
// copied unless dst has them, verified against the digest, and an
// unreferenced row is recorded (its grace period restarted if it exists),
// which MoveBlobStore turns into references.
func (m *Mover) copyBlob(ctx context.Context, src, dst core.BlobStore, store string, b repository.BlobRef, res *Result) error {
	// An existing unreferenced row is pinned (soft_deleted_at = now())
	// before dst is asked, so blob GC, which deletes only rows older than
	// its grace period, under their lock, cannot take the bytes dst then
	// reports. A missing row is recorded only once the bytes are there:
	// MoveBlobStore trusts rows, so a row for bytes a failed copy never
	// wrote would let another repository's move switch without them. Bytes
	// without a row are safe from GC, which deletes only through rows.
	_, err := m.pool.Exec(ctx, `
UPDATE blobs b SET soft_deleted_at = now()
  FROM blob_stores s
 WHERE s.name = $1 AND b.store_id = s.id AND b.digest = $2 AND b.ref_count = 0`,
		store, string(b.Digest))
	if err != nil {
		return fmt.Errorf("pin blob %s in %s: %w", b.Digest, store, err)
	}
	if err := m.copyBytes(ctx, src, dst, store, b, res); err != nil {
		return err
	}
	_, err = m.pool.Exec(ctx, `
INSERT INTO blobs AS b (store_id, digest, size, ref_count, soft_deleted_at)
SELECT s.id, $2, $3, 0, now() FROM blob_stores s WHERE s.name = $1
ON CONFLICT (store_id, digest) DO UPDATE SET soft_deleted_at = now() WHERE b.ref_count = 0`,
		store, string(b.Digest), b.Size)
	if err != nil {
		return fmt.Errorf("record blob %s in %s: %w", b.Digest, store, err)
	}
	return nil
}

// copyBytes copies blob b from src to dst unless dst has it, verifying the
// digest and size of what it wrote.
func (m *Mover) copyBytes(ctx context.Context, src, dst core.BlobStore, store string, b repository.BlobRef, res *Result) error {
	if _, err := dst.Stat(ctx, b.Digest); err != nil {
		if !errors.Is(err, core.ErrNotFound) {
			return fmt.Errorf("blob %s in %s: %w", b.Digest, store, err)
		}
		rc, err := src.Get(ctx, b.Digest)
		if err != nil {
			return fmt.Errorf("read blob %s: %w", b.Digest, err)
		}
		d, n, err := dst.Put(ctx, io.LimitReader(rc, b.Size+1))
		_ = rc.Close()
		if err != nil {
			return fmt.Errorf("write blob %s to %s: %w", b.Digest, store, err)
		}
		if d != b.Digest || n != b.Size {
			return fmt.Errorf("blob %s read back as %s (%d of %d bytes): %w", b.Digest, d, n, b.Size, core.ErrDigestMismatch)
		}
		res.BlobsCopied++
		res.BytesCopied += n
	}
	return nil
}

// refreshPins restarts the window of the unreferenced rows the mover
// recorded in store for repository repoID within the last MovePinWindow:
// their bytes were checked after the pin, and GC has not reached them, so
// a move that runs for many hours keeps them without checking them again.
func (m *Mover) refreshPins(ctx context.Context, repoID, store string) error {
	_, err := m.pool.Exec(ctx, `
UPDATE blobs b SET soft_deleted_at = now()
  FROM blob_stores s
 WHERE s.name = $2 AND b.store_id = s.id AND b.ref_count = 0
   AND b.soft_deleted_at > now() - make_interval(secs => $3)
   AND b.digest IN (SELECT DISTINCT blob_digest FROM assets WHERE repo_id = $1)`,
		repoID, store, repository.MovePinWindow.Seconds())
	if err != nil {
		return fmt.Errorf("refresh the copied blobs of %s: %w", store, err)
	}
	return nil
}

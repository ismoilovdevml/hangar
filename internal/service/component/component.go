// Package component is the PostgreSQL-backed core.ComponentService.
//
// Publish and the deletes run in one transaction each and keep blobs.ref_count
// equal to the number of assets that reference a (blob store, digest) pair: a
// new reference increments it (creating the row, and reviving a soft-deleted
// blob), a dropped or replaced reference decrements it, and a count that
// reaches zero stamps soft_deleted_at so compaction can reclaim the bytes
// after its grace period.
//
// A publish that revives a blob (takes its first reference) confirms, under
// the blob row lock and inside its transaction, that the bytes still exist,
// so it can never commit an asset whose bytes blob GC has just deleted. See
// package blobgc for the other half of that contract.
//
// Lock order, shared by every write path so they cannot deadlock each other:
// repository row (shared) -> component row -> asset rows in path order ->
// blob rows in digest order.
package component

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Defaults for download batching.
const (
	DefaultFlushInterval = 5 * time.Second
	DefaultMaxPending    = 1000
)

// Options configures the service. Every field is optional.
type Options struct {
	// AuthZ authorizes Publish and the deletes. Nil allows everything.
	AuthZ core.AuthZ
	// Audit receives component.publish / component.cache / component.delete /
	// asset.delete records, including denials.
	Audit core.AuditLog
	// Events receives component.published and component.deleted.
	Events core.EventBus
	// Notifier, when set, also receives those events (outgoing webhooks).
	Notifier Notifier
	// Blobs, when set, lets Publish check that every asset's blob exists in
	// the repository's store, and fill Asset.Size from it when zero.
	Blobs  core.BlobStores
	Logger *slog.Logger
	// FlushInterval is how often buffered downloads are written. Default 5s.
	FlushInterval time.Duration
	// MaxPending distinct buffered assets trigger an early flush. Default 1000.
	MaxPending int
	// MaxBuffered bounds the distinct assets whose counts are kept in memory
	// while flushes fail (database unreachable). Downloads of further assets
	// are dropped, counted and logged: the statistics are best-effort.
	// Default 10 * MaxPending.
	MaxBuffered int
}

// Notifier receives the domain events of the service after they happened
// (implemented by *webhooks.Outbox). Notify must not block for long and
// never fails the caller.
type Notifier interface {
	Notify(ctx context.Context, e core.Event)
}

// Service implements core.ComponentService on PostgreSQL. Call Close on
// shutdown to flush buffered download statistics.
type Service struct {
	pool *pgxpool.Pool
	opts Options
	log  *slog.Logger

	mu      sync.Mutex
	pending map[string]*download // by asset id
	dropped int64                // downloads not buffered since the last flush (buffer full)
	closed  bool
	kick    chan struct{}
	done    chan struct{}
	stopped chan struct{}
	close   sync.Once

	// afterBlobCheck, when set (tests), runs between the blob existence check
	// and the publish transaction.
	afterBlobCheck func()
	// pinValidity is the constant pinValidity; tests shorten it.
	pinValidity time.Duration
}

type download struct {
	componentID string
	n           int64
	last        time.Time
}

var _ core.ComponentService = (*Service)(nil)

// New returns a service over pool and starts its download flusher.
func New(pool *pgxpool.Pool, opts Options) *Service {
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = DefaultFlushInterval
	}
	if opts.MaxPending <= 0 {
		opts.MaxPending = DefaultMaxPending
	}
	if opts.MaxBuffered <= 0 {
		opts.MaxBuffered = 10 * opts.MaxPending
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Service{
		pool: pool, opts: opts, log: log, pinValidity: pinValidity,
		pending: map[string]*download{},
		kick:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		stopped: make(chan struct{}),
	}
	go s.flushLoop()
	return s
}

// ---- publish ----

// Publish implements core.ComponentService. Hosted repositories require
// repo:<name>:write and honour the write policy. Proxy repositories cache
// remote content on behalf of a reader, so they require repo:<name>:read (or
// repo:<group>:read when the reader came through a group, core.WithAccessVia)
// and have no write policy. Every outcome, including invalid requests and
// failures, is audited.
func (s *Service) Publish(ctx context.Context, repo *core.Repository, req core.PublishRequest) (*core.Component, []*core.Asset, error) {
	if repo == nil {
		return nil, nil, fmt.Errorf("publish: nil repository: %w", core.ErrInvalid)
	}
	action, need, authRepo := "component.publish", core.ActionWrite, repo
	if repo.Type == core.RepoProxy {
		action, need = "component.cache", core.ActionRead
		if g := core.AccessViaFrom(ctx); g != "" {
			authRepo = &core.Repository{Name: g, Type: core.RepoGroup}
		}
	}
	target := publishTarget(repo, req.Component)
	if repo.Type == core.RepoGroup {
		err := fmt.Errorf("publish to group %q: resolve the write member first: %w", repo.Name, core.ErrInvalid)
		s.recordFailure(ctx, action, target, err)
		return nil, nil, err
	}
	// Versions enter a repository whose promotions need approval through an
	// approved promotion; publishing there directly would skip the second
	// person, so it takes the repository's administration.
	if repo.Type == core.RepoHosted && repo.Config.Hosted != nil && repo.Config.Hosted.PromotionApproval && !core.IsPromotion(ctx) {
		need = core.ActionAdmin
	}
	if err := s.authorize(ctx, need, authRepo, action, target); err != nil {
		return nil, nil, err
	}
	comp, out, err := s.publish(ctx, repo, req)
	if err != nil {
		s.recordFailure(ctx, action, target, err)
		return nil, nil, err
	}
	s.record(ctx, action, target, core.OutcomeSuccess, map[string]any{"assets": len(out)})
	if comp != nil {
		s.emit(ctx, core.EventComponentPublished, repo, target, comp)
	} else {
		paths := make([]string, len(out))
		for i, a := range out {
			paths[i] = a.Path
		}
		s.emitAssets(ctx, core.EventAssetPublished, repo, paths)
	}
	return comp, out, nil
}

// recordFailure audits a failed publish: denied for write-policy refusals,
// error for everything else.
func (s *Service) recordFailure(ctx context.Context, action, target string, err error) {
	outcome := core.OutcomeError
	if errors.Is(err, core.ErrWriteDenied) || errors.Is(err, core.ErrForbidden) {
		outcome = core.OutcomeDenied
	}
	s.record(ctx, action, target, outcome, map[string]any{"error": err.Error()})
}

// publish is Publish after authorization: validation and the transaction.
func (s *Service) publish(ctx context.Context, repo *core.Repository, req core.PublishRequest) (*core.Component, []*core.Asset, error) {
	policy := core.WriteAllow
	if repo.Type == core.RepoHosted {
		policy = repo.WritePolicy()
	}
	if policy == core.WriteDeny {
		return nil, nil, fmt.Errorf("repository %q: write policy deny: %w", repo.Name, core.ErrWriteDenied)
	}
	if req.Replace && policy == core.WriteAllowOnce {
		policy = core.WriteAllow // the format marked these paths mutable
	}
	if !core.IsUUID(repo.ID) {
		return nil, nil, fmt.Errorf("repository %q: %w", repo.Name, core.ErrNotFound)
	}
	loose := make(map[string]bool, len(req.Loose))
	for _, a := range req.Loose {
		if a != nil {
			loose[core.CleanPath(a.Path)] = true
		}
	}
	assets, order, err := normaliseAssets(append(append([]*core.Asset{}, req.Assets...), req.Loose...))
	if err != nil {
		return nil, nil, err
	}
	if req.Component == nil && len(assets) == 0 {
		return nil, nil, fmt.Errorf("publish: nothing to publish: %w", core.ErrInvalid)
	}
	if req.Component != nil && req.Component.Name == "" {
		return nil, nil, fmt.Errorf("publish: component name is required: %w", core.ErrInvalid)
	}
	pin, err := s.checkBlobs(ctx, repo, assets)
	if err != nil {
		return nil, nil, err
	}
	if s.afterBlobCheck != nil {
		s.afterBlobCheck()
	}

	principal := core.PrincipalFrom(ctx).Name
	var (
		comp *core.Component
		out  = make([]*core.Asset, len(assets))
	)
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		storeID, err := lockRepo(ctx, tx, repo)
		if err != nil {
			return err
		}
		quota := repo.QuotaBytes()
		var before int64
		if quota > 0 {
			if before, err = lockedUsage(ctx, tx, repo.ID); err != nil {
				return err
			}
		}
		caps, err := lockedProjectCaps(ctx, tx, repo.Name)
		if err != nil {
			return err
		}
		if pin != nil && pin.storeID != storeID {
			return fmt.Errorf("repository %q changed blob store during the publish: %w", repo.Name, core.ErrInvalid)
		}
		if req.Component != nil {
			if comp, err = upsertComponent(ctx, tx, repo, req.Component, principal); err != nil {
				return err
			}
		}
		refs := refDeltas{}
		for i, a := range assets {
			componentID := a.ComponentID
			if comp != nil && !loose[a.Path] {
				componentID = comp.ID
			} else if componentID != "" {
				if err := checkComponent(ctx, tx, repo.ID, componentID); err != nil {
					return err
				}
			}
			stored, err := writeAsset(ctx, tx, repo, policy, a, componentID, refs)
			if err != nil {
				return err
			}
			out[order[i]] = stored
		}
		if comp != nil && len(refs) > 0 {
			// New or other bytes in a version: replication sends it again.
			if _, err := tx.Exec(ctx, `UPDATE components SET content_changed_at = clock_timestamp() WHERE id = $1`, comp.ID); err != nil {
				return fmt.Errorf("publish: %w", err)
			}
		}
		if quota > 0 {
			after, err := usage(ctx, tx, repo.ID)
			if err != nil {
				return err
			}
			if after > quota && after > before {
				return fmt.Errorf("repository %q: %s of %s used, this upload needs %s more: %w", repo.Name,
					humanBytes(before), humanBytes(quota), humanBytes(after-before), core.ErrQuotaExceeded)
			}
		}
		if err := checkProjectCaps(ctx, tx, repo.Name, caps); err != nil {
			return err
		}
		revived, err := refs.apply(ctx, tx, storeID)
		if err != nil {
			return err
		}
		return pin.confirm(ctx, tx, revived)
	})
	if err != nil {
		return nil, nil, err
	}
	if comp != nil {
		comp.Repository, comp.Format = repo.Name, repo.Format
	}
	return comp, out, nil
}

func publishTarget(repo *core.Repository, c *core.Component) string {
	if c == nil {
		return core.RepoResource(repo.Name).String()
	}
	return componentTarget(repo, c)
}

func componentTarget(repo *core.Repository, c *core.Component) string {
	return "component:" + repo.Name + "/" + core.Coordinates{Namespace: c.Namespace, Name: c.Name, Version: c.Version}.String()
}

// normaliseAssets validates and copies the request's assets, sorted by path
// (the lock order). order[i] is the request index of the i-th sorted asset.
func normaliseAssets(in []*core.Asset) ([]*core.Asset, []int, error) {
	idx := make([]int, len(in))
	out := make([]*core.Asset, len(in))
	seen := make(map[string]bool, len(in))
	for i, a := range in {
		if a == nil {
			return nil, nil, fmt.Errorf("publish: nil asset: %w", core.ErrInvalid)
		}
		c := *a
		c.Path = core.CleanPath(a.Path)
		if c.Path == "" {
			return nil, nil, fmt.Errorf("publish: asset with empty path: %w", core.ErrInvalid)
		}
		if seen[c.Path] {
			return nil, nil, fmt.Errorf("publish: asset %q listed twice: %w", c.Path, core.ErrInvalid)
		}
		seen[c.Path] = true
		if err := c.BlobDigest.Validate(); err != nil {
			return nil, nil, fmt.Errorf("asset %q: %w", c.Path, err)
		}
		if c.BlobDigest.Algorithm() != core.AlgorithmSHA256 {
			return nil, nil, fmt.Errorf("asset %q: blobs are addressed by sha256: %w", c.Path, core.ErrInvalid)
		}
		switch c.Kind {
		case "":
			c.Kind = core.AssetContent
		case core.AssetContent, core.AssetMetadata:
		default:
			return nil, nil, fmt.Errorf("asset %q: unknown kind %q: %w", c.Path, c.Kind, core.ErrInvalid)
		}
		if c.Size < 0 {
			return nil, nil, fmt.Errorf("asset %q: negative size: %w", c.Path, core.ErrInvalid)
		}
		if c.ContentType == "" {
			c.ContentType = "application/octet-stream"
		}
		c.Checksums = maps.Clone(a.Checksums)
		if c.Checksums == nil {
			c.Checksums = map[string]string{}
		}
		c.Checksums["sha256"] = c.BlobDigest.Hex()
		c.Attributes = maps.Clone(a.Attributes)
		if c.Attributes == nil {
			c.Attributes = map[string]any{}
		}
		out[i] = &c
		idx[i] = i
	}
	slices.SortFunc(idx, func(x, y int) int {
		switch {
		case out[x].Path < out[y].Path:
			return -1
		case out[x].Path > out[y].Path:
			return 1
		}
		return 0
	})
	sorted := make([]*core.Asset, len(out))
	for i, j := range idx {
		sorted[i] = out[j]
	}
	return sorted, idx, nil
}

// pinValidity bounds the time from blobPin until the publish transaction
// takes its blob row locks. It must stay below the shortest blob GC grace
// period a configuration accepts (config.MinGCGracePeriod, 24 hours), which
// the tests check; a publish that takes longer fails and is retried by the
// client.
const pinValidity = time.Hour

// blobPin records that a publish restarted the grace period of the blobs it
// is about to reference (see checkBlobs).
type blobPin struct {
	storeID string
	// storeName is the store the repository is on now, which a node's
	// cached repository may not know yet.
	storeName string
	at        time.Time // database clock
	validity  time.Duration
}

// checkBlobs verifies each blob exists in the repository's store and fills
// zero sizes from it. It returns nil when Options.Blobs is unset or there are
// no assets.
//
// The storage calls run here, before the publish transaction, so no
// transaction stays open (and holds row locks) across a round trip to the
// store. That is safe against blob GC because the blobs are pinned first:
// every unreferenced row of the digests gets soft_deleted_at = now(),
// committed before the store is asked. Blob GC deletes bytes only while it
// holds the row lock of a row whose soft_deleted_at is older than the grace
// period (more than a day), re-checked under that lock, and deletes the row
// with them. So either
//   - GC held the lock first: the pin waits for it, finds the row gone, and
//     the Stat below sees the bytes gone and fails the publish; or
//   - the pin committed first: GC cannot select the row for a grace period,
//     long after the transaction has taken the row lock (blobPin.confirm
//     enforces pinValidity) and set a reference, after which GC never
//     selects it.
//
// Digests without a row cannot lose their bytes to GC, which only deletes
// the bytes of rows; a row created meanwhile (a Put, a publish whose
// reference is dropped again) starts its own grace period.
func (s *Service) checkBlobs(ctx context.Context, repo *core.Repository, assets []*core.Asset) (*blobPin, error) {
	if s.opts.Blobs == nil || len(assets) == 0 {
		return nil, nil
	}
	bs, err := s.opts.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("repository %q blob store: %w", repo.Name, err)
	}
	digests := make([]string, 0, len(assets))
	for _, a := range assets {
		digests = append(digests, string(a.BlobDigest))
	}
	pin, err := s.pinBlobs(ctx, repo, digests)
	if pin != nil {
		pin.validity = s.pinValidity
	}
	if err != nil {
		return nil, err
	}
	if pin.storeName != "" && pin.storeName != repo.BlobStore {
		// This node's copy of the repository is older than a move to another
		// store: the bytes must be in the store the publish will record, or
		// the assets would point where their bytes are not.
		cur := *repo
		cur.BlobStore = pin.storeName
		if bs, err = s.opts.Blobs.ForRepository(ctx, &cur); err != nil {
			return nil, fmt.Errorf("repository %q blob store: %w", repo.Name, err)
		}
	}
	sizes := map[core.Digest]int64{}
	for _, a := range assets {
		size, ok := sizes[a.BlobDigest]
		if !ok {
			info, err := bs.Stat(ctx, a.BlobDigest)
			if errors.Is(err, core.ErrNotFound) {
				return nil, fmt.Errorf("asset %q blob %s: %w (if blob garbage collection reclaimed it, or the repository moved to another blob store meanwhile, upload it again)",
					a.Path, a.BlobDigest, err)
			}
			if err != nil {
				return nil, fmt.Errorf("asset %q blob %s: %w", a.Path, a.BlobDigest, err)
			}
			size = info.Size
			sizes[a.BlobDigest] = size
		}
		if a.Size == 0 {
			a.Size = size
		} else if a.Size != size {
			return nil, fmt.Errorf("asset %q: size %d does not match blob size %d: %w", a.Path, a.Size, size, core.ErrInvalid)
		}
	}
	return pin, nil
}

// pinBlobs restarts the grace period of the unreferenced rows of digests in
// the repository's blob store and returns the store and the time. Rows are
// locked in digest order, the order publishes and blob GC lock them in.
func (s *Service) pinBlobs(ctx context.Context, repo *core.Repository, digests []string) (*blobPin, error) {
	var (
		storeID, storeName *string
		at                 time.Time
	)
	err := s.pool.QueryRow(ctx, `
WITH r AS (SELECT blob_store_id FROM repositories WHERE id = $1),
     l AS (SELECT store_id, digest FROM blobs
            WHERE store_id = (SELECT blob_store_id FROM r) AND digest = ANY($2) AND ref_count = 0
            ORDER BY digest FOR UPDATE),
     p AS (UPDATE blobs b SET soft_deleted_at = now() FROM l
            WHERE b.store_id = l.store_id AND b.digest = l.digest AND b.ref_count = 0)
SELECT (SELECT blob_store_id::text FROM r), (SELECT name FROM blob_stores WHERE id = (SELECT blob_store_id FROM r)), now()`,
		repo.ID, digests).Scan(&storeID, &storeName, &at)
	if err != nil {
		return nil, fmt.Errorf("repository %q: pin blobs: %w", repo.Name, err)
	}
	if storeID == nil {
		// No such repository, or no store: the transaction reports it.
		return &blobPin{at: at}, nil
	}
	pin := &blobPin{storeID: *storeID, at: at}
	if storeName != nil {
		pin.storeName = *storeName
	}
	return pin, nil
}

// confirm runs inside the publish transaction after the blob rows are
// locked and referenced. revived are the blobs that had no reference before
// (new rows, and rows with ref_count 0 that GC may have been about to
// collect). Their bytes were seen after the pin; GC cannot have deleted
// them unless more than a grace period passed since, which pinValidity
// rules out. A nil pin (no blob store configured) confirms nothing.
func (p *blobPin) confirm(ctx context.Context, tx pgx.Tx, revived []core.Digest) error {
	if p == nil || len(revived) == 0 {
		return nil
	}
	var fresh bool
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp() < $1::timestamptz + make_interval(secs => $2)`,
		p.at, p.validity.Seconds()).Scan(&fresh); err != nil {
		return fmt.Errorf("publish: check blob pin: %w", err)
	}
	if !fresh {
		return fmt.Errorf("blob %s: the publish took longer than %s after checking its blobs; retry: %w",
			revived[0], p.validity, core.ErrNotFound)
	}
	return nil
}

// lockedUsage serialises the publishes of a repository with a quota (an
// advisory lock until the transaction ends) and returns its stored size.
func lockedUsage(ctx context.Context, tx pgx.Tx, repoID string) (int64, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('hangar.quota.' || $1, 0))`, repoID); err != nil {
		return 0, fmt.Errorf("quota lock: %w", err)
	}
	return usage(ctx, tx, repoID)
}

// QuotaRoom implements core.QuotaRoomer: the bytes repo may still take.
func (s *Service) QuotaRoom(ctx context.Context, repo *core.Repository) (int64, error) {
	room, err := projectRoom(ctx, s.pool, repo.Name)
	if err != nil {
		return 0, err
	}
	quota := repo.QuotaBytes()
	if quota <= 0 {
		return room, nil
	}
	used, err := usage(ctx, s.pool, repo.ID)
	if err != nil {
		return 0, err
	}
	if r := max(quota-used, 0); room < 0 || r < room {
		room = r
	}
	return room, nil
}

// usage is a repository's stored size: its folded total plus the asset
// changes logged since (this transaction's own included).
func usage(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, repoID string) (int64, error) {
	var n int64
	err := q.QueryRow(ctx, `SELECT COALESCE((SELECT size_bytes FROM repository_stats WHERE repo_id = $1), 0)
	+ COALESCE((SELECT sum(size * n) FROM repository_stats_log WHERE repo_id = $1 AND kind = 'a'), 0)`, repoID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("repository usage: %w", err)
	}
	return n, nil
}

// humanBytes renders n in binary units.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// lockRepo takes a key-share lock on the repository row, so the repository
// cannot be deleted mid-write (repository updates are not blocked), and
// returns its blob store id.
func lockRepo(ctx context.Context, tx pgx.Tx, repo *core.Repository) (string, error) {
	var storeID *string
	err := tx.QueryRow(ctx, `SELECT blob_store_id::text FROM repositories WHERE id = $1 FOR KEY SHARE`, repo.ID).Scan(&storeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("repository %q: %w", repo.Name, core.ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("repository %q: %w", repo.Name, err)
	}
	if storeID == nil {
		return "", fmt.Errorf("repository %q has no blob store: %w", repo.Name, core.ErrInvalid)
	}
	return *storeID, nil
}

// componentCols read a component c with its download counters (kept in
// component_downloads, so a download does not rewrite the component row).
const componentCols = `c.id::text, c.repo_id::text, c.namespace, c.name, c.version, c.created_at, c.published_by,
       (SELECT cd.last_downloaded_at FROM component_downloads cd WHERE cd.component_id = c.id),
       COALESCE((SELECT cd.download_count FROM component_downloads cd WHERE cd.component_id = c.id), 0),
       c.quarantined, c.attributes`

func scanComponent(row pgx.Row, extra ...any) (*core.Component, error) {
	var c core.Component
	dest := append([]any{&c.ID, &c.RepositoryID, &c.Namespace, &c.Name, &c.Version, &c.CreatedAt, &c.PublishedBy,
		&c.LastDownloadedAt, &c.DownloadCount, &c.Quarantined, &c.Attributes}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	c.CreatedAt = c.CreatedAt.UTC()
	if c.LastDownloadedAt != nil {
		t := c.LastDownloadedAt.UTC()
		c.LastDownloadedAt = &t
	}
	if len(c.Attributes) == 0 {
		c.Attributes = nil
	}
	return &c, nil
}

func upsertComponent(ctx context.Context, tx pgx.Tx, repo *core.Repository, in *core.Component, principal string) (*core.Component, error) {
	attrs := in.Attributes
	if attrs == nil {
		attrs = map[string]any{}
	}
	c, err := scanComponent(tx.QueryRow(ctx, `
INSERT INTO components AS c (repo_id, namespace, name, version, published_by, attributes, created_at)
VALUES ($1, $2, $3, $4, $5, $6, coalesce($7, now()))
ON CONFLICT (repo_id, namespace, name, version)
DO UPDATE SET attributes = c.attributes || EXCLUDED.attributes
RETURNING `+componentCols, repo.ID, in.Namespace, in.Name, in.Version, principal, attrs, publishedAt(ctx)))
	if err != nil {
		return nil, mapErr(fmt.Sprintf("component %s", componentTarget(repo, in)), err)
	}
	return c, nil
}

// publishedAt is the creation time core.WithPublishedAt asks for, or nil (now).
func publishedAt(ctx context.Context) *time.Time {
	if t, ok := core.PublishedAtFrom(ctx); ok {
		return &t
	}
	return nil
}

func checkComponent(ctx context.Context, tx pgx.Tx, repoID, id string) error {
	var ok bool
	if core.IsUUID(id) {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM components WHERE id = $1 AND repo_id = $2)`, id, repoID).Scan(&ok); err != nil {
			return err
		}
	}
	if !ok {
		return fmt.Errorf("component %q in this repository: %w", id, core.ErrInvalid)
	}
	return nil
}

// assetCols read an asset with its download counters (asset_downloads, a
// row once the asset was downloaded).
const assetCols = `id::text, repo_id::text, coalesce(component_id::text, ''), path, kind, blob_digest, content_type, size,
       checksums, attributes, created_at, updated_at,
       (SELECT ad.last_downloaded_at FROM asset_downloads ad WHERE ad.asset_id = assets.id),
       COALESCE((SELECT ad.download_count FROM asset_downloads ad WHERE ad.asset_id = assets.id), 0)`

func scanAsset(row pgx.Row) (*core.Asset, error) {
	var (
		a      core.Asset
		kind   string
		digest string
	)
	if err := row.Scan(&a.ID, &a.RepositoryID, &a.ComponentID, &a.Path, &kind, &digest, &a.ContentType, &a.Size,
		&a.Checksums, &a.Attributes, &a.CreatedAt, &a.UpdatedAt, &a.LastDownloadedAt, &a.DownloadCount); err != nil {
		return nil, err
	}
	a.Kind, a.BlobDigest = core.AssetKind(kind), core.Digest(digest)
	a.CreatedAt, a.UpdatedAt = a.CreatedAt.UTC(), a.UpdatedAt.UTC()
	if a.LastDownloadedAt != nil {
		t := a.LastDownloadedAt.UTC()
		a.LastDownloadedAt = &t
	}
	if len(a.Attributes) == 0 {
		a.Attributes = nil
	}
	return &a, nil
}

// writeAsset inserts or replaces one asset under the write policy and records
// the blob reference changes in refs.
func writeAsset(ctx context.Context, tx pgx.Tx, repo *core.Repository, policy core.WritePolicy,
	a *core.Asset, componentID string, refs refDeltas) (*core.Asset, error) {
	var compID *string
	if componentID != "" {
		compID = &componentID
	}
	// Two rounds suffice: if the insert loses a race, the winner has committed
	// and the next SELECT ... FOR UPDATE sees (and locks) its row.
	for range 3 {
		var oldID, oldDigest, oldKind string
		err := tx.QueryRow(ctx, `SELECT id::text, blob_digest, kind FROM assets WHERE repo_id = $1 AND path = $2 FOR UPDATE`,
			repo.ID, a.Path).Scan(&oldID, &oldDigest, &oldKind)
		if errors.Is(err, pgx.ErrNoRows) {
			stored, err := scanAsset(tx.QueryRow(ctx, `
INSERT INTO assets (repo_id, component_id, path, kind, blob_digest, content_type, size, checksums, attributes)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (repo_id, path) DO NOTHING
RETURNING `+assetCols, repo.ID, compID, a.Path, string(a.Kind), string(a.BlobDigest), a.ContentType, a.Size,
				a.Checksums, a.Attributes))
			if errors.Is(err, pgx.ErrNoRows) {
				continue // a concurrent publish inserted it first
			}
			if err != nil {
				return nil, mapErr(fmt.Sprintf("asset %q", a.Path), err)
			}
			refs.add(a.BlobDigest, a.Size, 1)
			return stored, nil
		}
		if err != nil {
			return nil, fmt.Errorf("asset %q: %w", a.Path, err)
		}
		// Metadata (an index the format regenerates) may change; content may
		// not, whatever kind the new write claims for the path.
		metadata := a.Kind == core.AssetMetadata && core.AssetKind(oldKind) == core.AssetMetadata
		if policy == core.WriteAllowOnce && !metadata && core.Digest(oldDigest) != a.BlobDigest {
			return nil, fmt.Errorf("asset %q already exists with different content: %w", a.Path, core.ErrWriteDenied)
		}
		stored, err := scanAsset(tx.QueryRow(ctx, `
UPDATE assets SET component_id = $2, kind = $3, blob_digest = $4, content_type = $5, size = $6,
       checksums = $7, attributes = $8, updated_at = now()
 WHERE id = $1
RETURNING `+assetCols, oldID, compID, string(a.Kind), string(a.BlobDigest), a.ContentType, a.Size, a.Checksums, a.Attributes))
		if err != nil {
			return nil, mapErr(fmt.Sprintf("asset %q", a.Path), err)
		}
		if core.Digest(oldDigest) != a.BlobDigest {
			refs.add(a.BlobDigest, a.Size, 1)
			refs.add(core.Digest(oldDigest), 0, -1)
		}
		return stored, nil
	}
	return nil, fmt.Errorf("asset %q: concurrent writers kept winning: %w", a.Path, core.ErrAlreadyExists)
}

// refDeltas accumulates blob reference changes within one transaction.
type refDeltas map[core.Digest]*refDelta

type refDelta struct {
	n    int64
	size int64
}

func (r refDeltas) add(d core.Digest, size, n int64) {
	e := r[d]
	if e == nil {
		e = &refDelta{}
		r[d] = e
	}
	e.n += n
	if size > e.size {
		e.size = size
	}
}

// apply writes the deltas in digest order (the lock order) and returns the
// blobs it revived: those that had no reference before (new rows, and rows
// with ref_count 0 that blob GC may be about to collect).
func (r refDeltas) apply(ctx context.Context, tx pgx.Tx, storeID string) ([]core.Digest, error) {
	var revived []core.Digest
	digests := slices.Sorted(maps.Keys(r))
	for _, d := range digests {
		e := r[d]
		switch {
		case e.n > 0:
			var refs int64
			if err := tx.QueryRow(ctx, `
INSERT INTO blobs AS b (store_id, digest, size, ref_count) VALUES ($1, $2, $3, $4)
ON CONFLICT (store_id, digest)
DO UPDATE SET ref_count = b.ref_count + EXCLUDED.ref_count, soft_deleted_at = NULL
RETURNING ref_count`,
				storeID, string(d), e.size, e.n).Scan(&refs); err != nil {
				return nil, fmt.Errorf("blob %s: add reference: %w", d, err)
			}
			if refs == e.n {
				revived = append(revived, d)
			}
		case e.n < 0:
			if _, err := tx.Exec(ctx, `
UPDATE blobs SET ref_count = greatest(ref_count + $3, 0),
       soft_deleted_at = CASE WHEN ref_count + $3 <= 0 THEN coalesce(soft_deleted_at, now()) ELSE soft_deleted_at END
 WHERE store_id = $1 AND digest = $2`, storeID, string(d), e.n); err != nil {
				return nil, fmt.Errorf("blob %s: drop reference: %w", d, err)
			}
		}
	}
	return revived, nil
}

// ---- reads ----

const selectComponent = `SELECT ` + componentCols + `, r.name, r.format
  FROM components c JOIN repositories r ON r.id = c.repo_id`

func scanComponentRepo(row pgx.Row) (*core.Component, error) {
	var repoName, format string
	c, err := scanComponent(row, &repoName, &format)
	if err != nil {
		return nil, err
	}
	c.Repository, c.Format = repoName, format
	return c, nil
}

// GetComponent implements core.ComponentService.
func (s *Service) GetComponent(ctx context.Context, repoID, namespace, name, version string) (*core.Component, error) {
	if !core.IsUUID(repoID) {
		return nil, fmt.Errorf("component %s/%s@%s: %w", namespace, name, version, core.ErrNotFound)
	}
	c, err := scanComponentRepo(s.pool.QueryRow(ctx, selectComponent+`
 WHERE c.repo_id = $1 AND c.namespace = $2 AND c.name = $3 AND c.version = $4`, repoID, namespace, name, version))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("component %s/%s@%s: %w", namespace, name, version, core.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get component: %w", err)
	}
	return c, nil
}

// GetComponentByID implements core.ComponentService.
func (s *Service) GetComponentByID(ctx context.Context, id string) (*core.Component, error) {
	if !core.IsUUID(id) {
		return nil, fmt.Errorf("component %q: %w", id, core.ErrNotFound)
	}
	c, err := scanComponentRepo(s.pool.QueryRow(ctx, selectComponent+` WHERE c.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("component %q: %w", id, core.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get component: %w", err)
	}
	return c, nil
}

// componentCursor is the position after the last item of a page.
type componentCursor struct {
	Namespace string `json:"n"`
	Name      string `json:"m"`
	Version   string `json:"v"`
}

// ListComponents implements core.ComponentService, ordered by namespace,
// name, version.
func (s *Service) ListComponents(ctx context.Context, q core.ComponentQuery) (core.Page[*core.Component], error) {
	var page core.Page[*core.Component]
	if q.RepositoryID == "" {
		return page, fmt.Errorf("list components: repository id required: %w", core.ErrInvalid)
	}
	if !core.IsUUID(q.RepositoryID) {
		return core.Page[*core.Component]{Items: []*core.Component{}}, nil
	}
	var after *componentCursor
	if q.Cursor != "" {
		after = &componentCursor{}
		if err := decodeCursor(q.Cursor, after); err != nil {
			return page, err
		}
	}
	limit := core.ClampLimit(q.Limit)
	// Only the filters in use are part of the statement: "$n IS NULL OR ..."
	// forms defeat the (repo_id, namespace, name, version) index once
	// PostgreSQL switches a prepared statement to a generic plan.
	sql := selectComponent + ` WHERE c.repo_id = $1`
	args := []any{q.RepositoryID}
	if q.Namespace != nil {
		args = append(args, *q.Namespace)
		sql += fmt.Sprintf(` AND c.namespace = $%d`, len(args))
	}
	if q.Name != "" {
		args = append(args, q.Name)
		sql += fmt.Sprintf(` AND c.name = $%d`, len(args))
	}
	if q.QuarantinedOnly {
		sql += ` AND c.quarantined`
	}
	if after != nil {
		args = append(args, after.Namespace, after.Name, after.Version)
		n := len(args)
		sql += fmt.Sprintf(` AND (c.namespace, c.name, c.version) > ($%d, $%d, $%d)`, n-2, n-1, n)
	}
	args = append(args, limit+1)
	sql += fmt.Sprintf(` ORDER BY c.namespace, c.name, c.version LIMIT $%d`, len(args))
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return page, fmt.Errorf("list components: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*core.Component, error) { return scanComponentRepo(r) })
	if err != nil {
		return page, fmt.Errorf("list components: %w", err)
	}
	page.Items = items
	if page.Items == nil {
		page.Items = []*core.Component{}
	}
	if len(items) > limit {
		last := items[limit-1]
		page.Items = items[:limit]
		page.NextCursor = encodeCursor(componentCursor{last.Namespace, last.Name, last.Version})
	}
	return page, nil
}

// GetAsset implements core.ComponentService.
func (s *Service) GetAsset(ctx context.Context, repoID, path string) (*core.Asset, error) {
	p := core.CleanPath(path)
	if !core.IsUUID(repoID) || p == "" {
		return nil, fmt.Errorf("asset %q: %w", p, core.ErrNotFound)
	}
	a, err := scanAsset(s.pool.QueryRow(ctx, `SELECT `+assetCols+` FROM assets WHERE repo_id = $1 AND path = $2`, repoID, p))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("asset %q: %w", p, core.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get asset %q: %w", p, err)
	}
	return a, nil
}

// ListAssets implements core.ComponentService, ordered by path.
func (s *Service) ListAssets(ctx context.Context, q core.AssetQuery) (core.Page[*core.Asset], error) {
	var page core.Page[*core.Asset]
	if q.RepositoryID == "" {
		return page, fmt.Errorf("list assets: repository id required: %w", core.ErrInvalid)
	}
	if !core.IsUUID(q.RepositoryID) || (q.ComponentID != "" && !core.IsUUID(q.ComponentID)) {
		return core.Page[*core.Asset]{Items: []*core.Asset{}}, nil
	}
	after := ""
	if q.Cursor != "" {
		if err := decodeCursor(q.Cursor, &after); err != nil {
			return page, err
		}
	}
	limit := core.ClampLimit(q.Limit)
	// The prefix becomes a range on (repo_id, path COLLATE "C"), which the
	// index answers in every plan; LIKE with a parameter cannot use it once a
	// prepared statement runs with a generic plan, and a listing of one npm
	// package or Maven directory then scans the whole repository.
	prefix := trimLeadingSlash(q.PathPrefix)
	sql := `SELECT ` + assetCols + ` FROM assets WHERE repo_id = $1 AND path COLLATE "C" >= $2 AND path COLLATE "C" > $3`
	args := []any{q.RepositoryID, prefix, after}
	if hi, ok := prefixUpperBound(prefix); ok {
		args = append(args, hi)
		sql += fmt.Sprintf(` AND path COLLATE "C" < $%d`, len(args))
	}
	if q.ComponentID != "" {
		args = append(args, q.ComponentID)
		sql += fmt.Sprintf(` AND component_id = $%d`, len(args))
	}
	args = append(args, limit+1)
	sql += fmt.Sprintf(` ORDER BY path COLLATE "C" LIMIT $%d`, len(args))
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return page, fmt.Errorf("list assets: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*core.Asset, error) { return scanAsset(r) })
	if err != nil {
		return page, fmt.Errorf("list assets: %w", err)
	}
	page.Items = items
	if page.Items == nil {
		page.Items = []*core.Asset{}
	}
	if len(items) > limit {
		page.Items = items[:limit]
		page.NextCursor = encodeCursor(items[limit-1].Path)
	}
	return page, nil
}

func trimLeadingSlash(p string) string {
	for len(p) > 0 && p[0] == '/' {
		p = p[1:]
	}
	return p
}

// prefixUpperBound returns the smallest string greater than every string
// that starts with p, in byte (and so code point) order: p with its last
// code point incremented. ok is false when there is none (p is empty or
// made only of U+10FFFF).
func prefixUpperBound(p string) (string, bool) {
	for len(p) > 0 {
		r, size := utf8.DecodeLastRuneInString(p)
		p = p[:len(p)-size]
		switch {
		case r < 0xD7FF || (r >= 0xE000 && r < utf8.MaxRune):
			return p + string(r+1), true
		case r == 0xD7FF:
			return p + string(rune(0xE000)), true
		}
		// r is U+10FFFF: drop it and bump the previous code point.
	}
	return "", false
}

func encodeCursor(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(c string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		return fmt.Errorf("cursor %q: %w", c, core.ErrInvalid)
	}
	return nil
}

// ---- deletes ----

// DeleteComponent implements core.ComponentService: it deletes the component
// and its assets and releases their blob references.
func (s *Service) DeleteComponent(ctx context.Context, repo *core.Repository, id string) error {
	if repo == nil || repo.Type == core.RepoGroup {
		return fmt.Errorf("delete component: not a hosted or proxy repository: %w", core.ErrInvalid)
	}
	if err := s.authorize(ctx, core.ActionDelete, repo, "component.delete", "component:"+repo.Name+"/"+id); err != nil {
		return err
	}
	if !core.IsUUID(id) || !core.IsUUID(repo.ID) {
		return fmt.Errorf("component %q: %w", id, core.ErrNotFound)
	}
	var comp *core.Component
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		storeID, err := lockRepo(ctx, tx, repo)
		if err != nil {
			return err
		}
		comp, err = scanComponent(tx.QueryRow(ctx, `SELECT `+componentCols+`
  FROM components c WHERE c.id = $1 AND c.repo_id = $2 FOR UPDATE`, id, repo.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("component %q: %w", id, core.ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("delete component %q: %w", id, err)
		}
		refs := refDeltas{}
		if err := deleteAssetsWhere(ctx, tx, refs, `
DELETE FROM assets WHERE id IN (SELECT id FROM assets WHERE component_id = $1 ORDER BY path FOR UPDATE)
RETURNING blob_digest`, id); err != nil {
			return fmt.Errorf("delete component %q assets: %w", id, err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM components WHERE id = $1`, id); err != nil {
			return fmt.Errorf("delete component %q: %w", id, err)
		}
		_, err = refs.apply(ctx, tx, storeID)
		return err
	})
	if err != nil {
		if !errors.Is(err, core.ErrNotFound) {
			s.record(ctx, "component.delete", "component:"+repo.Name+"/"+id, core.OutcomeError, map[string]any{"error": err.Error()})
		}
		return err
	}
	comp.Repository, comp.Format = repo.Name, repo.Format
	target := componentTarget(repo, comp)
	s.record(ctx, "component.delete", target, core.OutcomeSuccess, map[string]any{"id": id})
	s.emit(ctx, core.EventComponentDeleted, repo, target, comp)
	return nil
}

func deleteAssetsWhere(ctx context.Context, tx pgx.Tx, refs refDeltas, sql string, args ...any) error {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	digests, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, d := range digests {
		refs.add(core.Digest(d), 0, -1)
	}
	return nil
}

// DeleteAsset implements core.ComponentService. When the asset was the last
// one of its component, the component is deleted too (component.deleted).
func (s *Service) DeleteAsset(ctx context.Context, repo *core.Repository, path string) error {
	if repo == nil || repo.Type == core.RepoGroup {
		return fmt.Errorf("delete asset: not a hosted or proxy repository: %w", core.ErrInvalid)
	}
	p := core.CleanPath(path)
	target := "asset:" + repo.Name + "/" + p
	if err := s.authorize(ctx, core.ActionDelete, repo, "asset.delete", target); err != nil {
		return err
	}
	if !core.IsUUID(repo.ID) || p == "" {
		return fmt.Errorf("asset %q: %w", p, core.ErrNotFound)
	}
	var orphan *core.Component
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		storeID, err := lockRepo(ctx, tx, repo)
		if err != nil {
			return err
		}
		// Respect the lock order: component before asset.
		var compID string
		err = tx.QueryRow(ctx, `SELECT coalesce(component_id::text, '') FROM assets WHERE repo_id = $1 AND path = $2`,
			repo.ID, p).Scan(&compID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("asset %q: %w", p, core.ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("delete asset %q: %w", p, err)
		}
		if compID != "" {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM components WHERE id = $1 FOR UPDATE`, compID); err != nil {
				return fmt.Errorf("delete asset %q: %w", p, err)
			}
		}
		var digest, gotComp string
		err = tx.QueryRow(ctx, `DELETE FROM assets WHERE repo_id = $1 AND path = $2
RETURNING blob_digest, coalesce(component_id::text, '')`, repo.ID, p).Scan(&digest, &gotComp)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("asset %q: %w", p, core.ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("delete asset %q: %w", p, err)
		}
		refs := refDeltas{}
		refs.add(core.Digest(digest), 0, -1)
		if gotComp != "" && gotComp == compID {
			c, err := scanComponent(tx.QueryRow(ctx, `
DELETE FROM components c WHERE c.id = $1 AND NOT EXISTS (SELECT 1 FROM assets WHERE component_id = $1)
RETURNING `+componentCols, compID))
			switch {
			case err == nil:
				orphan = c
			case !errors.Is(err, pgx.ErrNoRows):
				return fmt.Errorf("delete asset %q: %w", p, err)
			}
		}
		_, err = refs.apply(ctx, tx, storeID)
		return err
	})
	if err != nil {
		if !errors.Is(err, core.ErrNotFound) {
			s.record(ctx, "asset.delete", target, core.OutcomeError, map[string]any{"error": err.Error()})
		}
		return err
	}
	s.record(ctx, "asset.delete", target, core.OutcomeSuccess, nil)
	s.emitAssets(ctx, core.EventAssetDeleted, repo, []string{p})
	if orphan != nil {
		orphan.Repository, orphan.Format = repo.Name, repo.Format
		ct := componentTarget(repo, orphan)
		s.record(ctx, "component.delete", ct, core.OutcomeSuccess, map[string]any{"id": orphan.ID, "reason": "last asset deleted"})
		s.emit(ctx, core.EventComponentDeleted, repo, ct, orphan)
	}
	return nil
}

// ---- downloads ----

// RecordDownload implements core.ComponentService. It only buffers; a
// background loop adds the counts to assets and components every
// FlushInterval (or sooner when MaxPending assets are buffered).
func (s *Service) RecordDownload(_ context.Context, asset *core.Asset) {
	if asset == nil || !core.IsUUID(asset.ID) {
		return
	}
	now := time.Now().UTC()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	d := s.pending[asset.ID]
	if d == nil {
		if len(s.pending) >= s.opts.MaxBuffered {
			// Flushes are failing: memory stays bounded, the count is lost.
			s.dropped++
			s.mu.Unlock()
			return
		}
		d = &download{componentID: asset.ComponentID}
		s.pending[asset.ID] = d
	}
	d.n++
	d.last = now
	full := len(s.pending) >= s.opts.MaxPending
	s.mu.Unlock()
	if full {
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
}

func (s *Service) flushLoop() {
	defer close(s.stopped)
	t := time.NewTicker(s.opts.FlushInterval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		case <-s.kick:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := s.FlushDownloads(ctx); err != nil {
			s.log.Warn("flush download statistics", "error", err)
		}
		cancel()
	}
}

// FlushDownloads writes buffered download statistics now. On failure the
// counts are kept for the next attempt, up to Options.MaxBuffered assets.
//
// The transaction locks components before assets, each in id order, like
// every other writer of both tables (publish and the deletes lock the
// component first): the opposite order deadlocks against a concurrent
// delete or publish of the same component (SQLSTATE 40P01).
func (s *Service) FlushDownloads(ctx context.Context) error {
	s.mu.Lock()
	batch := s.pending
	s.pending = map[string]*download{}
	dropped := s.dropped
	s.dropped = 0
	s.mu.Unlock()
	if dropped > 0 {
		s.log.Warn("download statistics dropped: too many assets buffered while flushes fail",
			"dropped_downloads", dropped, "max_buffered_assets", s.opts.MaxBuffered)
	}
	if len(batch) == 0 {
		return nil
	}
	assetIDs := slices.Sorted(maps.Keys(batch))
	counts := make([]int64, 0, len(batch))
	lasts := make([]time.Time, 0, len(batch))
	comps := map[string]*download{}
	for _, id := range assetIDs {
		d := batch[id]
		counts = append(counts, d.n)
		lasts = append(lasts, d.last)
		if core.IsUUID(d.componentID) {
			c := comps[d.componentID]
			if c == nil {
				c = &download{}
				comps[d.componentID] = c
			}
			c.n += d.n
			if d.last.After(c.last) {
				c.last = d.last
			}
		}
	}
	compIDs := slices.Sorted(maps.Keys(comps))
	compCounts := make([]int64, 0, len(comps))
	compLasts := make([]time.Time, 0, len(comps))
	for _, id := range compIDs {
		compCounts = append(compCounts, comps[id].n)
		compLasts = append(compLasts, comps[id].last)
	}
	// The counters live in component_downloads and asset_downloads: a
	// download does not rewrite the component and asset rows (and every
	// index on them). Asset counters come first, then component counters,
	// the order a delete reaches them (assets, then their component, each
	// cascading to its counters), and rows in id order within each, so
	// flushes and deletes on any node wait for each other, not deadlock.
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// An asset's row is made by its first download; assets deleted
		// meanwhile are skipped (the join finds no asset).
		if _, err := tx.Exec(ctx, `
INSERT INTO asset_downloads AS ad (asset_id, repo_id, download_count, last_downloaded_at)
SELECT a.id, a.repo_id, d.n, d.at
  FROM unnest($1::uuid[], $2::bigint[], $3::timestamptz[]) AS d(id, n, at)
  JOIN assets a ON a.id = d.id
 ORDER BY a.id
ON CONFLICT (asset_id) DO UPDATE SET download_count = ad.download_count + EXCLUDED.download_count,
       last_downloaded_at = greatest(ad.last_downloaded_at, EXCLUDED.last_downloaded_at)`, assetIDs, counts, lasts); err != nil {
			return err
		}
		if len(compIDs) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `
SELECT 1 FROM component_downloads WHERE component_id = ANY($1::uuid[]) ORDER BY component_id FOR UPDATE`, compIDs); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
UPDATE component_downloads c SET download_count = c.download_count + d.n,
       last_downloaded_at = greatest(c.last_downloaded_at, d.at)
  FROM unnest($1::uuid[], $2::bigint[], $3::timestamptz[]) AS d(id, n, at)
 WHERE c.component_id = d.id`, compIDs, compCounts, compLasts)
		return err
	})
	if err != nil {
		s.requeue(batch)
		return fmt.Errorf("flush downloads: %w", err)
	}
	return nil
}

// requeue puts the counts of a failed flush back for the next attempt.
// Assets beyond MaxBuffered are dropped and counted.
func (s *Service) requeue(batch map[string]*download) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, d := range batch {
		if cur := s.pending[id]; cur != nil {
			cur.n += d.n
			if d.last.After(cur.last) {
				cur.last = d.last
			}
		} else if len(s.pending) < s.opts.MaxBuffered {
			s.pending[id] = d
		} else {
			s.dropped += d.n
		}
	}
}

// Close stops the flusher and writes the remaining download statistics.
// Downloads recorded after Close are dropped. Close is idempotent.
func (s *Service) Close() error {
	var err error
	s.close.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		close(s.done)
		<-s.stopped
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = s.FlushDownloads(ctx)
	})
	return err
}

// ---- helpers ----

func (s *Service) authorize(ctx context.Context, action core.Action, repo *core.Repository, auditAction, target string) error {
	if s.opts.AuthZ == nil {
		return nil
	}
	err := s.opts.AuthZ.Authorize(ctx, core.PrincipalFrom(ctx), action, core.RepoResource(repo.Name))
	if err != nil {
		s.record(ctx, auditAction, target, core.OutcomeDenied, nil)
	}
	return err
}

func (s *Service) record(ctx context.Context, action, target, outcome string, details map[string]any) {
	if s.opts.Audit == nil {
		return
	}
	if err := s.opts.Audit.Record(ctx, core.AuditEvent{Action: action, Target: target, Outcome: outcome, Details: details}); err != nil {
		s.log.WarnContext(ctx, "audit record failed", "action", action, "target", target, "error", err)
	}
}

func (s *Service) emit(ctx context.Context, typ string, repo *core.Repository, subject string, c *core.Component) {
	if s.opts.Events == nil && s.opts.Notifier == nil {
		return
	}
	data, _ := json.Marshal(c)
	e := core.Event{Type: typ, At: time.Now().UTC(), Actor: core.PrincipalFrom(ctx).Name, Repository: repo.Name, Subject: subject, Data: data}
	if s.opts.Events != nil {
		if err := s.opts.Events.Publish(ctx, e); err != nil {
			s.log.WarnContext(ctx, "publish event failed", "type", typ, "subject", subject, "error", err)
		}
	}
	if s.opts.Notifier != nil {
		s.opts.Notifier.Notify(ctx, e)
	}
}

// emitAssets publishes an asset-level event (see core.EventAssetPublished).
func (s *Service) emitAssets(ctx context.Context, typ string, repo *core.Repository, paths []string) {
	if s.opts.Events == nil || len(paths) == 0 {
		return
	}
	data, _ := json.Marshal(map[string][]string{"paths": paths})
	e := core.Event{Type: typ, At: time.Now().UTC(), Actor: core.PrincipalFrom(ctx).Name, Repository: repo.Name, Subject: paths[0], Data: data}
	if err := s.opts.Events.Publish(ctx, e); err != nil {
		s.log.WarnContext(ctx, "publish event failed", "type", typ, "subject", paths[0], "error", err)
	}
}

func mapErr(what string, err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			return fmt.Errorf("%s: %w", what, core.ErrAlreadyExists)
		case "23503", "23514", "22P02":
			return fmt.Errorf("%s: %s: %w", what, pg.Message, core.ErrInvalid)
		}
	}
	return fmt.Errorf("%s: %w", what, err)
}

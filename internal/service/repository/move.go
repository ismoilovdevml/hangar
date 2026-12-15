package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// MovePinWindow is how long an unreferenced blob row the mover recorded
// keeps its bytes safe from blob GC for a move: half the shortest grace
// period GC accepts (storage.gc.grace_period, at least a day), so a move
// of a large repository does not have to finish within an hour.
const MovePinWindow = 12 * time.Hour

// moveLock serializes blob store moves: a move locks blob rows of two
// stores, and two moves in opposite directions could otherwise wait on each
// other.
const moveLock = `SELECT pg_advisory_xact_lock(hashtextextended('hangar.blob_store_move', 0))`

// BlobRef is one blob the assets of a repository point at.
type BlobRef struct {
	Digest core.Digest
	Size   int64
}

// RepositoryBlobs lists the blobs repository id's assets reference, in
// digest order after after, at most limit.
func (s *Service) RepositoryBlobs(ctx context.Context, id string, after core.Digest, limit int) ([]BlobRef, error) {
	rows, err := s.pool.Query(ctx, `
SELECT blob_digest, max(size) FROM assets WHERE repo_id = $1 AND blob_digest > $2
 GROUP BY blob_digest ORDER BY blob_digest LIMIT $3`, id, string(after), limit)
	if err != nil {
		return nil, fmt.Errorf("blobs of repository: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (BlobRef, error) {
		var b BlobRef
		var d string
		err := r.Scan(&d, &b.Size)
		b.Digest = core.Digest(d)
		return b, err
	})
}

// MissingBlobsError is returned by MoveBlobStore when the target store has
// no row for blobs the repository references: content published while the
// move copied, or copies blob GC collected meanwhile. Copy them and call
// MoveBlobStore again.
type MissingBlobsError struct {
	Digests []core.Digest
}

func (e *MissingBlobsError) Error() string {
	return fmt.Sprintf("%d blobs are not in the target store yet", len(e.Digests))
}

// Unwrap makes the error a conflict (409): the repository changed under the move.
func (e *MissingBlobsError) Unwrap() error { return core.ErrAlreadyExists }

// MoveBlobStore points repository name at blob store target, whose bytes
// and blobs rows the caller has copied (see internal/tasks/blobmove). In
// one transaction that holds the repository row, so that publishes to it
// wait and every publish under way has finished, it checks that the target
// has every blob the repository references, moves the references from the
// old store's rows to the target's (the old ones reaching zero become
// garbage for blob GC), and switches the repository. A publish whose blobs
// were checked in the old store before the switch then fails with
// "changed blob store during the publish", and its client retries.
//
// It returns *MissingBlobsError when the target lacks blobs, and nil without
// a change when the repository already uses target.
func (s *Service) MoveBlobStore(ctx context.Context, name, target string) error {
	if err := s.authorize(ctx, "repository.move_blob_store", name); err != nil {
		return err
	}
	var from string
	var refs int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id, typ string
		var fromID *string
		var fromName *string
		err := tx.QueryRow(ctx, `
SELECT r.id::text, r.type, r.blob_store_id::text, bs.name
  FROM repositories r LEFT JOIN blob_stores bs ON bs.id = r.blob_store_id
 WHERE r.name = $1 FOR UPDATE OF r`, name).Scan(&id, &typ, &fromID, &fromName)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("repository %q: %w", name, core.ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("move repository %q: %w", name, err)
		}
		if typ == string(core.RepoGroup) || fromID == nil {
			return fmt.Errorf("repository %q has no blob store of its own: %w", name, core.ErrInvalid)
		}
		from = *fromName
		if from == target {
			return nil
		}
		var toID string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM blob_stores WHERE name = $1`, target).Scan(&toID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("blob store %q: %w", target, core.ErrNotFound)
			}
			return fmt.Errorf("blob store %q: %w", target, err)
		}
		if _, err := tx.Exec(ctx, moveLock); err != nil {
			return fmt.Errorf("move repository %q: %w", name, err)
		}
		// The target's rows, locked in digest order like publishes lock
		// theirs; a row blob GC is deleting is waited for and then missing.
		// An unreferenced row recorded longer ago than MovePinWindow counts
		// as missing too: blob GC may come for its bytes. The mover checks
		// the bytes again and records it anew.
		held := map[string]bool{}
		rows, err := tx.Query(ctx, `
SELECT b.digest FROM blobs b
 WHERE b.store_id = $2 AND b.digest IN (SELECT DISTINCT blob_digest FROM assets WHERE repo_id = $1)
 ORDER BY b.digest FOR UPDATE`, id, toID)
		if err != nil {
			return fmt.Errorf("move repository %q: lock target blobs: %w", name, err)
		}
		if _, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return fmt.Errorf("move repository %q: lock target blobs: %w", name, err)
		}
		rows, err = tx.Query(ctx, `
SELECT digest FROM blobs
 WHERE store_id = $2 AND digest IN (SELECT DISTINCT blob_digest FROM assets WHERE repo_id = $1)
   AND (ref_count > 0 OR coalesce(soft_deleted_at, created_at) > now() - make_interval(secs => $3))`, id, toID, MovePinWindow.Seconds())
		if err != nil {
			return fmt.Errorf("move repository %q: %w", name, err)
		}
		digests, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("move repository %q: %w", name, err)
		}
		for _, d := range digests {
			held[d] = true
		}
		rows, err = tx.Query(ctx, `SELECT DISTINCT blob_digest FROM assets WHERE repo_id = $1 ORDER BY 1`, id)
		if err != nil {
			return fmt.Errorf("move repository %q: %w", name, err)
		}
		all, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("move repository %q: %w", name, err)
		}
		refs = len(all)
		var missing []string
		for _, d := range all {
			if !held[d] {
				missing = append(missing, d)
			}
		}
		if len(missing) > 0 {
			e := &MissingBlobsError{}
			for _, d := range missing {
				e.Digests = append(e.Digests, core.Digest(d))
			}
			return e
		}
		if _, err := tx.Exec(ctx, `
SELECT b.digest FROM blobs b
 WHERE b.store_id = $2 AND b.digest IN (SELECT DISTINCT blob_digest FROM assets WHERE repo_id = $1)
 ORDER BY b.digest FOR UPDATE`, id, *fromID); err != nil {
			return fmt.Errorf("move repository %q: lock source blobs: %w", name, err)
		}
		if _, err := tx.Exec(ctx, `
WITH refs AS (SELECT blob_digest AS digest, count(*) AS n FROM assets WHERE repo_id = $1 GROUP BY blob_digest)
UPDATE blobs b SET ref_count = b.ref_count + refs.n, soft_deleted_at = NULL
  FROM refs WHERE b.store_id = $2 AND b.digest = refs.digest`, id, toID); err != nil {
			return fmt.Errorf("move repository %q: add references: %w", name, err)
		}
		if _, err := tx.Exec(ctx, `
WITH refs AS (SELECT blob_digest AS digest, count(*) AS n FROM assets WHERE repo_id = $1 GROUP BY blob_digest)
UPDATE blobs b
   SET ref_count = greatest(b.ref_count - refs.n, 0),
       soft_deleted_at = CASE WHEN b.ref_count - refs.n <= 0 THEN coalesce(b.soft_deleted_at, now())
                              ELSE b.soft_deleted_at END
  FROM refs WHERE b.store_id = $2 AND b.digest = refs.digest`, id, *fromID); err != nil {
			return fmt.Errorf("move repository %q: drop references: %w", name, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE repositories SET blob_store_id = $2, updated_at = now() WHERE id = $1`, id, toID); err != nil {
			return fmt.Errorf("move repository %q: %w", name, err)
		}
		return nil
	})
	var missing *MissingBlobsError
	switch {
	case errors.As(err, &missing):
		return err
	case err != nil:
		if !errors.Is(err, core.ErrNotFound) && !errors.Is(err, core.ErrForbidden) {
			s.record(ctx, "repository.move_blob_store", name, core.OutcomeError, map[string]any{"error": err.Error()})
		}
		return err
	case from == target:
		return nil
	}
	s.cache.invalidate()
	out, err := s.get(ctx, name)
	if err != nil {
		return err
	}
	s.record(ctx, "repository.move_blob_store", name, core.OutcomeSuccess,
		map[string]any{"from": from, "to": target, "blobs": refs})
	s.publish(ctx, core.EventRepositoryUpdated, out)
	return nil
}

// IsMissingBlobs reports whether err is a *MissingBlobsError, and returns it.
func IsMissingBlobs(err error) (*MissingBlobsError, bool) {
	var m *MissingBlobsError
	ok := errors.As(err, &m)
	return m, ok
}

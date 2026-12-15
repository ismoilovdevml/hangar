package component_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
)

// A publish whose blobs were checked in the repository's store before the
// repository moved to another store (POST /blob-stores/{name}/move-repositories)
// fails instead of referencing blobs the new store may not have.
func TestPublishAcrossStoreMoveFails(t *testing.T) {
	f := newFixture(t)
	pgtest.AddBlobStore(t, f.pool, "other", "fs", nil)
	repo := f.repo(t, "raw-moving", core.RepoHosted, core.WriteAllow)
	d := f.blob(t, "content")
	component.SetAfterBlobCheck(f.svc, func() {
		if _, err := f.pool.Exec(context.Background(),
			`UPDATE repositories SET blob_store_id = (SELECT id FROM blob_stores WHERE name = 'other') WHERE id = $1`, repo.ID); err != nil {
			t.Error(err)
		}
	})
	_, _, err := f.svc.Publish(f.ctx, repo, core.PublishRequest{Assets: []*core.Asset{{Path: "a.bin", Kind: core.AssetContent, BlobDigest: d, Size: 7}}})
	if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "changed blob store during the publish") {
		t.Fatalf("publish across a store move: %v", err)
	}
	if _, err := f.svc.GetAsset(context.Background(), repo.ID, "a.bin"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("asset after the failed publish: %v", err)
	}
}

// namedStores keeps one in-memory store per blob store name.
type namedStores map[string]*coretest.MemBlobStore

func (n namedStores) ForRepository(_ context.Context, repo *core.Repository) (core.BlobStore, error) {
	s, ok := n[repo.BlobStore]
	if !ok {
		return nil, core.ErrNotFound
	}
	return s, nil
}

// A node whose cached repository predates a move to another store wrote
// the bytes into the old store: the publish fails instead of recording
// assets in the new store, where their bytes are not.
func TestPublishFromStaleRepository(t *testing.T) {
	stores := namedStores{"default": coretest.NewMemBlobStore(), "other": coretest.NewMemBlobStore()}
	f := newFixture(t, func(o *component.Options) { o.Blobs = stores })
	pgtest.AddBlobStore(t, f.pool, "other", "fs", nil)
	stale := f.repo(t, "raw-moved", core.RepoHosted, core.WriteAllow)
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE repositories SET blob_store_id = (SELECT id FROM blob_stores WHERE name = 'other') WHERE id = $1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	d, n, err := stores["default"].Put(context.Background(), strings.NewReader("bytes in the old store"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = f.svc.Publish(f.ctx, stale, core.PublishRequest{Assets: []*core.Asset{{Path: "a.bin", Kind: core.AssetContent, BlobDigest: d, Size: n}}})
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("publish of bytes left in the old store: %v", err)
	}
	// With the bytes in the store the repository is on, it succeeds.
	if _, _, err := stores["other"].Put(context.Background(), strings.NewReader("bytes in the old store")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Publish(f.ctx, stale, core.PublishRequest{Assets: []*core.Asset{{Path: "a.bin", Kind: core.AssetContent, BlobDigest: d, Size: n}}}); err != nil {
		t.Fatal(err)
	}
}

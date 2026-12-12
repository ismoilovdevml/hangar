package component_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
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

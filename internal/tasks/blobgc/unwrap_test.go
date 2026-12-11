package blobgc

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/storage/blobcache"
	"github.com/ismoilovdevml/hangar/internal/storage/fs"
)

// With the per-node blob cache in front of a store, GC still reaches the
// driver: it cleans stale temporary uploads and walks the blobs.
func TestThroughTheBlobCache(t *testing.T) {
	store, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache, err := blobcache.New(t.TempDir(), 64<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := cache.Wrap(store)
	if _, ok := WalkerFor(wrapped); !ok {
		t.Fatal("no walker through the blob cache")
	}
	stale := filepath.Join(store.Root(), "tmp", "upload-stale")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(stale, old, old)
	n, err := cleanTemp(context.Background(), wrapped, time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("temp cleanup through the cache: %d, %v", n, err)
	}
}

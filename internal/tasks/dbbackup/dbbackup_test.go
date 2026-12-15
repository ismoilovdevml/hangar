package dbbackup_test

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/repository"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
	"github.com/ismoilovdevml/hangar/internal/tasks/dbbackup"
)

func TestParse(t *testing.T) {
	if c, err := dbbackup.Parse(json.RawMessage(`{"repository":"backups"}`)); err != nil || c.Keep != 7 {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	for _, raw := range []string{`{}`, `{"repository":"Bad Name"}`, `{"repository":"backups","keep":-1}`, `{"repository":"backups","keep":5000}`, `[`} {
		if _, err := dbbackup.Parse(json.RawMessage(raw)); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// Each run stores a backup in the raw repository and keeps the newest.
func TestRun(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.Pool(t)
	pgtest.AddBlobStore(t, pool, coretest.DefaultBlobStore, "fs", nil)
	env := coretest.NewEnv(t)
	repos := repository.New(pool, repository.Options{})
	comps := component.New(pool, component.Options{AuthZ: env.AuthZ, Audit: env.Audit, Events: env.Events,
		Blobs: coretest.SingleStore{Store: env.Blob}, FlushInterval: time.Hour})
	t.Cleanup(func() { _ = comps.Close() })
	for _, r := range []*core.Repository{
		{Name: "backups", Format: "raw", Type: core.RepoHosted, BlobStore: coretest.DefaultBlobStore, Online: true},
		{Name: "npm-hosted", Format: "npm", Type: core.RepoHosted, BlobStore: coretest.DefaultBlobStore, Online: true},
		{Name: "public-raw", Format: "raw", Type: core.RepoHosted, BlobStore: coretest.DefaultBlobStore, Online: true,
			Config: core.RepoConfig{AnonymousRead: true}},
	} {
		if _, err := repos.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	b := dbbackup.New(pool, repos, comps, coretest.SingleStore{Store: env.Blob}, nil, "test", nil, nil)
	env.AuthZ.Grant("alice", "repo:*:read", "repo:*:write", "repo:*:delete")
	sys := coretest.AsUser(ctx, "alice")

	plain := false
	if _, err := b.Run(sys, dbbackup.Config{Repository: "public-raw", Encrypt: &plain}, nil); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("backup into an anonymously readable repository: %v", err)
	}
	var last *dbbackup.Result
	for i := range 3 {
		res, err := b.Run(sys, dbbackup.Config{Repository: "backups", Keep: 2, Encrypt: &plain}, nil)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if res.Tables < 20 || res.SchemaVersion == 0 || !strings.HasPrefix(res.Path, "hangar-db/hangar-db-") {
			t.Fatalf("result %+v", res)
		}
		last = res
		time.Sleep(1100 * time.Millisecond) // backup names have a one-second resolution
	}
	repo, _ := repos.Get(ctx, "backups")
	page, err := comps.ListAssets(ctx, core.AssetQuery{RepositoryID: repo.ID, PathPrefix: "hangar-db/", Limit: 10})
	if err != nil || len(page.Items) != 2 || page.Items[1].Path != last.Path {
		t.Fatalf("kept %+v %v, want the 2 newest ending with %s", page.Items, err, last.Path)
	}
	rc, err := env.Blob.Get(ctx, page.Items[1].BlobDigest)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	gz, err := gzip.NewReader(rc)
	if err != nil {
		t.Fatal(err)
	}
	if hdr, err := tar.NewReader(gz).Next(); err != nil || hdr.Name != "MANIFEST.json" {
		t.Fatalf("archive starts with %+v %v", hdr, err)
	}

	// Encrypted (the default) needs the server's key.
	if _, err := b.Run(sys, dbbackup.Config{Repository: "backups"}, nil); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("encrypted backup without a key: %v", err)
	}
	secret := make([]byte, 32)
	enc := dbbackup.New(pool, repos, comps, coretest.SingleStore{Store: env.Blob}, nil, "test", secret, nil)
	res, err := enc.Run(sys, dbbackup.Config{Repository: "backups", Keep: 5}, nil)
	if err != nil || !res.Encrypted || !strings.HasSuffix(res.Path, ".tar.gz.enc") {
		t.Fatalf("encrypted backup %+v %v", res, err)
	}
	if _, err := b.Run(sys, dbbackup.Config{Repository: "npm-hosted", Keep: 1, Encrypt: &plain}, nil); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("backup into an npm repository: %v", err)
	}
}

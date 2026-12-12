package component_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// A hosted repository with a quota refuses the publish that would take it
// over; replacing a file with a smaller one and deleting free room.
func TestPublishQuota(t *testing.T) {
	f := newFixture(t)
	r := f.repo(t, "raw-team", core.RepoHosted, core.WriteAllow)
	r.Config.Hosted.QuotaBytes = 100
	put := func(path string, size int) error {
		d := f.blob(t, strings.Repeat(path[:1], size))
		_, _, err := f.svc.Publish(f.ctx, r, core.PublishRequest{
			Assets: []*core.Asset{{Path: path, BlobDigest: d, Size: int64(size), Kind: core.AssetContent}}})
		return err
	}
	if err := put("a.bin", 60); err != nil {
		t.Fatal(err)
	}
	err := put("b.bin", 50)
	if !errors.Is(err, core.ErrQuotaExceeded) || core.HTTPStatus(err) != 507 || !strings.Contains(err.Error(), "60 B of 100 B used") {
		t.Fatalf("over the quota = %v", err)
	}
	if _, err := f.svc.GetAsset(context.Background(), r.ID, "b.bin"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("refused file was stored: %v", err)
	}
	if err := put("c.bin", 40); err != nil {
		t.Fatalf("up to the quota: %v", err)
	}
	// Replacing a file with a smaller one is allowed even when full.
	if err := put("a.bin", 10); err != nil {
		t.Fatalf("shrinking a file: %v", err)
	}
	if err := put("d.bin", 50); err != nil {
		t.Fatalf("after shrinking: %v", err)
	}
	// Writers ask before storing: 100 - 10 - 40 - 50 = 0 left.
	if room, err := core.QuotaRoom(f.ctx, f.svc, r); err != nil || room != 0 {
		t.Fatalf("room = %d, %v", room, err)
	}
	if err := core.CheckQuota(f.ctx, f.svc, r, 1); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("check over the quota = %v", err)
	}
	// Repositories without a quota are not limited.
	free := f.repo(t, "raw-free", core.RepoHosted, core.WriteAllow)
	d := f.blob(t, strings.Repeat("y", 500))
	if _, _, err := f.svc.Publish(f.ctx, free, core.PublishRequest{Assets: []*core.Asset{{Path: "big.bin", BlobDigest: d, Size: 500}}}); err != nil {
		t.Fatal(err)
	}
	if room, err := core.QuotaRoom(f.ctx, f.svc, free); err != nil || room != -1 {
		t.Fatalf("room without a quota = %d, %v", room, err)
	}
	// A negative quota is invalid.
	bad := &core.Repository{Name: "raw-bad", Format: "raw", Type: core.RepoHosted, Config: core.RepoConfig{Hosted: &core.HostedConfig{QuotaBytes: -1}}}
	if err := bad.Validate(); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("negative quota: %v", err)
	}
}

// A project's quota caps what its repositories store together.
func TestPublishProjectQuota(t *testing.T) {
	f := newFixture(t)
	a := f.repo(t, "team-a", core.RepoHosted, core.WriteAllow)
	b := f.repo(t, "team-b", core.RepoHosted, core.WriteAllow)
	other := f.repo(t, "other", core.RepoHosted, core.WriteAllow)
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO projects (name, repositories, quota_bytes) VALUES ('team', '{team-*}', 100)`); err != nil {
		t.Fatal(err)
	}
	put := func(r *core.Repository, path string, size int) error {
		d := f.blob(t, strings.Repeat(path[:1], size))
		_, _, err := f.svc.Publish(f.ctx, r, core.PublishRequest{
			Assets: []*core.Asset{{Path: path, BlobDigest: d, Size: int64(size), Kind: core.AssetContent}}})
		return err
	}
	if err := put(a, "a.bin", 60); err != nil {
		t.Fatal(err)
	}
	if room, err := core.QuotaRoom(f.ctx, f.svc, b); err != nil || room != 40 {
		t.Fatalf("room in team-b = %d, %v", room, err)
	}
	err := put(b, "b.bin", 50)
	if !errors.Is(err, core.ErrQuotaExceeded) || !strings.Contains(err.Error(), "project team has 60 B of 100 B used") {
		t.Fatalf("over the project quota = %v", err)
	}
	if err := put(b, "c.bin", 40); err != nil {
		t.Fatalf("up to the project quota: %v", err)
	}
	// Repositories outside the project are not counted or limited.
	if err := put(other, "o.bin", 500); err != nil {
		t.Fatal(err)
	}
	// The repository's own quota still applies, whichever is smaller.
	if _, err := f.pool.Exec(context.Background(), `UPDATE projects SET quota_bytes = 1000`); err != nil {
		t.Fatal(err)
	}
	a.Config.Hosted.QuotaBytes = 70
	if room, err := core.QuotaRoom(f.ctx, f.svc, a); err != nil || room != 10 {
		t.Fatalf("room under both quotas = %d, %v", room, err)
	}
}

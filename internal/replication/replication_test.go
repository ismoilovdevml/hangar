package replication_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/replication"
	"github.com/ismoilovdevml/hangar/internal/secrets"
	"github.com/ismoilovdevml/hangar/internal/service/bundle"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/repository"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
)

type stores map[string]*coretest.MemBlobStore

func (s stores) ForRepository(_ context.Context, r *core.Repository) (core.BlobStore, error) {
	if b, ok := s[r.BlobStore]; ok {
		return b, nil
	}
	return nil, fmt.Errorf("store %q: %w", r.BlobStore, core.ErrNotFound)
}

// site is one Hangar's repositories, components and bundles over its own
// database schema.
type site struct {
	pool   *pgxpool.Pool
	repos  *repository.Service
	comps  *component.Service
	stores stores
	bundle *bundle.Service
	authz  *coretest.AuthZ
}

func newSite(t *testing.T) *site {
	t.Helper()
	pool := pgtest.Pool(t)
	pgtest.AddBlobStore(t, pool, "default", "fs", nil)
	s := &site{pool: pool, repos: repository.New(pool, repository.Options{}), stores: stores{"default": coretest.NewMemBlobStore()}, authz: coretest.NewAuthZ()}
	s.authz.Grant("dev", "repo:*:read", "repo:*:write")
	s.authz.Grant("system", "repo:*:read", "repo:*:write", "system:cluster:admin")
	s.comps = component.New(pool, component.Options{AuthZ: s.authz, Events: coretest.NewEventBus(), Blobs: s.stores, FlushInterval: time.Hour})
	t.Cleanup(func() { _ = s.comps.Close() })
	s.bundle = bundle.New(bundle.Options{Repos: s.repos, Components: s.comps, Blobs: s.stores, AuthZ: s.authz,
		Deps: core.Deps{Repos: s.repos, Components: s.comps, Blobs: s.stores}})
	return s
}

func (s *site) repo(t *testing.T, name string) *core.Repository {
	t.Helper()
	r, err := s.repos.Create(context.Background(), &core.Repository{Name: name, Format: "raw", Type: core.RepoHosted, BlobStore: "default", Online: true,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *site) publish(t *testing.T, repo *core.Repository, name, version string) *core.Component {
	t.Helper()
	d, n, err := s.stores["default"].Put(context.Background(), strings.NewReader(name+version))
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := s.comps.Publish(coretest.AsUser(context.Background(), "dev"), repo, core.PublishRequest{
		Component: &core.Component{Name: name, Version: version},
		Assets:    []*core.Asset{{Path: name + "/" + version + "/file.bin", BlobDigest: d, Size: n, Kind: core.AssetContent}}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type allowAll struct{}

func (allowAll) ValidateRemote(context.Context, string, bool) error { return nil }

type plainClients struct{}

func (plainClients) ForUpstream(string, core.UpstreamHTTP, *core.UpstreamAuth) (*http.Client, error) {
	return &http.Client{}, nil
}

// Versions of matching hosted repositories reach the target once; a
// refusing target backs off and catches up once it answers again.
func TestReplication(t *testing.T) {
	src, dst := newSite(t), newSite(t)
	apps := src.repo(t, "raw-apps")
	other := src.repo(t, "raw-other")
	dstApps := dst.repo(t, "raw-apps")

	var down atomic.Bool
	var imports atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/repositories/"), "/bundle:import")
		if r.Method != http.MethodPost || !ok || r.Header.Get("Authorization") != "Bearer edge-token" {
			http.Error(w, `{"code":"unauthenticated"}`, http.StatusUnauthorized)
			return
		}
		if down.Load() {
			http.Error(w, `{"code":"unavailable","message":"maintenance"}`, http.StatusServiceUnavailable)
			return
		}
		res, err := dst.bundle.Import(coretest.AsUser(r.Context(), "dev"), r.Body, repo)
		if err != nil {
			http.Error(w, err.Error(), core.HTTPStatus(err))
			return
		}
		imports.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"components":%d}`, res.Components)
	}))
	t.Cleanup(target.Close)

	key := make([]byte, 32)
	_, _ = rand.Read(key)
	ring, err := secrets.NewKeyring(hex.EncodeToString(key), nil)
	if err != nil {
		t.Fatal(err)
	}
	audit := coretest.NewAuditLog()
	now := time.Now()
	clock := func() time.Time { return now }
	svc := replication.New(replication.Options{Pool: src.pool, Repos: src.repos, Bundles: src.bundle, Keyring: ring,
		AuthZ: src.authz, Audit: audit, Guard: allowAll{}, Clients: plainClients{}, Now: clock})
	admin := coretest.AsUser(context.Background(), "system")
	dev := coretest.AsUser(context.Background(), "dev")

	if _, err := svc.Create(dev, replication.TargetInput{Name: "edge", URL: target.URL, Repositories: []string{"raw-apps"}, Token: "x"}); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("create without system:cluster:admin = %v", err)
	}
	for name, in := range map[string]replication.TargetInput{
		"credentials in url": {Name: "a1", URL: "https://u:p@edge.example.com", Repositories: []string{"x"}, Token: "t"},
		"no token":           {Name: "a2", URL: target.URL, Repositories: []string{"x"}},
		"no repositories":    {Name: "a3", URL: target.URL, Token: "t"},
	} {
		if _, err := svc.Create(admin, in); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	tg, err := svc.Create(admin, replication.TargetInput{Name: "edge", URL: target.URL + "/", Repositories: []string{"raw-app*"}, Token: "edge-token"})
	if err != nil {
		t.Fatal(err)
	}
	if tg.URL != target.URL || tg.State != replication.StateInSync || tg.Kind != "edge" {
		t.Fatalf("target = %+v", tg)
	}

	for i := range 3 {
		src.publish(t, apps, "app", fmt.Sprintf("1.%d.0", i))
	}
	src.publish(t, other, "skip", "1.0.0")
	list, _ := svc.List(admin)
	if list[0].Pending != 3 || list[0].State != replication.StateLagging || list[0].LagSeconds == nil {
		t.Fatalf("before = %+v", list[0])
	}

	run := func() {
		t.Helper()
		if _, err := svc.Replicate(admin, "edge"); err != nil && !down.Load() {
			t.Fatal(err)
		}
	}
	run()
	for i := range 3 {
		if _, err := dst.comps.GetComponent(context.Background(), dstApps.ID, "", "app", fmt.Sprintf("1.%d.0", i)); err != nil {
			t.Fatalf("app 1.%d.0 not at the target: %v", i, err)
		}
	}
	list, _ = svc.List(admin)
	if list[0].Pending != 0 || list[0].State != replication.StateInSync || list[0].ObjectsToday != 3 || list[0].LastSuccess == nil {
		t.Fatalf("after = %+v", list[0])
	}
	// Nothing is sent twice.
	before := imports.Load()
	run()
	if imports.Load() != before {
		t.Errorf("a second run imported again")
	}

	// A refusing target: the error is recorded with a retry time.
	down.Store(true)
	src.publish(t, apps, "app", "2.0.0")
	if _, err := svc.Replicate(admin, "edge"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("down = %v", err)
	}
	list, _ = svc.List(admin)
	if list[0].State != replication.StateFailing || list[0].LastError == nil || list[0].RetryAt == nil || !list[0].RetryAt.After(now) {
		t.Fatalf("failing = %+v", list[0])
	}
	down.Store(false)
	if n, err := svc.Replicate(admin, "edge"); err != nil || n != 1 {
		t.Fatalf("catching up = %d, %v", n, err)
	}
	list, _ = svc.List(admin)
	if list[0].State != replication.StateInSync || list[0].LastError != nil {
		t.Fatalf("recovered = %+v", list[0])
	}

	// A target without the repository says so.
	if _, err := svc.Create(admin, replication.TargetInput{Name: "dr", Kind: "dr", URL: target.URL, Repositories: []string{"raw-other"}, Token: "edge-token"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Replicate(admin, "dr"); err == nil || !strings.Contains(err.Error(), "no repository raw-other") {
		t.Fatalf("missing repository = %v", err)
	}
	if err := svc.Delete(admin, "dr"); err != nil {
		t.Fatal(err)
	}
	if len(audit.Events(replication.AuditCreate)) != 2 {
		t.Errorf("audit = %v", audit.Events(replication.AuditCreate))
	}

	// A version whose content changed after it was sent (a moved tag, a
	// file added to a SNAPSHOT) is sent again.
	mutable, _ := src.repos.Get(context.Background(), "raw-apps")
	mutable.Config.Hosted.WritePolicy = core.WriteAllow
	if _, err := src.repos.Update(context.Background(), mutable); err != nil {
		t.Fatal(err)
	}
	dstMutable, _ := dst.repos.Get(context.Background(), "raw-apps")
	dstMutable.Config.Hosted.WritePolicy = core.WriteAllow
	if _, err := dst.repos.Update(context.Background(), dstMutable); err != nil {
		t.Fatal(err)
	}
	mutable, _ = src.repos.Get(context.Background(), "raw-apps")
	d, n, _ := src.stores["default"].Put(context.Background(), strings.NewReader("latest, moved"))
	if _, _, err := src.comps.Publish(dev, mutable, core.PublishRequest{Component: &core.Component{Name: "app", Version: "2.0.0"},
		Assets: []*core.Asset{{Path: "app/2.0.0/file.bin", BlobDigest: d, Size: n, Kind: core.AssetContent}}}); err != nil {
		t.Fatal(err)
	}
	if list, _ = svc.List(admin); list[0].Pending != 1 {
		t.Fatalf("pending after a change = %d", list[0].Pending)
	}
	if n, err := svc.Replicate(admin, "edge"); err != nil || n != 1 {
		t.Fatalf("resend after a change = %d, %v", n, err)
	}
	a, err := dst.comps.GetAsset(context.Background(), dstApps.ID, "app/2.0.0/file.bin")
	if err != nil || a.BlobDigest != d {
		t.Fatalf("the target holds %v, %v; want the changed file", a, err)
	}
	// Publishing the same bytes again changes nothing to send.
	if _, _, err := src.comps.Publish(dev, mutable, core.PublishRequest{Component: &core.Component{Name: "app", Version: "2.0.0"},
		Assets: []*core.Asset{{Path: "app/2.0.0/file.bin", BlobDigest: d, Size: n, Kind: core.AssetContent}}}); err != nil {
		t.Fatal(err)
	}
	if list, _ = svc.List(admin); list[0].Pending != 0 {
		t.Fatalf("pending after an identical publish = %d", list[0].Pending)
	}

	// A version received from the target is not sent back to it.
	if _, err := src.pool.Exec(context.Background(), `UPDATE components SET attributes = attributes || jsonb_build_object('imported_from', $1::text || ' raw-apps')
		WHERE name = 'app' AND version = '1.0.0'`, target.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := src.pool.Exec(context.Background(), `DELETE FROM replication_log`); err != nil {
		t.Fatal(err)
	}
	if list, _ = svc.List(admin); list[0].Pending != 3 {
		t.Fatalf("pending with one version from the target = %d, want 3 of 4", list[0].Pending)
	}

	// One sync of a target at a time.
	if _, err := src.pool.Exec(context.Background(), `UPDATE replication_targets SET running_until = now() + interval '1 minute' WHERE name = 'edge'`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Replicate(admin, "edge"); !errors.Is(err, replication.ErrBusy) {
		t.Fatalf("a second sync at once = %v", err)
	}
	if _, err := src.pool.Exec(context.Background(), `UPDATE replication_targets SET running_until = NULL`); err != nil {
		t.Fatal(err)
	}

	// Get and Update: a new token and repositories, the log kept; a new
	// address starts afresh.
	if g, err := svc.Get(admin, "edge"); err != nil || g.Name != "edge" {
		t.Fatalf("get = %+v, %v", g, err)
	}
	if _, err := svc.Update(dev, "edge", replication.TargetInput{URL: target.URL, Repositories: []string{"raw-apps"}}); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("update without system:cluster:admin = %v", err)
	}
	if n, err := svc.Replicate(admin, "edge"); err != nil || n != 3 {
		t.Fatalf("sync = %d, %v", n, err)
	}
	up, err := svc.Update(admin, "edge", replication.TargetInput{URL: target.URL, Repositories: []string{"raw-apps"}, Enabled: ptr(false)})
	if err != nil || up.Enabled || up.Pending != 0 {
		t.Fatalf("update = %+v, %v", up, err)
	}
	up, err = svc.Update(admin, "edge", replication.TargetInput{URL: target.URL + "/other", Repositories: []string{"raw-apps"}, Token: "new"})
	// All four: the version received from the old address is not from this one.
	if err != nil || up.Pending != 4 || up.Enabled {
		t.Fatalf("update to another address = %+v, %v", up, err)
	}
	if len(audit.Events(replication.AuditUpdate)) != 2 {
		t.Errorf("update audit = %v", audit.Events(replication.AuditUpdate))
	}
}

func ptr[T any](v T) *T { return &v }

// A target's pause windows stop scheduled syncs and its bandwidth limit
// holds a sync to its rate; an update without them keeps them.
func TestReplicationLimits(t *testing.T) {
	src, dst := newSite(t), newSite(t)
	apps := src.repo(t, "raw-apps")
	dst.repo(t, "raw-apps")
	var received atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, _ := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/repositories/"), "/bundle:import")
		body := &countingReader{r: r.Body, n: &received}
		res, err := dst.bundle.Import(coretest.AsUser(r.Context(), "dev"), body, repo)
		if err != nil {
			http.Error(w, err.Error(), core.HTTPStatus(err))
			return
		}
		_, _ = fmt.Fprintf(w, `{"components":%d}`, res.Components)
	}))
	t.Cleanup(target.Close)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	ring, _ := secrets.NewKeyring(hex.EncodeToString(key), nil)
	tash, _ := time.LoadLocation("Asia/Tashkent")
	now := time.Date(2026, 12, 17, 2, 30, 0, 0, tash)
	svc := replication.New(replication.Options{Pool: src.pool, Repos: src.repos, Bundles: src.bundle, Keyring: ring,
		AuthZ: src.authz, Audit: coretest.NewAuditLog(), Guard: allowAll{}, Clients: plainClients{}, Now: func() time.Time { return now }})
	admin := coretest.AsUser(context.Background(), "system")

	for name, in := range map[string]replication.TargetInput{
		"slow limit": {MaxBytesPerSecond: new(int64(1000))},
		"bad window": {PauseWindows: &[]replication.Window{{Start: "2am", End: "3am"}}},
		"bad zone":   {Timezone: new("Tashkent")},
	} {
		in.Name, in.URL, in.Repositories, in.Token = "x", target.URL, []string{"raw-apps"}, "t"
		if _, err := svc.Create(admin, in); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	tg, err := svc.Create(admin, replication.TargetInput{Name: "edge", URL: target.URL, Repositories: []string{"raw-apps"}, Token: "t",
		MaxBytesPerSecond: new(int64(replication.MinBytesPerSecond)),
		PauseWindows:      &[]replication.Window{{Start: "02:00", End: "03:00"}}, Timezone: new("Asia/Tashkent")})
	if err != nil {
		t.Fatal(err)
	}
	if tg.State != replication.StatePaused || tg.PausedUntil == nil || !tg.PausedUntil.Equal(time.Date(2026, 12, 17, 3, 0, 0, 0, tash)) {
		t.Fatalf("in the window: %+v", tg)
	}

	// 256 KiB to send (random: bundles are compressed).
	blob := make([]byte, 256<<10)
	_, _ = rand.Read(blob)
	d, n, err := src.stores["default"].Put(context.Background(), bytes.NewReader(blob))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := src.comps.Publish(coretest.AsUser(context.Background(), "dev"), apps, core.PublishRequest{
		Component: &core.Component{Name: "big", Version: "1.0.0"},
		Assets:    []*core.Asset{{Path: "big/1.0.0/file.bin", BlobDigest: d, Size: n, Kind: core.AssetContent}}}); err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		if err := svc.RunScheduled(admin); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if received.Load() != 0 {
		t.Fatalf("a scheduled sync ran in the pause window: %d bytes", received.Load())
	}

	// An update without the limits keeps them.
	tg, err = svc.Update(admin, "edge", replication.TargetInput{URL: target.URL, Repositories: []string{"raw-apps"}})
	if err != nil || tg.MaxBytesPerSecond != replication.MinBytesPerSecond || len(tg.PauseWindows) != 1 || tg.Timezone != "Asia/Tashkent" {
		t.Fatalf("update = %+v, %v", tg, err)
	}

	// After the window, at 64 KiB/s.
	now = time.Date(2026, 12, 17, 3, 0, 0, 0, tash)
	start := time.Now()
	run()
	took := time.Since(start)
	if received.Load() < 256<<10 {
		t.Fatalf("after the window: %d bytes received", received.Load())
	}
	if want := time.Duration(received.Load()) * time.Second / replication.MinBytesPerSecond; took < want-1500*time.Millisecond {
		t.Errorf("%d bytes at 64 KiB/s took %s, want about %s", received.Load(), took, want)
	}
	if list, _ := svc.List(admin); list[0].State != replication.StateInSync {
		t.Errorf("after = %+v", list[0])
	}
}

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

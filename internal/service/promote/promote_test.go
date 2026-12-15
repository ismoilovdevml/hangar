package promote_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/promote"
	"github.com/ismoilovdevml/hangar/internal/service/repository"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
)

// stores resolves a repository's blob store by name.
type stores map[string]*coretest.MemBlobStore

func (s stores) ForRepository(_ context.Context, r *core.Repository) (core.BlobStore, error) {
	if b, ok := s[r.BlobStore]; ok {
		return b, nil
	}
	return nil, fmt.Errorf("store %q: %w", r.BlobStore, core.ErrNotFound)
}

type findings map[string]int

func (f findings) OpenSeverities(context.Context, string) (map[string]int, error) { return f, nil }

// hooked is a format that needs an extra asset and records promotions.
type hooked struct{ promoted []string }

func (h *hooked) Name() string                               { return "hooked" }
func (h *hooked) Mount(chi.Router, core.Deps)                {}
func (h *hooked) Validate(*core.Repository) error            { return nil }
func (h *hooked) Coordinates(a *core.Asset) core.Coordinates { return core.Coordinates{Name: a.Path} }
func (h *hooked) PromotionAssets(ctx context.Context, deps core.Deps, src *core.Repository, c *core.Component) ([]*core.Asset, error) {
	a, err := deps.Components.GetAsset(ctx, src.ID, "shared/"+c.Name)
	if err != nil {
		return nil, err
	}
	return []*core.Asset{a}, nil
}
func (h *hooked) Promoted(_ context.Context, _ core.Deps, dst *core.Repository, c *core.Component) error {
	h.promoted = append(h.promoted, dst.Name+"/"+c.Name+"@"+c.Version)
	return nil
}

type fixture struct {
	pool     *pgxpool.Pool
	repos    *repository.Service
	comps    *component.Service
	stores   stores
	authz    *coretest.AuthZ
	audit    *coretest.AuditLog
	svc      *promote.Service
	findings findings
	hook     *hooked
	licenses promote.Licenses
	dev      context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := pgtest.Pool(t)
	pgtest.AddBlobStore(t, pool, "default", "fs", nil)
	pgtest.AddBlobStore(t, pool, "other", "fs", nil)
	f := &fixture{licenses: refuseNamed{}, pool: pool, repos: repository.New(pool, repository.Options{}),
		stores: stores{"default": coretest.NewMemBlobStore(), "other": coretest.NewMemBlobStore()},
		authz:  coretest.NewAuthZ(), audit: coretest.NewAuditLog(), findings: findings{}, hook: &hooked{}}
	f.authz.Grant("dev", "repo:*:read", "repo:*:write", "repo:*:delete")
	f.authz.Grant("reader", "repo:*:read")
	f.comps = component.New(pool, component.Options{AuthZ: f.authz, Audit: f.audit, Events: coretest.NewEventBus(), Blobs: f.stores, FlushInterval: time.Hour})
	t.Cleanup(func() { _ = f.comps.Close() })
	deps := core.Deps{Repos: f.repos, Components: f.comps, Blobs: f.stores}
	f.svc = promote.New(promote.Options{Repos: f.repos, Components: f.comps, Blobs: f.stores, AuthZ: f.authz, Audit: f.audit,
		Deps: deps, Findings: f.findings, Licenses: f.licenses, Formats: func(name string) (core.Format, bool) {
			if name == "hooked" {
				return f.hook, true
			}
			return nil, false
		}, Pool: f.pool})
	f.dev = coretest.AsUser(context.Background(), "dev")
	return f
}

func (f *fixture) repo(t *testing.T, name, format string, typ core.RepoType, store string) *core.Repository {
	t.Helper()
	r := &core.Repository{Name: name, Format: format, Type: typ, BlobStore: store, Online: true}
	switch typ {
	case core.RepoHosted:
		r.Config.Hosted = &core.HostedConfig{WritePolicy: core.WriteAllowOnce}
	case core.RepoProxy:
		r.Config.Proxy = &core.ProxyConfig{RemoteURL: "https://remote.example.org"}
	}
	out, err := f.repos.Create(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// publish stores a version with two files in repo and returns it.
func (f *fixture) publish(t *testing.T, repo *core.Repository, name, version string) *core.Component {
	t.Helper()
	var assets []*core.Asset
	for _, file := range []string{"a.bin", "b.bin"} {
		d, _, err := f.stores[repo.BlobStore].Put(context.Background(), strings.NewReader(name+version+file))
		if err != nil {
			t.Fatal(err)
		}
		assets = append(assets, &core.Asset{Path: name + "/" + version + "/" + file, BlobDigest: d, Kind: core.AssetContent})
	}
	c, _, err := f.comps.Publish(f.dev, repo, core.PublishRequest{
		Component: &core.Component{Name: name, Version: version, Attributes: map[string]any{"license": "MIT"}}, Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fixture) refCount(t *testing.T, d core.Digest) int64 {
	t.Helper()
	var n int64
	if err := f.pool.QueryRow(context.Background(), `SELECT coalesce(sum(ref_count), 0) FROM blobs WHERE digest = $1`, string(d)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Within one blob store a promotion copies no bytes: the target's rows
// reference the source's blobs.
func TestPromoteZeroCopy(t *testing.T) {
	f := newFixture(t)
	dev := f.repo(t, "raw-dev", "raw", core.RepoHosted, "default")
	f.repo(t, "raw-prod", "raw", core.RepoHosted, "default")
	c := f.publish(t, dev, "app", "1.0.0")
	res, err := f.svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod"})
	if err != nil {
		t.Fatal(err)
	}
	if res.BytesCopied != 0 || res.Assets != 2 || res.From != "raw-dev" || res.To != "raw-prod" ||
		res.Component.Attributes["promoted_from"] != "raw-dev" || res.Component.Attributes["license"] != "MIT" {
		t.Fatalf("result = %+v", res)
	}
	prod, _ := f.repos.Get(context.Background(), "raw-prod")
	page, err := f.comps.ListAssets(context.Background(), core.AssetQuery{RepositoryID: prod.ID, ComponentID: res.Component.ID})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("assets in prod = %v, %v", page.Items, err)
	}
	for _, a := range page.Items {
		if n := f.refCount(t, a.BlobDigest); n != 2 {
			t.Errorf("blob %s referenced %d times, want 2 (source and target)", a.Path, n)
		}
	}
	if evs := f.audit.Events(promote.AuditPromote); len(evs) != 1 || evs[0].Outcome != core.OutcomeSuccess {
		t.Errorf("audit = %+v", evs)
	}
	// Promoting the same version again is a no-op under allow_once: same bytes.
	if _, err := f.svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod"}); err != nil {
		t.Errorf("second promotion: %v", err)
	}
}

// Between stores the bytes are copied once; move removes the source copy.
func TestPromoteAcrossStoresAndMove(t *testing.T) {
	f := newFixture(t)
	dev := f.repo(t, "raw-dev", "raw", core.RepoHosted, "default")
	f.repo(t, "raw-far", "raw", core.RepoHosted, "other")
	c := f.publish(t, dev, "app", "2.0.0")
	res, err := f.svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-far", Move: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.BytesCopied != int64(len("app2.0.0a.bin")+len("app2.0.0b.bin")) || !res.Moved {
		t.Fatalf("result = %+v", res)
	}
	if _, err := f.comps.GetComponentByID(context.Background(), c.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("source version after a move: %v", err)
	}
	far, _ := f.repos.Get(context.Background(), "raw-far")
	got, err := f.comps.GetComponent(context.Background(), far.ID, "", "app", "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := f.comps.ListAssets(context.Background(), core.AssetQuery{RepositoryID: far.ID, ComponentID: got.ID})
	for _, a := range page.Items {
		if _, err := f.stores["other"].Stat(context.Background(), a.BlobDigest); err != nil {
			t.Errorf("%s not in the target's store: %v", a.Path, err)
		}
	}
}

func TestPromoteRefusals(t *testing.T) {
	f := newFixture(t)
	dev := f.repo(t, "raw-dev", "raw", core.RepoHosted, "default")
	f.repo(t, "raw-prod", "raw", core.RepoHosted, "default")
	f.repo(t, "pypi-prod", "pypi", core.RepoHosted, "default")
	f.repo(t, "raw-proxy", "raw", core.RepoProxy, "default")
	c := f.publish(t, dev, "app", "1.0.0")
	reader := coretest.AsUser(context.Background(), "reader")
	nobody := coretest.AsUser(context.Background(), "carol")
	for name, tc := range map[string]struct {
		ctx  context.Context
		req  promote.Request
		want error
	}{
		"same repository":    {f.dev, promote.Request{Repository: "raw-dev"}, core.ErrInvalid},
		"other format":       {f.dev, promote.Request{Repository: "pypi-prod"}, core.ErrInvalid},
		"proxy target":       {f.dev, promote.Request{Repository: "raw-proxy"}, core.ErrInvalid},
		"unknown target":     {f.dev, promote.Request{Repository: "nope"}, core.ErrNotFound},
		"no write on target": {reader, promote.Request{Repository: "raw-prod"}, core.ErrForbidden},
		"no read on source":  {nobody, promote.Request{Repository: "raw-prod"}, core.ErrForbidden},
		"no delete to move":  {reader, promote.Request{Repository: "raw-prod", Move: true}, core.ErrForbidden},
		"bad severity":       {f.dev, promote.Request{Repository: "raw-prod", MaxSeverity: "huge"}, core.ErrInvalid},
	} {
		tc.req.ComponentID = c.ID
		if _, err := f.svc.Promote(tc.ctx, tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}

	// The severity gate: open findings at or above the bound refuse it.
	f.findings["critical"] = 1
	if _, err := f.svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod", MaxSeverity: "high"}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("critical finding with max_severity high: %v, want forbidden", err)
	}
	delete(f.findings, "critical")
	f.findings["medium"] = 3
	if _, err := f.svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod", MaxSeverity: "high"}); err != nil {
		t.Errorf("medium findings with max_severity high: %v, want allowed", err)
	}

	// With require_scan, a version no scan has looked at is refused too: no
	// findings is not the same as clean.
	scanned := promote.New(promote.Options{Repos: f.repos, Components: f.comps, Blobs: f.stores, AuthZ: f.authz, Audit: f.audit,
		Deps: core.Deps{Repos: f.repos, Components: f.comps, Blobs: f.stores}, Findings: promote.PGFindings{Pool: f.pool}})
	other := f.publish(t, dev, "unscanned", "1.0.0")
	if _, err := scanned.Promote(f.dev, promote.Request{ComponentID: other.ID, Repository: "raw-prod", MaxSeverity: "critical", RequireScan: true}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("unscanned with require_scan: %v, want forbidden", err)
	}
	if _, err := scanned.Promote(f.dev, promote.Request{ComponentID: other.ID, Repository: "raw-prod", RequireScan: true}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("require_scan without max_severity: %v, want invalid", err)
	}
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO component_scans (component_id, status, ok_at) VALUES ($1, 'ok', now())`, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := scanned.Promote(f.dev, promote.Request{ComponentID: other.ID, Repository: "raw-prod", MaxSeverity: "critical", RequireScan: true}); err != nil {
		t.Errorf("scanned and clean: %v", err)
	}

	// Quarantined versions never move.
	if _, err := f.pool.Exec(context.Background(), `UPDATE components SET quarantined = true WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod"}); !errors.Is(err, core.ErrQuarantined) {
		t.Errorf("quarantined: %v, want quarantined", err)
	}
	denied := 0
	for _, e := range f.audit.Events(promote.AuditPromote) {
		if e.Outcome == core.OutcomeDenied {
			denied++
		}
	}
	if denied < 4 {
		t.Errorf("denied promotions audited = %d", denied)
	}
}

// A format's Promoter adds the assets the version needs beyond its own and
// hears about the promotion.
func TestPromoteFormatHook(t *testing.T) {
	f := newFixture(t)
	dev := f.repo(t, "h-dev", "hooked", core.RepoHosted, "default")
	f.repo(t, "h-prod", "hooked", core.RepoHosted, "default")
	d, _, _ := f.stores["default"].Put(context.Background(), strings.NewReader("shared layer"))
	if _, _, err := f.comps.Publish(f.dev, dev, core.PublishRequest{Assets: []*core.Asset{{Path: "shared/app", BlobDigest: d, Kind: core.AssetContent}}}); err != nil {
		t.Fatal(err)
	}
	c := f.publish(t, dev, "app", "1.0.0")
	res, err := f.svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "h-prod"})
	if err != nil {
		t.Fatal(err)
	}
	prod, _ := f.repos.Get(context.Background(), "h-prod")
	if _, err := f.comps.GetAsset(context.Background(), prod.ID, "shared/app"); err != nil || res.Assets != 3 {
		t.Errorf("hook asset in target: %v, assets %d", err, res.Assets)
	}
	if len(f.hook.promoted) != 1 || f.hook.promoted[0] != "h-prod/app@1.0.0" {
		t.Errorf("Promoted calls = %v", f.hook.promoted)
	}
}

// refuseNamed is a license policy refusing versions named "copyleft" in
// repositories whose name ends in -prod.
type refuseNamed struct{}

func (refuseNamed) Refusal(_ context.Context, dst, _ *core.Repository, c *core.Component) (string, error) {
	if strings.HasSuffix(dst.Name, "-prod") && c.Name == "copyleft" {
		return "GPL-3.0 is denied", nil
	}
	return "", nil
}

// The target's license policy is asked before anything is copied: a version
// it refuses never becomes downloadable there.
func TestPromoteLicensePolicy(t *testing.T) {
	f := newFixture(t)
	dev := f.repo(t, "raw-dev", "raw", core.RepoHosted, "default")
	prod := f.repo(t, "raw-prod", "raw", core.RepoHosted, "default")
	c := f.publish(t, dev, "copyleft", "1.0.0")
	if _, err := f.svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod"}); !errors.Is(err, core.ErrQuarantined) {
		t.Fatalf("promotion the policy refuses: %v, want quarantined", err)
	}
	if _, err := f.comps.GetComponent(context.Background(), prod.ID, "", "copyleft", "1.0.0"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("refused version in prod: %v", err)
	}
}

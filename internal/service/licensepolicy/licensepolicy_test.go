package licensepolicy_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/licensepolicy"
	"github.com/ismoilovdevml/hangar/internal/service/repository"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
)

// fileLicenses stands in for the package-file reader.
type fileLicenses map[string][]string

func (f fileLicenses) Licenses(_ context.Context, _ *core.Repository, c *core.Component) ([]string, error) {
	return f[c.Name], nil
}

type stores struct{ b *coretest.MemBlobStore }

func (s stores) ForRepository(context.Context, *core.Repository) (core.BlobStore, error) {
	return s.b, nil
}

type fixture struct {
	pool  *pgxpool.Pool
	repos *repository.Service
	comps *component.Service
	queue *coretest.JobQueue
	audit *coretest.AuditLog
	bus   *coretest.EventBus
	blobs stores
	svc   *licensepolicy.Service
	ctx   context.Context
}

func newFixture(t *testing.T, files fileLicenses) *fixture {
	t.Helper()
	pool := pgtest.Pool(t)
	pgtest.AddBlobStore(t, pool, "default", "fs", nil)
	f := &fixture{pool: pool, bus: coretest.NewEventBus(), queue: coretest.NewJobQueue(), audit: coretest.NewAuditLog(),
		blobs: stores{coretest.NewMemBlobStore()}}
	f.queue.RunInline = true
	authz := coretest.NewAuthZ()
	authz.Grant("dev", "repo:*:read", "repo:*:write", "repo:*:admin")
	f.repos = repository.New(pool, repository.Options{Events: f.bus})
	f.comps = component.New(pool, component.Options{AuthZ: authz, Events: f.bus, Blobs: f.blobs, FlushInterval: time.Hour})
	t.Cleanup(func() { _ = f.comps.Close() })
	f.svc = licensepolicy.New(licensepolicy.Options{Pool: pool, Repos: f.repos, Components: f.comps, Licenses: files,
		Events: f.bus, Audit: f.audit})
	if err := f.svc.HandleJobs(f.queue); err != nil {
		t.Fatal(err)
	}
	stop, err := f.svc.Subscribe(context.Background(), f.bus, f.queue)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	f.ctx = coretest.AsUser(context.Background(), "dev")
	return f
}

func (f *fixture) repo(t *testing.T, name string, p *core.LicensePolicy) *core.Repository {
	t.Helper()
	r := &core.Repository{Name: name, Format: "raw", Type: core.RepoHosted, BlobStore: "default", Online: true}
	r.Config.Hosted = &core.HostedConfig{WritePolicy: core.WriteAllow}
	r.Config.LicensePolicy = p
	out, err := f.repos.Create(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fixture) publish(t *testing.T, repo *core.Repository, name, license string) *core.Component {
	t.Helper()
	d, _, err := f.blobs.b.Put(context.Background(), strings.NewReader(name))
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string]any{}
	if license != "" {
		attrs["license"] = license
	}
	c, _, err := f.comps.Publish(f.ctx, repo, core.PublishRequest{
		Component: &core.Component{Name: name, Version: "1.0.0", Attributes: attrs},
		Assets:    []*core.Asset{{Path: name + "/1.0.0/" + name + ".bin", BlobDigest: d, Kind: core.AssetContent}}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fixture) state(t *testing.T, id string) (bool, string, string) {
	t.Helper()
	c, err := f.comps.GetComponentByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	reason, _ := c.Attributes["quarantine_reason"].(string)
	source, _ := c.Attributes["quarantine_source"].(string)
	return c.Quarantined, reason, source
}

// A version the policy refuses is quarantined when it arrives; accepted
// ones and versions of repositories without a policy are left alone.
func TestQuarantineOnPublish(t *testing.T) {
	f := newFixture(t, fileLicenses{"from-files": {"SSPL-1.0"}, "claims-mit": {"SSPL-1.0"}})
	repo := f.repo(t, "raw-strict", &core.LicensePolicy{Deny: []string{"AGPL-*", "SSPL-1.0"}})
	open := f.repo(t, "raw-open", nil)

	agpl := f.publish(t, repo, "agpl", "AGPL-3.0-only")
	mit := f.publish(t, repo, "mit", "MIT")
	dual := f.publish(t, repo, "dual", "MIT OR AGPL-3.0")
	files := f.publish(t, repo, "from-files", "")
	// The files decide: an attribute (an offline bundle's manifest sets
	// them) claiming MIT does not let an SSPL package through.
	claims := f.publish(t, repo, "claims-mit", "MIT")
	other := f.publish(t, open, "agpl", "AGPL-3.0-only")
	if errs := f.queue.Errors(); len(errs) > 0 {
		t.Fatal(errs)
	}

	if q, reason, src := f.state(t, agpl.ID); !q || reason != "License not accepted: AGPL-3.0-only" || src != licensepolicy.QuarantineSource {
		t.Errorf("agpl: quarantined=%v reason=%q source=%q", q, reason, src)
	}
	if q, _, _ := f.state(t, files.ID); !q {
		t.Error("a license read from the package files was not enforced")
	}
	if q, _, _ := f.state(t, claims.ID); !q {
		t.Error("an attribute overrode the license of the package files")
	}
	for name, c := range map[string]*core.Component{"mit": mit, "dual": dual, "other repo": other} {
		if q, reason, _ := f.state(t, c.ID); q {
			t.Errorf("%s quarantined: %s", name, reason)
		}
	}
	if evs := f.bus.Published(core.EventComponentQuarantined); len(evs) != 3 {
		t.Errorf("quarantine events = %d, want 3", len(evs))
	}
	if evs := f.audit.Events("component.quarantine"); len(evs) != 3 || evs[0].Details["source"] != "license" {
		t.Errorf("audit = %+v", evs)
	}
	for _, j := range f.queue.Jobs() {
		if j.Type == licensepolicy.JobCheckComponent && j.Key == other.ID {
			t.Error("a version of a repository without a policy was queued for a check")
		}
	}
}

// Changing the policy re-checks the repository: versions it now accepts
// are released, quarantines placed by hand stay.
func TestPolicyChangeReleases(t *testing.T) {
	f := newFixture(t, nil)
	repo := f.repo(t, "raw-strict", &core.LicensePolicy{Deny: []string{"GPL-3.0*"}, Unknown: core.LicenseUnknownQuarantine})
	gpl := f.publish(t, repo, "gpl", "GPL-3.0-or-later")
	none := f.publish(t, repo, "none", "")
	byHand := f.publish(t, repo, "by-hand", "MIT")
	// Quarantines set elsewhere (by hand, by the scanner) carry another source.
	if _, err := f.pool.Exec(context.Background(), `UPDATE components SET quarantined = true,
	attributes = attributes || '{"quarantine_reason": "Under review", "quarantine_source": "operator"}' WHERE id = $1`, byHand.ID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*core.Component{gpl, none} {
		if q, _, _ := f.state(t, c.ID); !q {
			t.Fatalf("%s not quarantined", c.Name)
		}
	}

	// GPL dropped from the deny list: gpl is released, none stays.
	repo.Config.LicensePolicy = &core.LicensePolicy{Unknown: core.LicenseUnknownQuarantine}
	if _, err := f.repos.Update(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	f.queue.Wait()
	if q, _, _ := f.state(t, gpl.ID); q {
		t.Error("gpl still quarantined after the policy accepted it")
	}
	if q, reason, _ := f.state(t, none.ID); !q || reason != "No license declared" {
		t.Errorf("none: quarantined=%v reason=%q", q, reason)
	}

	// Policy removed: everything the policy quarantined is released.
	repo.Config.LicensePolicy = nil
	if _, err := f.repos.Update(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	f.queue.Wait()
	if q, _, _ := f.state(t, none.ID); q {
		t.Error("none still quarantined after the policy was removed")
	}
	if q, reason, _ := f.state(t, byHand.ID); !q || reason != "Under review" {
		t.Errorf("a quarantine set by hand was lifted: %v %q", q, reason)
	}
	if errs := f.queue.Errors(); len(errs) > 0 {
		t.Fatal(errs)
	}
	if evs := f.audit.Events("component.release"); len(evs) != 2 {
		t.Errorf("release audit = %d, want 2", len(evs))
	}
}

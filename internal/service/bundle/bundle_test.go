package bundle_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/service/bundle"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/licensepolicy"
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

type fixture struct {
	repos  *repository.Service
	comps  *component.Service
	stores stores
	svc    *bundle.Service
	dev    context.Context
}

func setup(t *testing.T) (*fixture, func(name, format, store string) *core.Repository) {
	t.Helper()
	pool := pgtest.Pool(t)
	pgtest.AddBlobStore(t, pool, "connected", "fs", nil)
	pgtest.AddBlobStore(t, pool, "airgapped", "fs", nil)
	f := &fixture{repos: repository.New(pool, repository.Options{}),
		stores: stores{"connected": coretest.NewMemBlobStore(), "airgapped": coretest.NewMemBlobStore()}}
	authz := coretest.NewAuthZ()
	authz.Grant("dev", "repo:*:read", "repo:*:write")
	authz.Grant("reader", "repo:*:read")
	f.comps = component.New(pool, component.Options{AuthZ: authz, Events: coretest.NewEventBus(), Blobs: f.stores, FlushInterval: time.Hour})
	t.Cleanup(func() { _ = f.comps.Close() })
	f.svc = bundle.New(bundle.Options{Repos: f.repos, Components: f.comps, Blobs: f.stores, AuthZ: authz, Instance: "https://hangar.example.com",
		Deps: core.Deps{Repos: f.repos, Components: f.comps, Blobs: f.stores}})
	f.dev = coretest.AsUser(context.Background(), "dev")
	return f, func(name, format, store string) *core.Repository {
		r := &core.Repository{Name: name, Format: format, Type: core.RepoHosted, BlobStore: store, Online: true,
			Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}}}
		out, err := f.repos.Create(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
}

func (f *fixture) publish(t *testing.T, repo *core.Repository, name, version string, files map[string]string) *core.Component {
	t.Helper()
	var assets []*core.Asset
	for path, body := range files {
		d, n, err := f.stores[repo.BlobStore].Put(context.Background(), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		assets = append(assets, &core.Asset{Path: path, BlobDigest: d, Size: n, Kind: core.AssetContent})
	}
	c, _, err := f.comps.Publish(f.dev, repo, core.PublishRequest{
		Component: &core.Component{Name: name, Version: version, Attributes: map[string]any{"license": "MIT"}}, Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestExportImport(t *testing.T) {
	f, repo := setup(t)
	src := repo("raw-mirror", "raw", "connected")
	dst := repo("raw-offline", "raw", "airgapped")
	npm := repo("npm-offline", "npm", "airgapped")
	f.publish(t, src, "tool", "1.0", map[string]string{"tool/1.0/tool.bin": "binary-1", "tool/1.0/LICENSE": "MIT text"})
	f.publish(t, src, "tool", "2.0", map[string]string{"tool/2.0/tool.bin": "binary-2", "tool/2.0/LICENSE": "MIT text"}) // shares a blob

	m, srcRepo, err := f.svc.Plan(f.dev, "raw-mirror", bundle.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Components) != 2 || len(m.Blobs) != 3 || m.Format != "raw" || m.Source != "https://hangar.example.com" {
		t.Fatalf("manifest = %+v", m)
	}
	var buf bytes.Buffer
	res, err := f.svc.Export(f.dev, &buf, m, srcRepo)
	if err != nil || res.Components != 2 || res.Blobs != 3 {
		t.Fatalf("export = %+v, %v", res, err)
	}
	data := buf.Bytes()

	// Another server: other store, another repository name.
	imp, err := f.svc.Import(f.dev, bytes.NewReader(data), "raw-offline")
	if err != nil || imp.Components != 2 || imp.Blobs != 3 {
		t.Fatalf("import = %+v, %v", imp, err)
	}
	for _, v := range []string{"1.0", "2.0"} {
		c, err := f.comps.GetComponent(context.Background(), dst.ID, "", "tool", v)
		if err != nil {
			t.Fatalf("tool %s after import: %v", v, err)
		}
		if c.Attributes["license"] != "MIT" || c.Attributes["imported_from"] != "https://hangar.example.com raw-mirror" {
			t.Errorf("attributes = %v", c.Attributes)
		}
	}
	a, err := f.comps.GetAsset(context.Background(), dst.ID, "tool/2.0/tool.bin")
	if err != nil {
		t.Fatal(err)
	}
	rc, err := f.stores["airgapped"].Get(context.Background(), a.BlobDigest)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "binary-2" {
		t.Fatalf("imported file = %q", body)
	}
	// Importing again is harmless under allow_once: same bytes.
	if _, err := f.svc.Import(f.dev, bytes.NewReader(data), "raw-offline"); err != nil {
		t.Fatalf("second import: %v", err)
	}

	// Refusals: another format, a reader, a tampered blob, not a bundle.
	if _, err := f.svc.Import(f.dev, bytes.NewReader(data), npm.Name); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("import into npm = %v", err)
	}
	if _, err := f.svc.Import(coretest.AsUser(context.Background(), "reader"), bytes.NewReader(data), "raw-offline"); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("import by a reader = %v", err)
	}
	if _, err := f.svc.Import(f.dev, bytes.NewReader(tamper(t, data)), "raw-offline"); !errors.Is(err, core.ErrDigestMismatch) {
		t.Errorf("tampered bundle = %v", err)
	}
	if _, err := f.svc.Import(f.dev, strings.NewReader("not gzip"), "raw-offline"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("garbage = %v", err)
	}
}

// tamper rewrites the first blob of a bundle with other bytes of the same length.
func tamper(t *testing.T, data []byte) []byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	done := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		if !done && strings.HasPrefix(hdr.Name, "blobs/") {
			b = bytes.Repeat([]byte("x"), len(b))
			done = true
		}
		_ = tw.WriteHeader(hdr)
		_, _ = tw.Write(b)
	}
	_ = tw.Close()
	_ = zw.Close()
	return out.Bytes()
}

// A bundle may only publish files it carries: naming the digest of content
// another repository holds in the same blob store does not copy it (the
// digest of a private or quarantined file can leak through logs and SBOMs).
func TestImportRefusesBlobsNotInTheBundle(t *testing.T) {
	f, repo := setup(t)
	secret := repo("raw-secret", "raw", "airgapped")
	repo("raw-attacker", "raw", "airgapped")
	f.publish(t, secret, "keys", "1.0", map[string]string{"keys/1.0/id_rsa": "PRIVATE KEY"})
	a, err := f.comps.GetAsset(context.Background(), secret.ID, "keys/1.0/id_rsa")
	if err != nil {
		t.Fatal(err)
	}
	m := bundle.Manifest{Version: bundle.Version, Format: "raw", Components: []bundle.Component{{Name: "stolen", Version: "1.0",
		Assets: []bundle.Asset{{Path: "stolen/1.0/id_rsa", Kind: core.AssetContent, BlobDigest: a.BlobDigest, Size: a.Size}}}}}
	if _, err := f.svc.Import(f.dev, bytes.NewReader(bundleOf(t, m, nil)), "raw-attacker"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("import naming another repository's blob = %v", err)
	}

	// A blob listed twice, or of another size than the manifest says, is refused too.
	body := []byte("tool")
	d := core.SHA256Of(body)
	twice := bundle.Manifest{Version: bundle.Version, Format: "raw", Blobs: []bundle.Blob{{Digest: d, Size: 4}},
		Components: []bundle.Component{{Name: "t", Version: "1", Assets: []bundle.Asset{{Path: "t/1/t", Kind: core.AssetContent, BlobDigest: d, Size: 4}}}}}
	if _, err := f.svc.Import(f.dev, bytes.NewReader(bundleOf(t, twice, [][]byte{body, body})), "raw-attacker"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("a blob twice = %v", err)
	}
	twice.Blobs[0].Size = 3
	if _, err := f.svc.Import(f.dev, bytes.NewReader(bundleOf(t, twice, [][]byte{body})), "raw-attacker"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("a blob of another size = %v", err)
	}
	twice.Blobs[0].Size = -1
	if _, err := f.svc.Import(f.dev, bytes.NewReader(bundleOf(t, twice, [][]byte{body})), "raw-attacker"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("a negative size = %v", err)
	}
}

// A bundle that would not fit the repository's quota is refused before any
// of its files is stored (a small gzip stream can expand to a lot).
func TestImportQuota(t *testing.T) {
	f, _ := setup(t)
	small := &core.Repository{Name: "raw-small", Format: "raw", Type: core.RepoHosted, BlobStore: "airgapped", Online: true,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce, QuotaBytes: 10}}}
	if _, err := f.repos.Create(context.Background(), small); err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("z"), 64)
	d := core.SHA256Of(body)
	m := bundle.Manifest{Version: bundle.Version, Format: "raw", Blobs: []bundle.Blob{{Digest: d, Size: 64}},
		Components: []bundle.Component{{Name: "z", Version: "1", Assets: []bundle.Asset{{Path: "z/1/z", Kind: core.AssetContent, BlobDigest: d, Size: 64}}}}}
	if _, err := f.svc.Import(f.dev, bytes.NewReader(bundleOf(t, m, [][]byte{body})), "raw-small"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("import over the quota = %v", err)
	}
	if _, err := f.stores["airgapped"].Stat(context.Background(), d); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a refused bundle stored its file: %v", err)
	}
}

// bundleOf writes a bundle with manifest m and the given blobs.
func bundleOf(t *testing.T, m bundle.Manifest, blobs [][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	head, _ := json.Marshal(m)
	_ = tw.WriteHeader(&tar.Header{Name: bundle.ManifestName, Mode: 0o644, Size: int64(len(head)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(head)
	for _, b := range blobs {
		name := "blobs/sha256/" + core.SHA256Of(b).Hex()
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(b)
	}
	_ = tw.Close()
	_ = zw.Close()
	return out.Bytes()
}

// enforcer refuses every version, as a license policy that accepts none.
type enforcer struct{ seen []string }

func (e *enforcer) Enforce(_ context.Context, _ *core.Repository, c *core.Component) (*licensepolicy.Decision, error) {
	e.seen = append(e.seen, c.Version)
	return &licensepolicy.Decision{ComponentID: c.ID, Reason: "License not accepted: MIT", Changed: "quarantined"}, nil
}

// An imported version is checked against the target's license policy
// before Import answers.
func TestImportEnforcesLicensePolicy(t *testing.T) {
	f, repo := setup(t)
	src := repo("raw-mirror", "raw", "connected")
	dst := repo("raw-offline", "raw", "airgapped")
	dst.Config.LicensePolicy = &core.LicensePolicy{Deny: []string{"MIT"}}
	if _, err := f.repos.Update(coretest.AsUser(context.Background(), "admin"), dst); err != nil {
		t.Fatal(err)
	}
	f.publish(t, src, "tool", "1.0", map[string]string{"tool/1.0/tool.bin": "binary-1"})
	m, srcRepo, err := f.svc.Plan(f.dev, "raw-mirror", bundle.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := f.svc.Export(f.dev, &buf, m, srcRepo); err != nil {
		t.Fatal(err)
	}
	e := &enforcer{}
	authz := coretest.NewAuthZ()
	authz.Grant("dev", "repo:*:read", "repo:*:write")
	svc := bundle.New(bundle.Options{Repos: f.repos, Components: f.comps, Blobs: f.stores, AuthZ: authz,
		Deps: core.Deps{Repos: f.repos, Components: f.comps, Blobs: f.stores}, Licenses: e})
	imp, err := svc.Import(f.dev, bytes.NewReader(buf.Bytes()), "raw-offline")
	if err != nil || imp.Quarantined != 1 || len(e.seen) != 1 {
		t.Fatalf("import = %+v (checked %v), %v", imp, e.seen, err)
	}
}

package scanning_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/scanning"
	"github.com/ismoilovdevml/hangar/internal/scanning/pulls"
)

// The images whose SBOM or findings show a package version, and who pulled it.
func TestDependents(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	now := time.Now()
	other := e.seed.Component(e.dockerRepo, "team", "worker", "2.0", now, 0, "alice")
	unrelated := e.seed.Component(e.dockerRepo, "team", "web", "3.0", now, 0, "alice")
	// team/api:1.0 lists @acme/ui 1.0.0 in its SBOM; team/worker:2.0 has a
	// finding of it; team/web:3.0 has another version.
	sbomDoc := func(id, doc string) {
		e.exec(`INSERT INTO component_sboms (component_id, format, digest, document) VALUES ($1, 'cyclonedx', 'sha256:x', convert_to($2, 'UTF8'))`, id, doc)
		if err := scanning.IndexSBOM(ctx, e.pool, id, "", "", []byte(doc)); err != nil {
			t.Fatal(err)
		}
	}
	sbom := func(id, purl string) {
		sbomDoc(id, `{"bomFormat":"CycloneDX","components":[{"name":"ui","version":"x","purl":"`+purl+`"}]}`)
	}
	sbom(e.image, "pkg:npm/%40acme/ui@1.0.0?arch=noarch")
	sbom(unrelated, "pkg:npm/%40acme/ui@1.0.1")
	// An empty image's SBOM lists no components (null): it must not break the search.
	empty := e.seed.Component(e.dockerRepo, "team", "scratch", "1.0", now, 0, "alice")
	sbomDoc(empty, `{"bomFormat":"CycloneDX","components":null}`)
	e.exec(`INSERT INTO findings (component_id, advisory_id, severity, package, installed, source) VALUES ($1, 'GHSA-1', 'high', '@acme/ui', '1.0.0', 'trivy')`, other)

	rec := pulls.New(e.pool, pulls.Options{})
	pull(rec, e.ui, "deploy-bot", "10.0.0.5", "npm/11.0.0")
	if err := rec.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	c := &core.Component{ID: e.ui, Namespace: "@acme", Name: "ui", Version: "1.0.0"}
	d, err := e.svc.Dependents(ctx, c, "npm", nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	if d.PackageURL != "pkg:npm/%40acme/ui@1.0.0" || d.SBOMImages != 3 || len(d.Items) != 2 {
		t.Fatalf("dependents = %+v", d)
	}
	if d.Items[0].Name != "api" || !slices.Equal(d.Items[0].Sources, []string{"sbom"}) ||
		d.Items[1].Name != "worker" || !slices.Equal(d.Items[1].Sources, []string{"findings"}) {
		t.Fatalf("items = %+v", d.Items)
	}
	if d.Pulls == nil || d.Pulls.Pulls != 1 || d.Pulls.Items[0].Label != "deploy-bot" {
		t.Fatalf("pulls = %+v", d.Pulls)
	}

	// A tag pushed again (another digest) no longer shows its old SBOM.
	e.exec(`UPDATE components SET attributes = attributes || '{"digest":"sha256:new"}' WHERE id = $1`, e.image)
	if d, err = e.svc.Dependents(ctx, c, "npm", nil, 7); err != nil || len(d.Items) != 1 || d.Items[0].Name != "worker" {
		t.Fatalf("after re-push = %+v, %v", d, err)
	}

	// Only repositories the caller may read are searched.
	d, err = e.svc.Dependents(ctx, c, "npm", []string{e.npmRepo}, 7)
	if err != nil || len(d.Items) != 0 || d.SBOMImages != 0 {
		t.Fatalf("scoped = %+v, %v", d, err)
	}
}

// A distribution package is found by name and version, the version
// followed by a release or nothing; percent-encoded purls are decoded.
func TestDependentsOfDistributionPackages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	now := time.Now()
	index := func(id, purl string) {
		doc := `{"bomFormat":"CycloneDX","components":[{"purl":"` + purl + `"}]}`
		e.exec(`INSERT INTO component_sboms (component_id, format, digest, document) VALUES ($1, 'cyclonedx', 'sha256:x', convert_to($2, 'UTF8'))`, id, doc)
		if err := scanning.IndexSBOM(ctx, e.pool, id, "", "", []byte(doc)); err != nil {
			t.Fatal(err)
		}
	}
	release := e.seed.Component(e.dockerRepo, "os", "release", "1", now, 0, "alice")
	newer := e.seed.Component(e.dockerRepo, "os", "newer", "1", now, 0, "alice")
	encoded := e.seed.Component(e.dockerRepo, "os", "encoded", "1", now, 0, "alice")
	index(release, "pkg:deb/debian/openssl@3.0-1?arch=amd64")
	index(newer, "pkg:deb/debian/openssl@3.0.1-1")
	index(encoded, "pkg:deb/debian/libx@1%3A2.3%2Bdfsg-1?arch=amd64")

	d, err := e.svc.Dependents(ctx, &core.Component{ID: e.ui, Name: "openssl", Version: "3.0"}, "apt", nil, 7)
	if err != nil || len(d.Items) != 1 || d.Items[0].Name != "release" {
		t.Fatalf("openssl 3.0 = %+v, %v (1.0 must not find 1.0.1)", d, err)
	}
	d, err = e.svc.Dependents(ctx, &core.Component{ID: e.ui, Name: "libx", Version: "1:2.3+dfsg"}, "apt", nil, 7)
	if err != nil || len(d.Items) != 1 || d.Items[0].Name != "encoded" {
		t.Fatalf("encoded = %+v, %v", d, err)
	}
}

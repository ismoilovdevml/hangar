package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/api/pkginfo"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
)

// A package's SBOM describes the package: purl, licenses, file hashes.
func TestPackageSBOM(t *testing.T) {
	f := newFixture(t)
	npmHosted, _, _ := f.seedRepos()
	ctx := coretest.AsUser(context.Background(), "admin")
	pkg := tarball(t, map[string]string{"package/package.json": `{"name":"@acme/ui","version":"1.2.0","license":"MIT OR Apache-2.0","description":"UI kit"}`})
	d, n, err := f.env.Blob.Put(ctx, bytes.NewReader(pkg))
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := f.env.Components.Publish(core.WithPrincipal(ctx, &core.Principal{Name: "admin", Kind: core.PrincipalUser}), npmHosted,
		core.PublishRequest{Component: &core.Component{Namespace: "@acme", Name: "ui", Version: "1.2.0"},
			Assets: []*core.Asset{{Path: "@acme/ui/-/ui-1.2.0.tgz", BlobDigest: d, Size: n, Kind: core.AssetContent}}})
	if err != nil {
		t.Fatal(err)
	}
	f.api.PackageInfo = pkginfo.New(nil, f.env.Components, f.env.Deps().Blobs, nil)

	body := f.expect("alice", http.MethodGet, "/api/v1/components/"+c.ID+"/sbom", nil, http.StatusOK)
	var bom struct {
		BOMFormat   string `json:"bomFormat"`
		SpecVersion string `json:"specVersion"`
		Metadata    struct {
			Component struct {
				Group, Name, Version, PURL, Description string
				Licenses                                []struct {
					Expression string `json:"expression"`
				}
				Hashes []struct{ Alg, Content string }
			} `json:"component"`
		} `json:"metadata"`
		Components []struct{ Type, Name string } `json:"components"`
	}
	if err := json.Unmarshal(body, &bom); err != nil {
		t.Fatal(err)
	}
	m := bom.Metadata.Component
	if bom.BOMFormat != "CycloneDX" || bom.SpecVersion != "1.6" || m.PURL != "pkg:npm/%40acme/ui@1.2.0" || m.Group != "@acme" ||
		m.Description != "UI kit" || len(m.Licenses) != 1 || m.Licenses[0].Expression != "MIT OR Apache-2.0" {
		t.Fatalf("bom = %s", body)
	}
	if len(m.Hashes) == 0 || m.Hashes[0].Alg != "SHA-256" || m.Hashes[0].Content != d.Hex() {
		t.Errorf("hashes = %+v, want the tarball's sha256 %s", m.Hashes, d.Hex())
	}
	if len(bom.Components) != 1 || bom.Components[0].Type != "file" || !strings.HasSuffix(bom.Components[0].Name, "ui-1.2.0.tgz") {
		t.Errorf("components = %+v", bom.Components)
	}
	// SPDX is for images; unknown formats are refused.
	f.expect("alice", http.MethodGet, "/api/v1/components/"+c.ID+"/sbom?format=spdx", nil, http.StatusBadRequest)
	f.expect("alice", http.MethodGet, "/api/v1/components/"+c.ID+"/sbom?format=xml", nil, http.StatusBadRequest)
}

func TestPackageURL(t *testing.T) {
	for _, tc := range []struct {
		format string
		c      core.Component
		want   string
	}{
		{"npm", core.Component{Name: "left-pad", Version: "1.3.0"}, "pkg:npm/left-pad@1.3.0"},
		{"pypi", core.Component{Name: "Django_Rest", Version: "3.0"}, "pkg:pypi/django-rest@3.0"},
		{"maven", core.Component{Namespace: "org.apache.commons", Name: "commons-lang3", Version: "3.14.0"}, "pkg:maven/org.apache.commons/commons-lang3@3.14.0"},
		{"go", core.Component{Name: "github.com/acme/lib", Version: "v1.2.3"}, "pkg:golang/github.com/acme/lib@v1.2.3"},
		{"cargo", core.Component{Name: "serde", Version: "1.0.200"}, "pkg:cargo/serde@1.0.200"},
		{"raw", core.Component{Name: "tool", Version: "1.0+build"}, "pkg:generic/tool@1.0%2Bbuild"},
	} {
		if got := core.PackageURL(tc.format, tc.c.Namespace, tc.c.Name, tc.c.Version); got != tc.want {
			t.Errorf("%s %+v: purl %q, want %q", tc.format, tc.c, got, tc.want)
		}
	}
}

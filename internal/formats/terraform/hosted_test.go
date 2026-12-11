package terraform_test

import (
	"archive/tar"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats/terraform"
)

const prov = "/repository/tf-hosted/providers/registry.acme.io/acme/widget/"

// A hosted repository is a provider network mirror: archives uploaded per
// platform are listed with their zh: hashes and downloaded through URLs
// signed for the caller.
func TestProviderHostedMirror(t *testing.T) {
	f := newFixture(t)
	linux, darwin := providerZip(t, "widget", "1.0.0"), providerZip(t, "widget", "1.0.0")
	darwin = append(darwin[:len(darwin):len(darwin)], 0) // a different archive, still a zip
	for file, body := range map[string][]byte{
		"1.0.0/terraform-provider-widget_1.0.0_linux_amd64.zip":  linux,
		"1.0.0/terraform-provider-widget_1.0.0_darwin_arm64.zip": darwin,
		"1.1.0/terraform-provider-widget_1.1.0_linux_amd64.zip":  providerZip(t, "widget", "1.1.0"),
	} {
		if rec := f.do(t, http.MethodPut, prov+file, body, "alice"); rec.Code != http.StatusCreated {
			t.Fatalf("upload %s = %d %s", file, rec.Code, rec.Body.String())
		}
	}

	idx := decode[indexDoc](t, f.do(t, http.MethodGet, prov+"index.json", nil, "bob"))
	if len(idx.Versions) != 2 {
		t.Fatalf("versions = %v", idx.Versions)
	}
	// Addresses are case-insensitive; the mirror normalises them.
	if rec := f.do(t, http.MethodGet, "/repository/tf-hosted/providers/Registry.Acme.IO/Acme/Widget/index.json", nil, "bob"); rec.Code != http.StatusOK {
		t.Errorf("mixed-case address = %d", rec.Code)
	}
	v := decode[versionDoc](t, f.do(t, http.MethodGet, prov+"1.0.0.json", nil, "bob"))
	if len(v.Archives) != 2 {
		t.Fatalf("archives = %+v", v.Archives)
	}
	a := v.Archives["linux_amd64"]
	if !slices.Equal(a.Hashes, []string{"zh:" + sha(linux)}) || !strings.HasPrefix(a.URL, base+prov+"1.0.0/terraform-provider-widget_1.0.0_linux_amd64.zip?sig=") {
		t.Fatalf("linux archive = %+v", a)
	}

	// Terraform downloads without credentials: the signed URL is enough.
	rec := f.do(t, http.MethodGet, a.URL, nil)
	if rec.Code != http.StatusOK || sha(rec.Body.Bytes()) != sha(linux) {
		t.Fatalf("signed download = %d", rec.Code)
	}
	u, _ := url.Parse(a.URL)
	sig := u.Query().Get("sig")
	for name, target := range map[string]string{
		"tampered":     u.Path + "?sig=" + sig[:len(sig)-2] + "AA",
		"other file":   prov + "1.0.0/terraform-provider-widget_1.0.0_darwin_arm64.zip?sig=" + sig,
		"no signature": u.Path,
	} {
		if rec := f.do(t, http.MethodGet, target, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, rec.Code)
		}
	}
	f.now = f.now.Add(16 * time.Minute)
	if rec := f.do(t, http.MethodGet, a.URL, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("expired signature = %d, want 401", rec.Code)
	}
	f.now = time.Now()
	// A URL signed for someone who cannot read the repository opens nothing.
	vc := f.do(t, http.MethodGet, prov+"1.0.0.json", nil, "carol")
	if vc.Code != http.StatusForbidden {
		t.Errorf("carol reads version = %d", vc.Code)
	}

	// Uploads: write access, the conventional name, a zip, a hosted repository.
	for name, tc := range map[string]struct {
		path, user string
		body       []byte
		want       int
	}{
		"reader":       {prov + "2.0.0/terraform-provider-widget_2.0.0_linux_amd64.zip", "bob", linux, http.StatusForbidden},
		"wrong name":   {prov + "2.0.0/widget.zip", "alice", linux, http.StatusBadRequest},
		"name/version": {prov + "2.0.0/terraform-provider-widget_1.0.0_linux_amd64.zip", "alice", linux, http.StatusBadRequest},
		"not semver":   {prov + "2.0/terraform-provider-widget_2.0_linux_amd64.zip", "alice", linux, http.StatusBadRequest},
		"not a zip":    {prov + "2.0.0/terraform-provider-widget_2.0.0_linux_amd64.zip", "alice", []byte("hello"), http.StatusBadRequest},
	} {
		if rec := f.do(t, http.MethodPut, tc.path, tc.body, tc.user); rec.Code != tc.want {
			t.Errorf("%s upload = %d %s, want %d", name, rec.Code, rec.Body.String(), tc.want)
		}
	}
	if rec := f.do(t, http.MethodGet, prov+"9.9.9.json", nil, "bob"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown version = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodGet, "/repository/tf-hosted/providers/registry.acme.io/acme/nothing/index.json", nil, "bob"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown provider = %d", rec.Code)
	}
}

// A repository anonymous users may read hands out plain archive URLs.
func TestProviderAnonymousRepositoryUnsignedURLs(t *testing.T) {
	f := newFixture(t, func(env *coretest.Env, _ *core.Deps) {
		env.AddRepo(t, &core.Repository{Name: "tf-public", Format: terraform.Name, Type: core.RepoHosted, Config: core.RepoConfig{AnonymousRead: true}})
		env.AuthZ.Repos = env.Repos
		env.AuthZ.Grant("alice", "repo:tf-public:write")
	})
	pub := strings.Replace(prov, "tf-hosted", "tf-public", 1)
	body := providerZip(t, "widget", "1.0.0")
	if rec := f.do(t, http.MethodPut, pub+"1.0.0/terraform-provider-widget_1.0.0_linux_amd64.zip", body, "alice"); rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body.String())
	}
	v := decode[versionDoc](t, f.do(t, http.MethodGet, pub+"1.0.0.json", nil))
	a := v.Archives["linux_amd64"]
	if strings.Contains(a.URL, "sig") {
		t.Errorf("URL of a public repository is signed: %s", a.URL)
	}
	if rec := f.do(t, http.MethodGet, a.URL, nil); rec.Code != http.StatusOK {
		t.Errorf("anonymous download = %d", rec.Code)
	}
}

const mod = "/repository/tf-hosted/v1/modules/acme/vpc/aws/"

// Modules: uploaded as a tar.gz, listed, and handed to Terraform through
// X-Terraform-Get; also at the host root behind service discovery, with
// the repository in the namespace.
func TestModuleHosted(t *testing.T) {
	f := newFixture(t)
	good := moduleTarGz(t, map[string]string{"main.tf": `variable "cidr" {}`, "README.md": "# vpc"})
	for _, v := range []string{"1.0.0", "1.2.0"} {
		if rec := f.do(t, http.MethodPut, mod+v, good, "alice"); rec.Code != http.StatusCreated {
			t.Fatalf("upload %s = %d %s", v, rec.Code, rec.Body.String())
		}
	}
	type versions struct {
		Modules []struct {
			Versions []struct {
				Version string `json:"version"`
			} `json:"versions"`
		} `json:"modules"`
	}
	vs := decode[versions](t, f.do(t, http.MethodGet, mod+"versions", nil, "bob"))
	if len(vs.Modules) != 1 || len(vs.Modules[0].Versions) != 2 || vs.Modules[0].Versions[1].Version != "1.2.0" {
		t.Fatalf("versions = %+v", vs)
	}
	rec := f.do(t, http.MethodGet, mod+"1.2.0/download", nil, "bob")
	get := rec.Header().Get("X-Terraform-Get")
	if rec.Code != http.StatusNoContent || !strings.HasPrefix(get, base+mod+"1.2.0.tar.gz?sig=") || !strings.HasSuffix(get, "&archive=tar.gz") {
		t.Fatalf("download = %d %q", rec.Code, get)
	}
	if rec := f.do(t, http.MethodGet, get, nil); rec.Code != http.StatusOK || sha(rec.Body.Bytes()) != sha(good) {
		t.Fatalf("archive = %d", rec.Code)
	}

	// The host root: discovery and <repo>__<namespace> addresses.
	disc := decode[map[string]string](t, f.do(t, http.MethodGet, "/.well-known/terraform.json", nil))
	if disc["modules.v1"] != "/terraform/modules/v1/" {
		t.Fatalf("discovery = %v", disc)
	}
	root := "/terraform/modules/v1/tf-hosted__acme/vpc/aws/"
	if vs := decode[versions](t, f.do(t, http.MethodGet, root+"versions", nil, "bob")); len(vs.Modules[0].Versions) != 2 {
		t.Errorf("root versions = %+v", vs)
	}
	rec = f.do(t, http.MethodGet, root+"1.0.0/download", nil, "bob")
	if rec.Code != http.StatusNoContent || !strings.HasPrefix(rec.Header().Get("X-Terraform-Get"), base+mod+"1.0.0.tar.gz?") {
		t.Errorf("root download = %d %q", rec.Code, rec.Header().Get("X-Terraform-Get"))
	}
	if rec := f.do(t, http.MethodGet, root+"versions", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("root without credentials = %d, want 401", rec.Code)
	}
	if rec := f.do(t, http.MethodGet, "/terraform/modules/v1/acme/vpc/aws/versions", nil, "bob"); rec.Code != http.StatusNotFound {
		t.Errorf("root address without a repository = %d, want 404", rec.Code)
	}

	// Archives are checked: a module, inside its directory.
	for name, body := range map[string][]byte{
		"no .tf":     moduleTarGz(t, map[string]string{"README.md": "x"}),
		"traversal":  moduleTarGz(t, map[string]string{"main.tf": "", "../evil.tf": ""}),
		"link out":   moduleTarGz(t, map[string]string{"main.tf": ""}, tar.Header{Name: "x", Typeflag: tar.TypeSymlink, Linkname: "../../etc/passwd"}),
		"not gzip":   []byte("plain"),
		"device":     moduleTarGz(t, map[string]string{"main.tf": ""}, tar.Header{Name: "dev", Typeflag: tar.TypeChar}),
		"bad semver": nil,
	} {
		path := mod + "2.0.0"
		if body == nil {
			path, body = mod+"2.0", good
		}
		if rec := f.do(t, http.MethodPut, path, body, "alice"); rec.Code != http.StatusBadRequest {
			t.Errorf("%s upload = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do(t, http.MethodPut, mod+"3.0.0", good, "bob"); rec.Code != http.StatusForbidden {
		t.Errorf("reader upload = %d", rec.Code)
	}
}

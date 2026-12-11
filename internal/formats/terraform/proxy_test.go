package terraform_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats/terraform"
	"github.com/ismoilovdevml/hangar/internal/signing"
)

// registry fakes registry.terraform.io and releases.hashicorp.com for
// hashicorp/random: 3.5.0 for linux_amd64 and darwin_arm64, 3.6.0 for
// linux_amd64, with SHA256SUMS signed by its own key.
type registry struct {
	t        *testing.T
	key      *signing.Key
	zips     map[string][]byte // file -> archive
	sums     []byte
	sig      []byte
	tamper   atomic.Bool // serve a different archive than the signed one
	badSig   atomic.Bool // sign SHA256SUMS with another key
	versions atomic.Int32
	archives atomic.Int32
}

func newRegistry(t *testing.T) *registry {
	t.Helper()
	k, err := signing.Generate(signing.AlgorithmEd25519, "HashiCorp Security <security@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	rg := &registry{t: t, key: k, zips: map[string][]byte{}}
	var sums strings.Builder
	for _, f := range []struct{ version, platform string }{{"3.5.0", "linux_amd64"}, {"3.5.0", "darwin_arm64"}, {"3.6.0", "linux_amd64"}} {
		name := "terraform-provider-random_" + f.version + "_" + f.platform + ".zip"
		rg.zips[name] = append(providerZip(t, "random", f.version), []byte(f.platform)...)
		if f.version == "3.5.0" {
			fmt.Fprintf(&sums, "%s  %s\n", sha(rg.zips[name]), name)
		}
	}
	rg.sums = []byte(sums.String())
	if rg.sig, err = k.DetachSign(rg.sums, time.Now()); err != nil {
		t.Fatal(err)
	}
	return rg
}

func (rg *registry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host == "releases.hashicorp.com" {
		name := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		switch {
		case name == "SHA256SUMS":
			_, _ = w.Write(rg.sums)
		case name == "SHA256SUMS.sig":
			sig := rg.sig
			if rg.badSig.Load() {
				other, _ := signing.Generate(signing.AlgorithmEd25519, "Mallory <m@example.com>")
				sig, _ = other.DetachSign(rg.sums, time.Now())
			}
			_, _ = w.Write(sig)
		case rg.zips[name] != nil:
			rg.archives.Add(1)
			body := rg.zips[name]
			if rg.tamper.Load() {
				body = append(body[:len(body):len(body)], 'x')
			}
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
		return
	}
	switch {
	case r.URL.Path == "/.well-known/terraform.json":
		_, _ = w.Write([]byte(`{"modules.v1":"/v1/modules/","providers.v1":"/v1/providers/"}`))
	case r.URL.Path == "/v1/providers/hashicorp/random/versions":
		rg.versions.Add(1)
		_, _ = w.Write([]byte(`{"versions":[
			{"version":"3.5.0","protocols":["5.0"],"platforms":[{"os":"linux","arch":"amd64"},{"os":"darwin","arch":"arm64"}]},
			{"version":"3.6.0","protocols":["5.0"],"platforms":[{"os":"linux","arch":"amd64"}]}]}`))
	case strings.HasPrefix(r.URL.Path, "/v1/providers/hashicorp/random/") && strings.Contains(r.URL.Path, "/download/"):
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/providers/hashicorp/random/"), "/") // version download os arch
		name := "terraform-provider-random_" + parts[0] + "_" + parts[2] + "_" + parts[3] + ".zip"
		pub, _ := rg.key.PublicArmored()
		dir := "https://releases.hashicorp.com/terraform-provider-random/" + parts[0] + "/"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"filename": name, "download_url": dir + name, "shasum": sha(rg.zips[name]),
			"shasums_url": dir + "SHA256SUMS", "shasums_signature_url": dir + "SHA256SUMS.sig",
			"signing_keys": map[string]any{"gpg_public_keys": []map[string]string{{"key_id": rg.key.KeyID(), "ascii_armor": string(pub)}}},
		})
	default:
		http.NotFound(w, r)
	}
}

func newProxyFixture(t *testing.T) (*fixture, *registry) {
	t.Helper()
	rg := newRegistry(t)
	f := newFixture(t, func(env *coretest.Env, _ *core.Deps) {
		env.AddRepo(t, &core.Repository{Name: "tf-proxy", Format: terraform.Name, Type: core.RepoProxy, Config: core.RepoConfig{
			Proxy: &core.ProxyConfig{RemoteURL: "https://registry.terraform.io", MetadataTTL: core.Duration(time.Hour)},
		}})
		env.Upstreams.Set("tf-proxy", rg)
	})
	return f, rg
}

const proxied = "/repository/tf-proxy/providers/registry.terraform.io/hashicorp/random/"

// A proxy mirrors registry.terraform.io: versions from the registry,
// archives checked against the signed SHA256SUMS and cached.
func TestProviderProxy(t *testing.T) {
	f, rg := newProxyFixture(t)
	idx := decode[indexDoc](t, f.do(t, http.MethodGet, proxied+"index.json", nil, "bob"))
	if len(idx.Versions) != 2 {
		t.Fatalf("versions = %v", idx.Versions)
	}
	f.do(t, http.MethodGet, proxied+"index.json", nil, "bob")
	if n := rg.versions.Load(); n != 1 {
		t.Errorf("remote version lists = %d, want 1 (cached)", n)
	}
	v := decode[versionDoc](t, f.do(t, http.MethodGet, proxied+"3.5.0.json", nil, "bob"))
	if len(v.Archives) != 2 {
		t.Fatalf("archives = %+v", v.Archives)
	}
	a := v.Archives["linux_amd64"]
	want := rg.zips["terraform-provider-random_3.5.0_linux_amd64.zip"]
	if !slices.Equal(a.Hashes, []string{"zh:" + sha(want)}) || !strings.HasPrefix(a.URL, base+proxied+"3.5.0/terraform-provider-random_3.5.0_linux_amd64.zip?sig=") {
		t.Fatalf("archive = %+v", a)
	}
	if rec := f.do(t, http.MethodGet, a.URL, nil); rec.Code != http.StatusOK || sha(rec.Body.Bytes()) != sha(want) {
		t.Fatalf("download = %d", rec.Code)
	}
	f.do(t, http.MethodGet, a.URL, nil)
	if n := rg.archives.Load(); n != 1 {
		t.Errorf("remote archive downloads = %d, want 1 (cached)", n)
	}

	// Only the remote's own hostname.
	if rec := f.do(t, http.MethodGet, "/repository/tf-proxy/providers/registry.opentofu.org/hashicorp/random/index.json", nil, "bob"); rec.Code != http.StatusNotFound {
		t.Errorf("other hostname = %d, want 404", rec.Code)
	}
	// 3.6.0 is not in the signed SHA256SUMS: refused, not served unverified.
	if rec := f.do(t, http.MethodGet, proxied+"3.6.0.json", nil, "bob"); rec.Code != http.StatusBadGateway {
		t.Errorf("unsigned version = %d %s, want 502", rec.Code, rec.Body.String())
	}
}

// A proxy refuses checksums signed by a key the registry does not list,
// and archives that do not match their checksum.
func TestProviderProxyFailsClosed(t *testing.T) {
	f, rg := newProxyFixture(t)
	rg.badSig.Store(true)
	if rec := f.do(t, http.MethodGet, proxied+"3.5.0.json", nil, "bob"); rec.Code != http.StatusBadGateway {
		t.Fatalf("bad signature = %d %s, want 502", rec.Code, rec.Body.String())
	}
	rg.badSig.Store(false)
	v := decode[versionDoc](t, f.do(t, http.MethodGet, proxied+"3.5.0.json", nil, "bob"))
	rg.tamper.Store(true)
	if rec := f.do(t, http.MethodGet, v.Archives["darwin_arm64"].URL, nil); rec.Code != http.StatusBadGateway {
		t.Errorf("tampered archive = %d, want 502", rec.Code)
	}
}

// A group merges its members' versions and serves archives of any member
// under its own URLs.
func TestProviderGroup(t *testing.T) {
	rg := newRegistry(t)
	f := newFixture(t, func(env *coretest.Env, _ *core.Deps) {
		env.AddRepo(t, &core.Repository{Name: "tf-proxy", Format: terraform.Name, Type: core.RepoProxy, Config: core.RepoConfig{
			Proxy: &core.ProxyConfig{RemoteURL: "https://registry.terraform.io"},
		}})
		env.Upstreams.Set("tf-proxy", rg)
		env.AddRepo(t, &core.Repository{Name: "tf-group", Format: terraform.Name, Type: core.RepoGroup,
			Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"tf-hosted", "tf-proxy"}}}})
	})
	body := providerZip(t, "widget", "1.0.0")
	if rec := f.do(t, http.MethodPut, prov+"1.0.0/terraform-provider-widget_1.0.0_linux_amd64.zip", body, "alice"); rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d", rec.Code)
	}
	grp := "/repository/tf-group/providers/"
	if idx := decode[indexDoc](t, f.do(t, http.MethodGet, grp+"registry.acme.io/acme/widget/index.json", nil, "bob")); len(idx.Versions) != 1 {
		t.Errorf("hosted provider through the group = %v", idx.Versions)
	}
	if idx := decode[indexDoc](t, f.do(t, http.MethodGet, grp+"registry.terraform.io/hashicorp/random/index.json", nil, "bob")); len(idx.Versions) != 2 {
		t.Errorf("proxied provider through the group = %v", idx.Versions)
	}
	v := decode[versionDoc](t, f.do(t, http.MethodGet, grp+"registry.acme.io/acme/widget/1.0.0.json", nil, "bob"))
	u := v.Archives["linux_amd64"].URL
	if !strings.HasPrefix(u, base+grp) {
		t.Fatalf("group archive URL = %s", u)
	}
	if rec := f.do(t, http.MethodGet, u, nil); rec.Code != http.StatusOK || sha(rec.Body.Bytes()) != sha(body) {
		t.Errorf("group download = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodPut, grp+"registry.acme.io/acme/widget/2.0.0/terraform-provider-widget_2.0.0_linux_amd64.zip", body, "alice"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("upload to a group = %d, want 405", rec.Code)
	}
}

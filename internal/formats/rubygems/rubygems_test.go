package rubygems_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/rubygems"
)

// gemFile builds a .gem the way `gem build` lays it out: a tar with
// metadata.gz (the YAML specification, Ruby tags and all), data.tar.gz and
// checksums.yaml.gz.
func gemFile(t *testing.T, name, version, platform string) []byte {
	t.Helper()
	spec := fmt.Sprintf(`--- !ruby/object:Gem::Specification
name: %s
version: !ruby/object:Gem::Version
  version: %s
platform: %s
authors:
- Acme
bindir: bin
date: 2026-12-11 00:00:00.000000000 Z
dependencies:
- !ruby/object:Gem::Dependency
  name: rack
  requirement: !ruby/object:Gem::Requirement
    requirements:
    - - ">="
      - !ruby/object:Gem::Version
        version: '2.0'
    - - "<"
      - !ruby/object:Gem::Version
        version: '4'
  type: :runtime
  prerelease: false
  version_requirements: !ruby/object:Gem::Requirement
    requirements:
    - - ">="
      - !ruby/object:Gem::Version
        version: '2.0'
- !ruby/object:Gem::Dependency
  name: rspec
  requirement: !ruby/object:Gem::Requirement
    requirements:
    - - "~>"
      - !ruby/object:Gem::Version
        version: '3.12'
  type: :development
  prerelease: false
description: A widget
email: dev@acme.example
executables: []
extensions: []
extra_rdoc_files: []
files:
- lib/%s.rb
homepage: https://acme.example/widget
licenses:
- MIT
metadata: {}
rdoc_options: []
require_paths:
- lib
required_ruby_version: !ruby/object:Gem::Requirement
  requirements:
  - - ">="
    - !ruby/object:Gem::Version
      version: '3.1'
required_rubygems_version: !ruby/object:Gem::Requirement
  requirements:
  - - ">="
    - !ruby/object:Gem::Version
      version: '0'
requirements: []
rubygems_version: 3.6.2
specification_version: 4
summary: A widget for tests
test_files: []
`, name, version, platform, name)
	gz := func(b []byte) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write(b)
		_ = w.Close()
		return buf.Bytes()
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	for _, f := range []struct {
		name string
		body []byte
	}{{"metadata.gz", gz([]byte(spec))}, {"data.tar.gz", gz([]byte("lib/" + name + ".rb"))}, {"checksums.yaml.gz", gz([]byte("---\n"))}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o444, Size: int64(len(f.body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(f.body)
	}
	_ = tw.Close()
	return out.Bytes()
}

type env struct {
	t   *testing.T
	env *coretest.Env
	h   http.Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := coretest.NewEnv(t)
	e.BaseURL = "https://hangar.example.com"
	e.Auth.AddUser("alice", "secret")
	return &env{t: t, env: e, h: formats.NewHandler(e.Deps(), rubygems.New())}
}

func (e *env) do(method, path string, body []byte, hdr ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.doAs("alice", method, path, body, hdr...)
}

// doAs sends a request as user (password "secret", added on first use).
func (e *env) doAs(user, method, path string, body []byte, hdr ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	if user != "alice" {
		e.env.Auth.AddUser(user, "secret")
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.SetBasicAuth(user, "secret")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) get(path string) string {
	e.t.Helper()
	rec := e.do(http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func sha(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestHosted(t *testing.T) {
	e := newEnv(t)
	repo := e.env.AddRepo(t, &core.Repository{Name: "gems", Format: rubygems.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}}})
	e.env.AuthZ.Grant("alice", "repo:gems:read", "repo:gems:write", "repo:gems:delete")

	g1, g2, java := gemFile(t, "widget", "1.0.0", "ruby"), gemFile(t, "widget", "1.1.0", "ruby"), gemFile(t, "widget", "1.1.0", "java")
	for _, g := range [][]byte{g1, g2, java} {
		if rec := e.do(http.MethodPost, "/repository/gems/api/v1/gems", g); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "Successfully registered gem: widget") {
			t.Fatalf("push = %d %s", rec.Code, rec.Body)
		}
	}
	// gem push sends the token alone as the Authorization header.
	tok := e.env.Auth.AddToken("alice", "repo:gems:write")
	req := httptest.NewRequest(http.MethodPost, "/repository/gems/api/v1/gems", bytes.NewReader(gemFile(t, "dash-2fa", "0.1.0", "ruby")))
	req.Header.Set("Authorization", tok)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("push with GEM_HOST_API_KEY = %d %s", rec.Code, rec.Body)
	}
	// A released version is not replaced by other bytes.
	if rec := e.do(http.MethodPost, "/repository/gems/api/v1/gems", gemFile(t, "widget", "1.0.0", "ruby")[:0]); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty push = %d", rec.Code)
	}

	info := e.get("/repository/gems/info/widget")
	want := "---\n" +
		"1.0.0 rack:< 4&>= 2.0|checksum:" + sha(g1) + ",ruby:>= 3.1,rubygems:>= 0\n" +
		"1.1.0 rack:< 4&>= 2.0|checksum:" + sha(g2) + ",ruby:>= 3.1,rubygems:>= 0\n" +
		"1.1.0-java rack:< 4&>= 2.0|checksum:" + sha(java) + ",ruby:>= 3.1,rubygems:>= 0\n"
	if info != want {
		t.Fatalf("info =\n%s\nwant\n%s", info, want)
	}
	versions := e.get("/repository/gems/versions")
	if !strings.Contains(versions, "\n---\n") || !strings.Contains(versions, "widget 1.0.0,1.1.0,1.1.0-java "+md5Hex(info)+"\n") {
		t.Fatalf("versions =\n%s", versions)
	}
	if names := e.get("/repository/gems/names"); names != "---\ndash-2fa\nwidget\n" {
		t.Fatalf("names = %q", names)
	}
	if got := e.get("/repository/gems/gems/widget-1.1.0-java.gem"); got != string(java) {
		t.Fatal("platform gem differs")
	}
	if got := e.get("/repository/gems/gems/dash-2fa-0.1.0.gem"); len(got) == 0 {
		t.Fatal("gem with a dash and digit in its name")
	}
	c, err := e.env.Components.GetComponent(t.Context(), repo.ID, "", "widget", "1.0.0")
	if err != nil || c.Attributes["description"] != "A widget for tests" {
		t.Fatalf("component = %+v %v", c, err)
	}
	// Hosted repositories serve the compact index only.
	if rec := e.do(http.MethodGet, "/repository/gems/specs.4.8.gz", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("specs.4.8.gz = %d", rec.Code)
	}

	// gem yank removes a version from the index.
	if rec := e.do(http.MethodDelete, "/repository/gems/api/v1/gems/yank", []byte("gem_name=widget&version=1.0.0"), "Content-Type", "application/x-www-form-urlencoded"); rec.Code != http.StatusOK {
		t.Fatalf("yank = %d %s", rec.Code, rec.Body)
	}
	if info := e.get("/repository/gems/info/widget"); strings.Contains(info, "\n1.0.0 ") {
		t.Fatalf("yanked version still listed:\n%s", info)
	}
}

// fakeRubyGems serves a compact index and gems the way rubygems.org does.
type fakeRubyGems struct {
	gems  map[string][]byte // file -> bytes
	lies  bool              // serve other bytes than the index lists
	fetch atomic.Int32
}

func (f *fakeRubyGems) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/versions":
		_, _ = fmt.Fprintf(w, "created_at: 2026-01-01T00:00:00Z\n---\nrack 2.0.0 %s\nrack 3.1.0 %s\n", md5Hex(f.info("rack")), md5Hex(f.info("rack")))
	case r.URL.Path == "/info/rack":
		_, _ = w.Write([]byte(f.info("rack")))
	case r.URL.Path == "/info/widget":
		_, _ = w.Write([]byte("---\n0.9.0 |checksum:" + sha(f.gems["widget-0.9.0.gem"]) + "\n"))
	case strings.HasPrefix(r.URL.Path, "/gems/"):
		f.fetch.Add(1)
		b, ok := f.gems[strings.TrimPrefix(r.URL.Path, "/gems/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if f.lies {
			b = append([]byte("tampered"), b...)
		}
		_, _ = w.Write(b)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeRubyGems) info(name string) string {
	return "---\n2.0.0 |checksum:" + sha(f.gems["rack-2.0.0.gem"]) + "\n3.1.0 |checksum:" + sha(f.gems["rack-3.1.0.gem"]) + "\n"
}

func TestProxyAndGroup(t *testing.T) {
	e := newEnv(t)
	e.env.AddRepo(t, &core.Repository{Name: "gems", Format: rubygems.Name, Type: core.RepoHosted})
	e.env.AddRepo(t, &core.Repository{Name: "rubygems-org", Format: rubygems.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: rubygems.DefaultRemoteURL, MetadataTTL: core.Duration(time.Hour)}}})
	e.env.AddRepo(t, &core.Repository{Name: "ruby", Format: rubygems.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"gems", "rubygems-org"}, WriteMember: "gems"}}})
	hub := &fakeRubyGems{gems: map[string][]byte{"rack-2.0.0.gem": gemFile(t, "rack", "2.0.0", "ruby"), "rack-3.1.0.gem": gemFile(t, "rack", "3.1.0", "ruby"),
		"widget-0.9.0.gem": gemFile(t, "widget", "0.9.0", "ruby")}}
	e.env.Upstreams.Set("rubygems-org", hub)
	for _, r := range []string{"gems", "rubygems-org", "ruby"} {
		e.env.AuthZ.Grant("alice", "repo:"+r+":read", "repo:"+r+":write")
	}

	// The proxy passes the index through and checks gems against it, once.
	if got := e.get("/repository/rubygems-org/info/rack"); got != hub.info("rack") {
		t.Fatalf("proxied info = %q", got)
	}
	for range 2 {
		if got := e.get("/repository/rubygems-org/gems/rack-3.1.0.gem"); got != string(hub.gems["rack-3.1.0.gem"]) {
			t.Fatal("proxied gem differs")
		}
	}
	if hub.fetch.Load() != 1 {
		t.Fatalf("remote gem fetches = %d", hub.fetch.Load())
	}
	hub.lies = true
	if rec := e.do(http.MethodGet, "/repository/rubygems-org/gems/rack-2.0.0.gem", nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("gem not matching its checksum = %d", rec.Code)
	}
	// Nor is it stored, to be served or browsed later.
	proxyRepo, _ := e.env.Repos.Get(t.Context(), "rubygems-org")
	if _, err := e.env.Components.GetAsset(t.Context(), proxyRepo.ID, "gems/rack-2.0.0.gem"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a gem not matching its checksum was stored: %v", err)
	}
	hub.lies = false
	// A proxied gem records the licenses of its gemspec.
	c, err := e.env.Components.GetComponent(t.Context(), proxyRepo.ID, "", "rack", "3.1.0")
	if err != nil || fmt.Sprint(c.Attributes["license"]) != "[MIT]" {
		t.Fatalf("proxied gem's license = %+v %v", c, err)
	}

	// The group: the remote's index with the hosted gems added; widget is in
	// both, so its info merges (hosted first) and its line names the merge.
	if rec := e.do(http.MethodPost, "/repository/ruby/api/v1/gems", gemFile(t, "widget", "1.0.0", "ruby")); rec.Code != http.StatusOK {
		t.Fatalf("push through the group = %d %s", rec.Code, rec.Body)
	}
	versions := e.get("/repository/ruby/versions")
	info := e.get("/repository/ruby/info/widget")
	if !strings.HasPrefix(versions, "created_at: 2026-01-01T00:00:00Z\n---\nrack 2.0.0") || !strings.HasSuffix(versions, "widget 1.0.0 "+md5Hex(info)+"\n") {
		t.Fatalf("group versions =\n%s", versions)
	}
	if !strings.Contains(info, "\n1.0.0 rack:") || !strings.Contains(info, "\n0.9.0 |checksum:") {
		t.Fatalf("group info =\n%s", info)
	}
	if got := e.get("/repository/ruby/info/rack"); got != hub.info("rack") {
		t.Fatalf("a gem only the remote has keeps its info byte for byte: %q", got)
	}
	if got := e.get("/repository/ruby/gems/rack-2.0.0.gem"); got != string(hub.gems["rack-2.0.0.gem"]) {
		t.Fatal("group gem from the proxy differs")
	}

	// A yank through the group needs delete on the group too.
	e.env.AuthZ.Grant("bob", "repo:ruby:read", "repo:ruby:write", "repo:gems:read", "repo:gems:write", "repo:gems:delete")
	rec := e.doAs("bob", http.MethodDelete, "/repository/ruby/api/v1/gems/yank", []byte("gem_name=widget&version=1.0.0"), "Content-Type", "application/x-www-form-urlencoded")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("yank through the group without delete on it = %d %s", rec.Code, rec.Body)
	}
}

func TestValidate(t *testing.T) {
	f := rubygems.New()
	if err := f.Validate(&core.Repository{Name: "g", Format: "rubygems", Type: core.RepoHosted, Config: core.RepoConfig{Format: map[string]any{"x": 1}}}); err == nil {
		t.Error("format settings accepted")
	}
	c := f.Coordinates(&core.Asset{Path: "gems/nokogiri-1.16.0-x86_64-linux.gem"})
	if c.Name != "nokogiri" || c.Version != "1.16.0-x86_64-linux" {
		t.Errorf("coordinates = %+v", c)
	}
}

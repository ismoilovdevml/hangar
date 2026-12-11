package composer_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/composer"
)

// packageZip builds a package archive; prefix puts the files in one
// top-level directory, as GitHub's zipballs do.
func packageZip(t *testing.T, prefix, composerJSON string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{"composer.json": composerJSON, "src/Widget.php": "<?php\nnamespace Acme;\nclass Widget {}\n"} {
		f, err := zw.Create(prefix + name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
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
	return &env{t: t, env: e, h: formats.NewHandler(e.Deps(), composer.New())}
}

func (e *env) do(method, path string, body []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.SetBasicAuth("alice", "secret")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) json(path string) map[string]any {
	e.t.Helper()
	rec := e.do(http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func versions(t *testing.T, doc map[string]any, name string) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, v := range doc["packages"].(map[string]any)[name].([]any) {
		m := v.(map[string]any)
		out[m["version"].(string)] = m
	}
	return out
}

func TestHosted(t *testing.T) {
	e := newEnv(t)
	repo := e.env.AddRepo(t, &core.Repository{Name: "php", Format: composer.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}}})
	e.env.AuthZ.Grant("alice", "repo:php:write")
	e.env.AuthZ.Grant("alice", "repo:php:read")

	manifest := `{"name":"acme/widget","description":"A widget","type":"library","license":"MIT",
		"require":{"php":">=8.1","psr/log":"^3.0"},"autoload":{"psr-4":{"Acme\\":"src/"}}}`
	zipped := packageZip(t, "widget-1.2.0/", manifest)
	if rec := e.do(http.MethodPut, "/repository/php/packages/upload/acme/widget/1.2.0", zipped); rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do(http.MethodPut, "/repository/php/packages/upload/acme/widget/2.0.x-dev", packageZip(t, "", manifest)); rec.Code != http.StatusCreated {
		t.Fatalf("dev upload = %d %s", rec.Code, rec.Body)
	}
	// A released version is not replaced by other bytes (allow_once).
	if rec := e.do(http.MethodPut, "/repository/php/packages/upload/acme/widget/1.2.0", packageZip(t, "", manifest)); rec.Code != http.StatusConflict {
		t.Fatalf("republish with other bytes = %d %s", rec.Code, rec.Body)
	}
	// The name in composer.json must match the path.
	if rec := e.do(http.MethodPut, "/repository/php/packages/upload/acme/other/1.0.0", zipped); rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched name = %d", rec.Code)
	}
	// Not a package.
	if rec := e.do(http.MethodPut, "/repository/php/packages/upload/acme/widget/1.3.0", []byte("not a zip")); rec.Code != http.StatusBadRequest {
		t.Fatalf("garbage = %d", rec.Code)
	}

	root := e.json("/repository/php/packages.json")
	if root["metadata-url"] != "https://hangar.example.com/repository/php/p2/%package%.json" {
		t.Fatalf("packages.json = %v", root)
	}
	if av, _ := root["available-packages"].([]any); len(av) != 1 || av[0] != "acme/widget" {
		t.Fatalf("available-packages = %v", root["available-packages"])
	}
	stable := versions(t, e.json("/repository/php/p2/acme/widget.json"), "acme/widget")
	v := stable["1.2.0"]
	if v == nil || len(stable) != 1 {
		t.Fatalf("stable versions = %v", stable)
	}
	sum := sha1.Sum(zipped)
	dist := v["dist"].(map[string]any)
	if dist["shasum"] != hex.EncodeToString(sum[:]) || dist["type"] != "zip" || v["require"].(map[string]any)["psr/log"] != "^3.0" {
		t.Fatalf("version 1.2.0 = %v", v)
	}
	if dev := versions(t, e.json("/repository/php/p2/acme/widget~dev.json"), "acme/widget"); dev["2.0.x-dev"] == nil || len(dev) != 1 {
		t.Fatalf("dev versions = %v", dev)
	}
	u := strings.TrimPrefix(dist["url"].(string), "https://hangar.example.com")
	if rec := e.do(http.MethodGet, u, nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), zipped) {
		t.Fatalf("dist %s = %d", u, rec.Code)
	}
	if rec := e.do(http.MethodGet, "/repository/php/p2/acme/missing.json", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown package = %d", rec.Code)
	}
	c, err := e.env.Components.GetComponent(t.Context(), repo.ID, "acme", "widget", "1.2.0")
	if err != nil || c.Attributes["description"] != "A widget" {
		t.Fatalf("component = %+v %v", c, err)
	}
}

// fakePackagist serves Composer 2 metadata, minified, whose dists are
// GitHub API zipballs; codeload.github.com serves the archive.
type fakePackagist struct {
	zip      []byte
	codeload atomic.Int32
	api      atomic.Int32
}

func (f *fakePackagist) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Host == "codeload.github.com" && (r.URL.Path == "/psr/log/legacy.zip/abc123" || r.URL.Path == "/psr/log/legacy.zip/def456"):
		f.codeload.Add(1)
		_, _ = w.Write(f.zip)
	case r.URL.Host == "api.github.com":
		f.api.Add(1)
		w.WriteHeader(http.StatusForbidden) // rate limited
	case r.URL.Path == "/p2/psr/log.json":
		_ = json.NewEncoder(w).Encode(map[string]any{"minified": "composer/2.0", "packages": map[string]any{"psr/log": []any{
			map[string]any{"name": "psr/log", "version": "3.0.1", "license": []string{"MIT"}, "require": map[string]any{"php": ">=8.0.0"},
				"dist": map[string]any{"type": "zip", "url": "https://api.github.com/repos/psr/log/zipball/abc123", "reference": "abc123", "shasum": ""}},
			map[string]any{"version": "3.0.0", "require": "__unset",
				// A sha1 the archive does not have.
				"dist": map[string]any{"type": "zip", "url": "https://api.github.com/repos/psr/log/zipball/def456", "reference": "def456", "shasum": "0000000000000000000000000000000000000000"}},
		}}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestProxyAndGroup(t *testing.T) {
	e := newEnv(t)
	proxyRepo := e.env.AddRepo(t, &core.Repository{Name: "packagist", Format: composer.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: composer.DefaultRemoteURL, MetadataTTL: core.Duration(time.Hour)}}})
	e.env.AddRepo(t, &core.Repository{Name: "php", Format: composer.Name, Type: core.RepoHosted})
	e.env.AddRepo(t, &core.Repository{Name: "php-all", Format: composer.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"php", "packagist"}, WriteMember: "php"}}})
	hub := &fakePackagist{zip: packageZip(t, "psr-log-abc123/", `{"name":"psr/log","license":"MIT"}`)}
	e.env.Upstreams.Set("packagist", hub)
	for _, r := range []string{"packagist", "php", "php-all"} {
		e.env.AuthZ.Grant("alice", "repo:"+r+":read")
	}
	e.env.AuthZ.Grant("alice", "repo:php:write")
	e.env.AuthZ.Grant("alice", "repo:php-all:write")

	// Minified metadata expanded; dist URLs rewritten to the proxy.
	vs := versions(t, e.json("/repository/packagist/p2/psr/log.json"), "psr/log")
	if len(vs) != 2 || vs["3.0.0"]["require"] != nil || vs["3.0.0"]["license"] == nil {
		t.Fatalf("expanded versions = %v", vs)
	}
	u := vs["3.0.1"]["dist"].(map[string]any)["url"].(string)
	if !strings.HasPrefix(u, "https://hangar.example.com/repository/packagist/dists/psr/log/3.0.1/abc123.zip") {
		t.Fatalf("dist url = %s", u)
	}
	if root := e.json("/repository/packagist/packages.json"); root["available-packages"] != nil {
		t.Fatalf("a proxy listed its packages: %v", root)
	}
	// The archive comes from codeload.github.com (not the rate-limited API), once.
	for range 2 {
		if rec := e.do(http.MethodGet, strings.TrimPrefix(u, "https://hangar.example.com"), nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), hub.zip) {
			t.Fatalf("proxied dist = %d %s", rec.Code, rec.Body)
		}
	}
	if hub.codeload.Load() != 1 || hub.api.Load() != 0 {
		t.Fatalf("codeload %d, api %d", hub.codeload.Load(), hub.api.Load())
	}
	if c, err := e.env.Components.GetComponent(t.Context(), proxyRepo.ID, "psr", "log", "3.0.1"); err != nil || c.Attributes["license"] == nil {
		t.Fatalf("cached version keeps no license: %+v %v", c, err)
	}
	// An archive whose sha1 is not the one the metadata lists is refused, not stored.
	if rec := e.do(http.MethodGet, "/repository/packagist/dists/psr/log/3.0.0/def456.zip", nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("archive with another sha1 = %d %s", rec.Code, rec.Body)
	}
	if _, err := e.env.Components.GetAsset(t.Context(), proxyRepo.ID, "dists/psr/log/3.0.0/def456.zip"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("archive with another sha1 was stored: %v", err)
	}

	// Group: uploads through the group land in the write member; both are listed.
	if rec := e.do(http.MethodPut, "/repository/php-all/packages/upload/acme/widget/1.0.0", packageZip(t, "", `{"name":"acme/widget"}`)); rec.Code != http.StatusCreated {
		t.Fatalf("upload through the group = %d %s", rec.Code, rec.Body)
	}
	if vs := versions(t, e.json("/repository/php-all/p2/acme/widget.json"), "acme/widget"); vs["1.0.0"] == nil {
		t.Fatalf("group lacks the hosted package: %v", vs)
	}
	gv := versions(t, e.json("/repository/php-all/p2/psr/log.json"), "psr/log")
	gu := gv["3.0.1"]["dist"].(map[string]any)["url"].(string)
	if !strings.Contains(gu, "/repository/php-all/dists/psr/log/3.0.1/abc123.zip") {
		t.Fatalf("group dist url = %s", gu)
	}
	if rec := e.do(http.MethodGet, strings.TrimPrefix(gu, "https://hangar.example.com"), nil); rec.Code != http.StatusOK {
		t.Fatalf("group dist = %d %s", rec.Code, rec.Body)
	}
	if root := e.json("/repository/php-all/packages.json"); root["available-packages"] != nil {
		t.Fatalf("a group with a proxy listed its packages: %v", root)
	}
	// A proxy takes no uploads.
	if rec := e.do(http.MethodPut, "/repository/packagist/packages/upload/acme/x/1.0.0", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("upload to a proxy = %d", rec.Code)
	}
}

func TestValidate(t *testing.T) {
	f := composer.New()
	for _, remote := range []string{"https://repo.packagist.org/packages.json", "https://x/?q=1"} {
		if err := f.Validate(&core.Repository{Name: "p", Format: "composer", Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: remote}}}); err == nil {
			t.Errorf("remote %s accepted", remote)
		}
	}
	if err := f.Validate(&core.Repository{Name: "p", Format: "composer", Type: core.RepoHosted, Config: core.RepoConfig{Format: map[string]any{"x": 1}}}); err == nil {
		t.Error("format settings accepted")
	}
}

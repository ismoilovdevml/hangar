package conda_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/conda"
)

// condaPkg builds a .conda package: a zip holding metadata.json,
// info-*.tar.zst with info/index.json, and pkg-*.tar.zst.
func condaPkg(t *testing.T, index map[string]any) []byte {
	t.Helper()
	stem := index["name"].(string) + "-" + index["version"].(string) + "-" + index["build"].(string)
	tarZst := func(files map[string][]byte) []byte {
		var tb bytes.Buffer
		tw := tar.NewWriter(&tb)
		for name, data := range files {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			_, _ = tw.Write(data)
		}
		_ = tw.Close()
		var zb bytes.Buffer
		zw, err := zstd.NewWriter(&zb)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = zw.Write(tb.Bytes())
		_ = zw.Close()
		return zb.Bytes()
	}
	idx, _ := json.Marshal(index)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"metadata.json", []byte(`{"conda_pkg_format_version": 2}`)},
		{"pkg-" + stem + ".tar.zst", tarZst(map[string][]byte{"lib/libdemo.so": []byte("ELF")})},
		{"info-" + stem + ".tar.zst", tarZst(map[string][]byte{"info/index.json": idx, "info/about.json": []byte(`{}`)})},
	} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(f.data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func demoIndex(version, build, subdir string) map[string]any {
	return map[string]any{"name": "dwh-utils", "version": version, "build": build, "build_number": 0,
		"subdir": subdir, "license": "Apache-2.0", "depends": []string{"python >=3.11", "pyarrow"}, "timestamp": 1765500000000}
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
	return &env{t: t, env: e, h: formats.NewHandler(e.Deps(), conda.New())}
}

func (e *env) do(method, path string, body []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.SetBasicAuth("alice", "secret")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) repodata(path string) map[string]map[string]any {
	e.t.Helper()
	rec := e.do(http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, key := range []string{"packages", "packages.conda"} {
		m, ok := doc[key].(map[string]any)
		if !ok {
			e.t.Fatalf("%s has no %q: %v", path, key, doc)
		}
		for file, rec := range m {
			out[file] = rec.(map[string]any)
		}
	}
	return out
}

func TestHosted(t *testing.T) {
	e := newEnv(t)
	repo := e.env.AddRepo(t, &core.Repository{Name: "conda-local", Format: conda.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}}})
	e.env.AuthZ.Grant("alice", "repo:conda-local:write")
	e.env.AuthZ.Grant("alice", "repo:conda-local:read")

	linux := condaPkg(t, demoIndex("1.4.0", "py311_0", "linux-64"))
	if rec := e.do(http.MethodPut, "/repository/conda-local/linux-64/dwh-utils-1.4.0-py311_0.conda", linux); rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	osx := condaPkg(t, demoIndex("1.4.0", "py311_0", "osx-arm64"))
	if rec := e.do(http.MethodPut, "/repository/conda-local/osx-arm64/dwh-utils-1.4.0-py311_0.conda", osx); rec.Code != http.StatusCreated {
		t.Fatalf("second build = %d %s", rec.Code, rec.Body)
	}
	tarball, err := os.ReadFile("testdata/tinylib-0.3.1-pyh_0.tar.bz2")
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.do(http.MethodPut, "/repository/conda-local/noarch/tinylib-0.3.1-pyh_0.tar.bz2", tarball); rec.Code != http.StatusCreated {
		t.Fatalf("tar.bz2 upload = %d %s", rec.Code, rec.Body)
	}

	// Refused: another subdir than the package was built for, a name the
	// index does not have, garbage, and other bytes for a released file.
	for _, c := range []struct {
		path string
		body []byte
		code int
	}{
		{"/repository/conda-local/linux-aarch64/dwh-utils-1.4.0-py311_0.conda", linux, http.StatusBadRequest},
		{"/repository/conda-local/linux-64/dwh-tools-1.4.0-py311_0.conda", linux, http.StatusBadRequest},
		{"/repository/conda-local/linux-64/dwh-utils-1.5.0-py311_0.conda", []byte("not a package"), http.StatusBadRequest},
		{"/repository/conda-local/linux-64/dwh-utils-1.4.0-py311_0.zip", linux, http.StatusBadRequest},
		{"/repository/conda-local/linux-64/dwh-utils-1.4.0-py311_0.conda", condaPkg(t, map[string]any{"name": "dwh-utils", "version": "1.4.0", "build": "py311_0", "subdir": "linux-64", "license": "MIT"}), http.StatusConflict},
	} {
		if rec := e.do(http.MethodPut, c.path, c.body); rec.Code != c.code {
			t.Errorf("PUT %s = %d %s, want %d", c.path, rec.Code, rec.Body, c.code)
		}
	}

	pkgs := e.repodata("/repository/conda-local/linux-64/repodata.json")
	rec := pkgs["dwh-utils-1.4.0-py311_0.conda"]
	sum := md5.Sum(linux)
	if len(pkgs) != 1 || rec == nil || rec["md5"] != hex.EncodeToString(sum[:]) || rec["size"] != float64(len(linux)) ||
		rec["license"] != "Apache-2.0" || rec["depends"].([]any)[1] != "pyarrow" || rec["subdir"] != "linux-64" {
		t.Fatalf("linux-64 repodata = %v", pkgs)
	}
	if noarch := e.repodata("/repository/conda-local/noarch/repodata.json"); noarch["tinylib-0.3.1-pyh_0.tar.bz2"]["noarch"] != "python" {
		t.Fatalf("noarch repodata = %v", noarch)
	}
	// A subdir without packages is an empty document, not a 404.
	if empty := e.repodata("/repository/conda-local/win-64/repodata.json"); len(empty) != 0 {
		t.Fatalf("win-64 repodata = %v", empty)
	}
	if rec := e.do(http.MethodGet, "/repository/conda-local/linux-64/repodata.json.zst", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("hosted repodata.json.zst = %d", rec.Code)
	}
	if rec := e.do(http.MethodGet, "/repository/conda-local/linux-64/dwh-utils-1.4.0-py311_0.conda", nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), linux) {
		t.Fatalf("download = %d", rec.Code)
	}

	// One component per version, one asset per build; the license is kept.
	c, err := e.env.Components.GetComponent(t.Context(), repo.ID, "", "dwh-utils", "1.4.0")
	if err != nil || c.Attributes["license"] == nil {
		t.Fatalf("component = %+v %v", c, err)
	}
	// A quarantined version leaves repodata and cannot be downloaded.
	e.env.Components.SetQuarantined(c.ID, true)
	if pkgs := e.repodata("/repository/conda-local/linux-64/repodata.json"); len(pkgs) != 0 {
		t.Fatalf("quarantined package listed: %v", pkgs)
	}
	if rec := e.do(http.MethodGet, "/repository/conda-local/linux-64/dwh-utils-1.4.0-py311_0.conda", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("quarantined download = %d", rec.Code)
	}
}

type fakeForge struct {
	pkg       []byte
	repodata  atomic.Int32
	downloads atomic.Int32
}

func (f *fakeForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/conda-forge/linux-64/repodata.json":
		f.repodata.Add(1)
		_, _ = w.Write([]byte(`{"info":{"subdir":"linux-64"},"packages":{},"packages.conda":{"dwh-utils-2.0.0-py312_0.conda":{"name":"dwh-utils"}}}`))
	case "/conda-forge/linux-64/dwh-utils-2.0.0-py312_0.conda":
		f.downloads.Add(1)
		_, _ = w.Write(f.pkg)
	case "/conda-forge/linux-64/dwh-utils-2.0.0-py313_0.conda":
		_, _ = w.Write(f.pkg) // bytes of another build
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestProxy(t *testing.T) {
	e := newEnv(t)
	proxy := e.env.AddRepo(t, &core.Repository{Name: "conda-forge", Format: conda.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: conda.DefaultRemoteURL, MetadataTTL: core.Duration(time.Hour)}}})
	forge := &fakeForge{pkg: condaPkg(t, demoIndex("2.0.0", "py312_0", "linux-64"))}
	e.env.Upstreams.Set("conda-forge", forge)
	e.env.AuthZ.Grant("alice", "repo:conda-forge:read")

	for range 2 {
		if pkgs := e.repodata("/repository/conda-forge/linux-64/repodata.json"); pkgs["dwh-utils-2.0.0-py312_0.conda"] == nil {
			t.Fatalf("proxied repodata = %v", pkgs)
		}
		if rec := e.do(http.MethodGet, "/repository/conda-forge/linux-64/dwh-utils-2.0.0-py312_0.conda", nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), forge.pkg) {
			t.Fatalf("proxied package = %d", rec.Code)
		}
	}
	if forge.repodata.Load() != 1 || forge.downloads.Load() != 1 {
		t.Fatalf("remote fetched repodata %d times, the package %d times", forge.repodata.Load(), forge.downloads.Load())
	}
	c, err := e.env.Components.GetComponent(t.Context(), proxy.ID, "", "dwh-utils", "2.0.0")
	if err != nil || c.Attributes["license"] == nil {
		t.Fatalf("cached package keeps no license: %+v %v", c, err)
	}
	// Bytes whose index.json names another build are refused, not stored.
	if rec := e.do(http.MethodGet, "/repository/conda-forge/linux-64/dwh-utils-2.0.0-py313_0.conda", nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("mismatched package = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do(http.MethodGet, "/repository/conda-forge/linux-64/repodata_shards.msgpack.zst", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("sharded repodata = %d", rec.Code)
	}
	if rec := e.do(http.MethodPut, "/repository/conda-forge/linux-64/dwh-utils-2.0.0-py312_0.conda", forge.pkg); rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusBadRequest {
		t.Fatalf("upload to a proxy = %d", rec.Code)
	}
}

func TestValidate(t *testing.T) {
	f := conda.New()
	ok := []*core.Repository{
		{Name: "c", Format: conda.Name, Type: core.RepoHosted},
		{Name: "c", Format: conda.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: conda.DefaultRemoteURL}}},
	}
	for _, r := range ok {
		if err := f.Validate(r); err != nil {
			t.Errorf("%s: %v", r.Type, err)
		}
	}
	bad := []*core.Repository{
		{Name: "c", Format: conda.Name, Type: core.RepoGroup, Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"a"}}}},
		{Name: "c", Format: conda.Name, Type: core.RepoHosted, Config: core.RepoConfig{Format: map[string]any{"x": 1}}},
		{Name: "c", Format: conda.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://conda.anaconda.org/conda-forge/linux-64/repodata.json"}}},
	}
	for _, r := range bad {
		if err := f.Validate(r); err == nil {
			t.Errorf("%s %v accepted", r.Type, r.Config)
		}
	}
	c := f.Coordinates(&core.Asset{Path: "linux-64/apache-airflow-providers-1.2.0-py_0.tar.bz2"})
	if c.Name != "apache-airflow-providers" || c.Version != "1.2.0" || c.Extra["build"] != "py_0" || c.Extra["subdir"] != "linux-64" {
		t.Fatalf("coordinates = %+v", c)
	}
	if !strings.HasSuffix(conda.DefaultRemoteURL, "/") {
		t.Fatal("the default remote must end with a slash")
	}
}

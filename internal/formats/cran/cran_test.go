package cran_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/cran"
)

// description renders a DESCRIPTION file; built marks a binary package.
func description(name, version string, built bool) string {
	d := "Package: " + name + "\nType: Package\nTitle: Churn Scoring Helpers\nVersion: " + version + "\n" +
		"Depends: R (>= 4.1.0)\nImports: data.table (>= 1.14),\n    arrow\nLicense: MIT + file LICENSE\nNeedsCompilation: no\n" +
		"Packaged: 2026-12-01 10:00:00 UTC; ci\n"
	if built {
		d += "Built: R 4.4.2; ; 2026-12-01 10:05:00 UTC; windows\n"
	}
	return d
}

// tarGz builds a gzipped tar holding {name}/DESCRIPTION and an R file: a
// source package, or a macOS binary when the DESCRIPTION has Built.
func tarGz(t *testing.T, name, desc string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, data string }{
		{name + "/DESCRIPTION", desc},
		{name + "/R/score.R", "score <- function(x) x\n"},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(f.data))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// winZip builds a Windows binary package.
func winZip(t *testing.T, name, desc string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name + "/DESCRIPTION")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(desc))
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
	return &env{t: t, env: e, h: formats.NewHandler(e.Deps(), cran.New())}
}

func (e *env) do(method, path string, body []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.SetBasicAuth("alice", "secret")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// index reads a PACKAGES file into records keyed by "name version".
func (e *env) index(path string) map[string]map[string]string {
	e.t.Helper()
	rec := e.do(http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	data := rec.Body.Bytes()
	if strings.HasSuffix(path, ".gz") {
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			e.t.Fatalf("%s is not gzipped: %v", path, err)
		}
		if data, err = io.ReadAll(zr); err != nil {
			e.t.Fatal(err)
		}
	}
	out := map[string]map[string]string{}
	for _, block := range strings.Split(strings.TrimSpace(string(data)), "\n\n") {
		if block == "" {
			continue
		}
		m := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(line, ": ")
			if !ok {
				e.t.Fatalf("%s: line %q is no field", path, line)
			}
			m[k] = v
		}
		out[m["Package"]+" "+m["Version"]] = m
	}
	return out
}

func TestHosted(t *testing.T) {
	e := newEnv(t)
	repo := e.env.AddRepo(t, &core.Repository{Name: "r-local", Format: cran.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}}})
	e.env.AuthZ.Grant("alice", "repo:r-local:write")
	e.env.AuthZ.Grant("alice", "repo:r-local:read")

	v1 := tarGz(t, "churnR", description("churnR", "0.9-1", false))
	v2 := tarGz(t, "churnR", description("churnR", "1.0.0", false))
	win := winZip(t, "churnR", description("churnR", "1.0.0", true))
	for _, u := range []struct {
		path string
		body []byte
	}{
		{"/repository/r-local/src/contrib/churnR_0.9-1.tar.gz", v1},
		{"/repository/r-local/src/contrib/churnR_1.0.0.tar.gz", v2},
		{"/repository/r-local/bin/windows/contrib/4.4/churnR_1.0.0.zip", win},
	} {
		if rec := e.do(http.MethodPut, u.path, u.body); rec.Code != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s", u.path, rec.Code, rec.Body)
		}
	}

	// Refused: a DESCRIPTION naming another version, a source package as a
	// binary, garbage, a path R never reads, an index, and other bytes for
	// a released file.
	for _, c := range []struct {
		path string
		body []byte
		code int
	}{
		{"/repository/r-local/src/contrib/churnR_1.1.0.tar.gz", v2, http.StatusBadRequest},
		{"/repository/r-local/bin/macosx/big-sur-arm64/contrib/4.4/churnR_1.0.0.tgz", v2, http.StatusBadRequest},
		{"/repository/r-local/src/contrib/churnR_2.0.0.tar.gz", []byte("not a package"), http.StatusBadRequest},
		{"/repository/r-local/src/churnR_1.0.0.tar.gz", v2, http.StatusBadRequest},
		{"/repository/r-local/src/contrib/PACKAGES", []byte("Package: x\n"), http.StatusBadRequest},
		{"/repository/r-local/src/contrib/Archive/churnR/churnR_0.9-1.tar.gz", v1, http.StatusBadRequest},
		{"/repository/r-local/src/contrib/churnR_1.0.0.tar.gz", tarGz(t, "churnR", description("churnR", "1.0.0", false)+"Note: rebuilt\n"), http.StatusConflict},
	} {
		if rec := e.do(http.MethodPut, c.path, c.body); rec.Code != c.code {
			t.Errorf("PUT %s = %d %s, want %d", c.path, rec.Code, rec.Body, c.code)
		}
	}

	// PACKAGES lists every version (R installs the newest), with the
	// DESCRIPTION fields R reads, continuation lines joined, and MD5sum.
	src := e.index("/repository/r-local/src/contrib/PACKAGES")
	sum := md5.Sum(v2)
	rec := src["churnR 1.0.0"]
	if len(src) != 2 || src["churnR 0.9-1"] == nil || rec["MD5sum"] != hex.EncodeToString(sum[:]) ||
		rec["Imports"] != "data.table (>= 1.14), arrow" || rec["License"] != "MIT + file LICENSE" || rec["Title"] != "" {
		t.Fatalf("src/contrib/PACKAGES = %v", src)
	}
	if gz := e.index("/repository/r-local/src/contrib/PACKAGES.gz"); len(gz) != 2 {
		t.Fatalf("PACKAGES.gz = %v", gz)
	}
	if rec := e.do(http.MethodGet, "/repository/r-local/src/contrib/PACKAGES.rds", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("PACKAGES.rds = %d, want 404 so R reads PACKAGES.gz", rec.Code)
	}
	if bin := e.index("/repository/r-local/bin/windows/contrib/4.4/PACKAGES"); len(bin) != 1 || bin["churnR 1.0.0"] == nil {
		t.Fatalf("windows PACKAGES = %v", bin)
	}
	// A contrib directory without packages is an empty index, not a 404.
	if empty := e.index("/repository/r-local/bin/macosx/big-sur-arm64/contrib/4.4/PACKAGES"); len(empty) != 0 {
		t.Fatalf("empty macOS PACKAGES = %v", empty)
	}

	// Downloads, the current path and Archive/ alike.
	for _, p := range []string{"/repository/r-local/src/contrib/churnR_0.9-1.tar.gz", "/repository/r-local/src/contrib/Archive/churnR/churnR_0.9-1.tar.gz"} {
		if rec := e.do(http.MethodGet, p, nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), v1) {
			t.Fatalf("GET %s = %d", p, rec.Code)
		}
	}
	// Meta/archive.rds lists every source version for
	// remotes::install_version (an R serialization, gzipped).
	ar := e.do(http.MethodGet, "/repository/r-local/src/contrib/Meta/archive.rds", nil)
	if ar.Code != http.StatusOK {
		t.Fatalf("hosted Meta/archive.rds = %d", ar.Code)
	}
	zr, err := gzip.NewReader(bytes.NewReader(ar.Body.Bytes()))
	if err != nil {
		t.Fatalf("archive.rds is not gzipped: %v", err)
	}
	rds, _ := io.ReadAll(zr)
	if !bytes.HasPrefix(rds, []byte("X\n")) || !bytes.Contains(rds, []byte("churnR/churnR_0.9-1.tar.gz")) ||
		!bytes.Contains(rds, []byte("churnR/churnR_1.0.0.tar.gz")) || bytes.Contains(rds, []byte(".zip")) {
		t.Fatalf("archive.rds = %q", rds)
	}
	if rec := e.do(http.MethodGet, "/repository/r-local/src/contrib/Meta/current.rds", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("hosted Meta/current.rds = %d", rec.Code)
	}

	// One component per version holding the source and the binary; the
	// license is kept for license policies.
	c, err := e.env.Components.GetComponent(t.Context(), repo.ID, "", "churnR", "1.0.0")
	if err != nil || c.Attributes["license"] == nil {
		t.Fatalf("component = %+v %v", c, err)
	}
	// A quarantined version leaves the index and cannot be downloaded.
	e.env.Components.SetQuarantined(c.ID, true)
	if src := e.index("/repository/r-local/src/contrib/PACKAGES"); len(src) != 1 || src["churnR 1.0.0"] != nil {
		t.Fatalf("quarantined version listed: %v", src)
	}
	if rec := e.do(http.MethodGet, "/repository/r-local/bin/windows/contrib/4.4/churnR_1.0.0.zip", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("quarantined download = %d", rec.Code)
	}
}

type fakeCRAN struct {
	current, archived, wrong []byte
	index, downloads         atomic.Int32
}

func (f *fakeCRAN) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/src/contrib/PACKAGES.gz":
		f.index.Add(1)
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write([]byte("Package: jsonlite\nVersion: 1.8.9\n"))
		_ = zw.Close()
		_, _ = w.Write(buf.Bytes())
	case "/src/contrib/jsonlite_1.8.9.tar.gz":
		f.downloads.Add(1)
		_, _ = w.Write(f.current)
	case "/src/contrib/Archive/jsonlite/jsonlite_1.8.0.tar.gz":
		_, _ = w.Write(f.archived)
	case "/src/contrib/jsonlite_1.9.0.tar.gz":
		_, _ = w.Write(f.wrong) // the bytes of another version
	case "/src/contrib/Meta/archive.rds":
		_, _ = w.Write([]byte("RDS"))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestProxy(t *testing.T) {
	e := newEnv(t)
	proxy := e.env.AddRepo(t, &core.Repository{Name: "cran", Format: cran.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: cran.DefaultRemoteURL, MetadataTTL: core.Duration(time.Hour)}}})
	remote := &fakeCRAN{
		current:  tarGz(t, "jsonlite", description("jsonlite", "1.8.9", false)),
		archived: tarGz(t, "jsonlite", description("jsonlite", "1.8.0", false)),
		wrong:    tarGz(t, "jsonlite", description("jsonlite", "1.8.9", false)),
	}
	e.env.Upstreams.Set("cran", remote)
	e.env.AuthZ.Grant("alice", "repo:cran:read")

	for range 2 {
		if idx := e.index("/repository/cran/src/contrib/PACKAGES.gz"); idx["jsonlite 1.8.9"] == nil {
			t.Fatalf("proxied PACKAGES.gz = %v", idx)
		}
		if rec := e.do(http.MethodGet, "/repository/cran/src/contrib/jsonlite_1.8.9.tar.gz", nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), remote.current) {
			t.Fatalf("proxied package = %d", rec.Code)
		}
	}
	if remote.index.Load() != 1 || remote.downloads.Load() != 1 {
		t.Fatalf("remote fetched PACKAGES.gz %d times, the package %d times", remote.index.Load(), remote.downloads.Load())
	}
	c, err := e.env.Components.GetComponent(t.Context(), proxy.ID, "", "jsonlite", "1.8.9")
	if err != nil || c.Attributes["license"] == nil {
		t.Fatalf("cached package keeps no license: %+v %v", c, err)
	}
	// An archived version comes from Archive/ on the remote and is cached
	// under the current path: both paths serve the same copy afterwards.
	for _, p := range []string{"/repository/cran/src/contrib/Archive/jsonlite/jsonlite_1.8.0.tar.gz", "/repository/cran/src/contrib/jsonlite_1.8.0.tar.gz"} {
		if rec := e.do(http.MethodGet, p, nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), remote.archived) {
			t.Fatalf("GET %s = %d %s", p, rec.Code, rec.Body)
		}
	}
	// Bytes whose DESCRIPTION names another version are refused, not stored.
	if rec := e.do(http.MethodGet, "/repository/cran/src/contrib/jsonlite_1.9.0.tar.gz", nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("mismatched package = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do(http.MethodGet, "/repository/cran/src/contrib/Meta/archive.rds", nil); rec.Code != http.StatusOK || rec.Body.String() != "RDS" {
		t.Fatalf("Meta/archive.rds = %d", rec.Code)
	}
	if rec := e.do(http.MethodPut, "/repository/cran/src/contrib/jsonlite_1.8.9.tar.gz", remote.current); rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusBadRequest {
		t.Fatalf("upload to a proxy = %d", rec.Code)
	}
}

func TestValidate(t *testing.T) {
	f := cran.New()
	ok := []*core.Repository{
		{Name: "r", Format: cran.Name, Type: core.RepoHosted},
		{Name: "r", Format: cran.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: cran.DefaultRemoteURL}}},
		{Name: "r", Format: cran.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://packagemanager.posit.co/cran/latest"}}},
	}
	for _, r := range ok {
		if err := f.Validate(r); err != nil {
			t.Errorf("%s: %v", r.Type, err)
		}
	}
	bad := []*core.Repository{
		{Name: "r", Format: cran.Name, Type: core.RepoGroup, Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"a"}}}},
		{Name: "r", Format: cran.Name, Type: core.RepoHosted, Config: core.RepoConfig{Format: map[string]any{"x": 1}}},
		{Name: "r", Format: cran.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://cloud.r-project.org/src/contrib/"}}},
	}
	for _, r := range bad {
		if err := f.Validate(r); err == nil {
			t.Errorf("%s %v accepted", r.Type, r.Config)
		}
	}
	for path, want := range map[string][3]string{
		"src/contrib/data.table_1.16.4.tar.gz":                    {"data.table", "1.16.4", "source"},
		"bin/windows/contrib/4.4/Rcpp_1.0.13-1.zip":               {"Rcpp", "1.0.13-1", "win.binary"},
		"bin/macosx/big-sur-arm64/contrib/4.4/arrow_17.0.0.1.tgz": {"arrow", "17.0.0.1", "mac.binary"},
	} {
		c := f.Coordinates(&core.Asset{Path: path})
		if c.Name != want[0] || c.Version != want[1] || c.Extra["type"] != want[2] {
			t.Errorf("coordinates of %s = %+v", path, c)
		}
	}
	if !strings.HasSuffix(cran.DefaultRemoteURL, "/") {
		t.Fatal("the default remote must end with a slash")
	}
}

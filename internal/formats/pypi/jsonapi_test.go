package pypi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

type jsonDoc struct {
	Info struct {
		Name           string            `json:"name"`
		Version        string            `json:"version"`
		Summary        *string           `json:"summary"`
		RequiresPython *string           `json:"requires_python"`
		RequiresDist   []string          `json:"requires_dist"`
		Classifiers    []string          `json:"classifiers"`
		ProjectURLs    map[string]string `json:"project_urls"`
		Yanked         bool              `json:"yanked"`
		YankedReason   *string           `json:"yanked_reason"`
		ReleaseURL     string            `json:"release_url"`
	} `json:"info"`
	Releases map[string][]jsonFileDoc `json:"releases"`
	URLs     []jsonFileDoc            `json:"urls"`
	Vulns    []any                    `json:"vulnerabilities"`
}

type jsonFileDoc struct {
	Filename      string            `json:"filename"`
	URL           string            `json:"url"`
	Digests       map[string]string `json:"digests"`
	PackageType   string            `json:"packagetype"`
	PythonVersion string            `json:"python_version"`
	Size          int64             `json:"size"`
	UploadTime    string            `json:"upload_time"`
	Yanked        bool              `json:"yanked"`
}

func getJSONDoc(t *testing.T, f *fixture, path string) jsonDoc {
	t.Helper()
	rec := f.get(t, path, "", "bob", "secret")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("GET %s content type = %q", path, ct)
	}
	var d jsonDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return d
}

// The JSON API that Poetry, Renovate and Dependabot read: the latest final
// release with its files and every release, metadata from the wheel's
// METADATA or, without a wheel, from the upload form.
func TestJSONAPI(t *testing.T) {
	f := newFixture(t)
	wheel := buildWheel(t, "tiny-pkg", "1.0.0", ">=3.9")
	f.upload(t, "/repository/pypi-hosted/", "tiny-pkg", "1.0.0", wheel)
	f.upload(t, "/repository/pypi-hosted/", "tiny-pkg", "1.0.0", fakeSdist("tiny-pkg", "1.0.0"))
	f.upload(t, "/repository/pypi-hosted/", "tiny-pkg", "0.9", fakeSdist("tiny-pkg", "0.9"))
	pre := fakeSdist("tiny-pkg", "2.0.0rc1")
	if rec := f.do(t, uploadRequest(t, "/repository/pypi-hosted/", "tiny-pkg", "2.0.0rc1", pre, map[string]string{
		"requires_dist": "requests>=2", "project_urls": "Source, https://example.com/tiny",
	})); rec.Code != http.StatusOK {
		t.Fatalf("upload rc = %d %s", rec.Code, rec.Body.String())
	}

	d := getJSONDoc(t, f, "/repository/pypi-hosted/pypi/tiny-pkg/json")
	if d.Info.Version != "1.0.0" {
		t.Errorf("latest = %q, want the highest final release 1.0.0", d.Info.Version)
	}
	if d.Info.Summary == nil || *d.Info.Summary != "test package" || d.Info.RequiresPython == nil || *d.Info.RequiresPython != ">=3.9" {
		t.Errorf("info from METADATA = %+v", d.Info)
	}
	if d.Info.Name != "tiny-pkg" || !strings.HasSuffix(d.Info.ReleaseURL, "/repository/pypi-hosted/pypi/tiny-pkg/1.0.0/") {
		t.Errorf("name %q, release_url %q", d.Info.Name, d.Info.ReleaseURL)
	}
	if len(d.Releases) != 3 || len(d.Releases["2.0.0rc1"]) != 1 || len(d.URLs) != 2 || d.Vulns == nil {
		t.Fatalf("releases %v, urls %d, vulnerabilities %v", d.Releases, len(d.URLs), d.Vulns)
	}
	byName := map[string]jsonFileDoc{}
	for _, u := range d.URLs {
		byName[u.Filename] = u
	}
	w := byName[wheel.filename]
	if w.PackageType != "bdist_wheel" || w.PythonVersion != "py3" || w.Digests["sha256"] != wheel.sha256() ||
		w.Size != int64(len(wheel.data)) || w.UploadTime == "" || !strings.Contains(w.URL, "/repository/pypi-hosted/packages/tiny-pkg/") {
		t.Errorf("wheel entry = %+v", w)
	}
	if s := byName["tiny_pkg-1.0.0.tar.gz"]; s.PackageType != "sdist" || s.PythonVersion != "source" {
		t.Errorf("sdist entry = %+v", s)
	}
	// The file URL from the JSON API downloads the file.
	if rec := f.get(t, strings.TrimPrefix(w.URL, "http://example.com"), "", "bob", "secret"); rec.Code != http.StatusOK || rec.Body.Len() != len(wheel.data) {
		t.Errorf("download %s = %d", w.URL, rec.Code)
	}

	// One release; without a wheel the upload form gives the metadata. The
	// version matches as PEP 440 (2.0rc1 is 2.0.0rc1).
	d = getJSONDoc(t, f, "/repository/pypi-hosted/pypi/tiny-pkg/2.0rc1/json")
	if d.Info.Version != "2.0.0rc1" || !slices.Equal(d.Info.RequiresDist, []string{"requests>=2"}) ||
		d.Info.ProjectURLs["Source"] != "https://example.com/tiny" || len(d.Info.Classifiers) != 2 || d.Releases != nil {
		t.Errorf("release 2.0.0rc1 = %+v, releases %v", d.Info, d.Releases)
	}

	// pypi.org's spellings: a trailing slash, a non-normalised name.
	if rec := f.get(t, "/repository/pypi-hosted/pypi/tiny-pkg/json/", "", "bob", "secret"); rec.Code != http.StatusOK {
		t.Errorf("trailing slash = %d", rec.Code)
	}
	rec := f.get(t, "/repository/pypi-hosted/pypi/Tiny_Pkg/1.0.0/json", "", "bob", "secret")
	if rec.Code != http.StatusMovedPermanently || !strings.HasSuffix(rec.Header().Get("Location"), "/pypi/tiny-pkg/1.0.0/json") {
		t.Errorf("non-normalised = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	for _, p := range []string{"/pypi/tiny-pkg/9.9/json", "/pypi/no-such-project/json"} {
		if rec := f.get(t, "/repository/pypi-hosted"+p, "", "bob", "secret"); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}

	// A yanked release is no longer the latest, and says so.
	req := httptest.NewRequest(http.MethodPost, "/repository/pypi-hosted/yank/tiny-pkg/1.0.0", strings.NewReader(`{"reason":"bad wheel"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("alice", "secret")
	if rec := f.do(t, req); rec.Code != http.StatusOK {
		t.Fatalf("yank = %d %s", rec.Code, rec.Body.String())
	}
	if d := getJSONDoc(t, f, "/repository/pypi-hosted/pypi/tiny-pkg/json"); d.Info.Version != "0.9" {
		t.Errorf("latest after yank = %q, want 0.9", d.Info.Version)
	}
	d = getJSONDoc(t, f, "/repository/pypi-hosted/pypi/tiny-pkg/1.0.0/json")
	if !d.Info.Yanked || d.Info.YankedReason == nil || *d.Info.YankedReason != "bad wheel" || !d.URLs[0].Yanked {
		t.Errorf("yanked release = %+v", d.Info)
	}
}

// A proxy answers from the remote's project page and reads the release's
// metadata through its PEP 658 file, which it caches like any other.
func TestJSONAPIProxy(t *testing.T) {
	f, rm, _ := newProxyFixture(t, time.Hour)
	d := getJSONDoc(t, f, "/repository/pypi-proxy/pypi/foo/json")
	if d.Info.Version != "1.0" || d.Info.Summary == nil || *d.Info.Summary != "test package" ||
		d.Info.RequiresPython == nil || *d.Info.RequiresPython != ">=3.9" {
		t.Fatalf("info = %+v", d.Info)
	}
	if len(d.Releases) != 3 || len(d.URLs) != 2 {
		t.Fatalf("releases %d, urls %d", len(d.Releases), len(d.URLs))
	}
	for _, u := range d.URLs {
		if !strings.HasPrefix(u.URL, "http://hangar.test/repository/pypi-proxy/packages/foo/") {
			t.Errorf("file URL %q is not served by the proxy", u.URL)
		}
	}
	before := rm.files.Load()
	getJSONDoc(t, f, "/repository/pypi-proxy/pypi/foo/1.0/json")
	if rm.files.Load() != before {
		t.Errorf("metadata fetched from the remote again: %d -> %d", before, rm.files.Load())
	}
}

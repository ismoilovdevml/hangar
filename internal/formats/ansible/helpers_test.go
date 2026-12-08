package ansible_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/ansible"
)

type fixture struct {
	env    *coretest.Env
	h      http.Handler
	hosted *core.Repository
	token  string // alice's token
}

// newFixture mounts the format with a private hosted repository
// "ansible-hosted". alice may write it (and the group "ansible-group"), bob
// may only read.
func newFixture(t *testing.T, mutate ...func(*coretest.Env, *core.Deps)) *fixture {
	t.Helper()
	env := coretest.NewEnv(t)
	f := &fixture{env: env}
	f.hosted = env.AddRepo(t, &core.Repository{Name: "ansible-hosted", Format: ansible.Name, Type: core.RepoHosted})
	env.Auth.AddUser("alice", "secret")
	env.Auth.AddUser("bob", "secret")
	f.token = env.Auth.AddToken("alice")
	env.AuthZ.Grant("alice", "repo:*:read", "repo:ansible-hosted:write", "repo:ansible-group:write")
	env.AuthZ.Grant("bob", "repo:*:read")
	deps := env.Deps()
	for _, m := range mutate {
		m(env, &deps)
	}
	f.h = formats.NewHandler(deps, ansible.New())
	return f
}

func (f *fixture) do(t *testing.T, method, path string, body []byte, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

// get sends GET with alice's token the way ansible-galaxy sends a
// configured token.
func (f *fixture) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodGet, path, nil, "Authorization", "Token "+f.token)
}

// getJSON GETs path as alice and decodes a 200 answer.
func (f *fixture) getJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	rec := f.get(t, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s: %v: %s", path, err, rec.Body)
	}
	return out
}

// entry is one tar entry of a collection built by collSpec.
type entry struct {
	hdr  tar.Header
	body string
}

// collSpec describes a collection tarball to build.
type collSpec struct {
	ns, name, version string
	// runtime is the content of meta/runtime.yml; empty leaves it out.
	runtime string
	// info overrides MANIFEST.json collection_info keys.
	info                map[string]any
	noManifest, noFiles bool
	// extra entries, written after the generated ones.
	extra []entry
}

// build returns the tarball ansible-galaxy collection build would write.
func (s collSpec) build(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(h tar.Header, body string) {
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		h.Mode = 0o644
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	info := map[string]any{
		"namespace": s.ns, "name": s.name, "version": s.version, "authors": []string{"Alice <alice@example.com>"},
		"readme": "README.md", "tags": []string{"tools"}, "description": "Test collection", "license": []string{"MIT"},
		"license_file": nil, "dependencies": map[string]string{}, "repository": "https://git.example.com/" + s.ns + "/" + s.name,
		"documentation": nil, "homepage": nil, "issues": nil,
	}
	for k, v := range s.info {
		info[k] = v
	}
	if !s.noManifest {
		m, _ := json.Marshal(map[string]any{"collection_info": info, "file_manifest_file": map[string]any{
			"name": "FILES.json", "ftype": "file", "chksum_type": "sha256", "format": 1}, "format": 1})
		add(tar.Header{Name: "MANIFEST.json"}, string(m))
	}
	if !s.noFiles {
		add(tar.Header{Name: "FILES.json"}, `{"files":[{"name":".","ftype":"dir","format":1}],"format":1}`)
	}
	add(tar.Header{Name: "README.md"}, "# "+s.ns+"."+s.name+"\n")
	add(tar.Header{Name: "plugins/", Typeflag: tar.TypeDir}, "")
	add(tar.Header{Name: "plugins/modules/hello.py"}, "print('hello')\n")
	if s.runtime != "" {
		add(tar.Header{Name: "meta/runtime.yml"}, s.runtime)
	}
	for _, e := range s.extra {
		add(e.hdr, e.body)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// publishBody is the multipart body ansible-galaxy collection publish
// sends: the sha256 field, then the file.
func publishBody(t *testing.T, filename string, tarball []byte, sum string) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	if sum != "" {
		_ = mw.WriteField("sha256", sum)
	}
	w, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(tarball)
	_ = mw.Close()
	return b.Bytes(), mw.FormDataContentType()
}

// publish posts tarball as filename to repo's v3 tree with auth (alice's
// token by default).
func (f *fixture) publish(t *testing.T, repo, filename string, tarball []byte, auth ...string) *httptest.ResponseRecorder {
	t.Helper()
	body, ct := publishBody(t, filename, tarball, sha256Hex(tarball))
	hdr := []string{"Content-Type", ct, "Authorization", "Token " + f.token}
	if len(auth) > 0 {
		hdr[3] = auth[0]
	}
	return f.do(t, http.MethodPost, "/repository/"+repo+"/api/v3/artifacts/collections/", body, hdr...)
}

// mustPublish publishes spec to repo and returns the tarball.
func (f *fixture) mustPublish(t *testing.T, repo string, spec collSpec) []byte {
	t.Helper()
	tarball := spec.build(t)
	if rec := f.publish(t, repo, ansible.ArtifactFile(spec.ns, spec.name, spec.version), tarball); rec.Code != http.StatusAccepted {
		t.Fatalf("publish %s.%s %s = %d %s", spec.ns, spec.name, spec.version, rec.Code, rec.Body)
	}
	return tarball
}

// v3Error decodes a Galaxy v3 error document and returns its only error.
func v3Error(t *testing.T, rec *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	var doc struct {
		Errors []map[string]string `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Errors) != 1 {
		t.Fatalf("not a v3 error document: %d %s", rec.Code, rec.Body)
	}
	e := doc.Errors[0]
	if e["status"] == "" || e["code"] == "" || e["title"] == "" || e["detail"] == "" {
		t.Errorf("incomplete v3 error: %v", e)
	}
	return e
}

// versionsOf lists the versions a version list answer names, in order.
func versionsOf(t *testing.T, doc map[string]any) []string {
	t.Helper()
	data, _ := doc["data"].([]any)
	var out []string
	for _, d := range data {
		out = append(out, d.(map[string]any)["version"].(string))
	}
	return out
}

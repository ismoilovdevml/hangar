package ansible_test

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats/ansible"
)

func TestDiscovery(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/repository/ansible-hosted/", "/repository/ansible-hosted/api/"} {
		doc := f.getJSON(t, p)
		av, _ := doc["available_versions"].(map[string]any)
		if av["v3"] != "v3/" || len(av) != 1 {
			t.Errorf("GET %s = %v", p, doc)
		}
	}
	for _, p := range []string{"/repository/ansible-hosted/v3/", "/repository/ansible-hosted/api/v3/"} {
		if doc := f.getJSON(t, p); doc["published"] == "" || doc["published"] == nil {
			t.Errorf("GET %s = %v", p, doc)
		}
	}
	// A private repository challenges anonymous clients with the v3 error body.
	rec := f.do(t, http.MethodGet, "/repository/ansible-hosted/", nil)
	if rec.Code != http.StatusUnauthorized || !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic ") {
		t.Fatalf("anonymous discovery = %d %v", rec.Code, rec.Header())
	}
	if e := v3Error(t, rec); e["status"] != "401" || e["code"] != "not_authenticated" {
		t.Errorf("401 body = %v", e)
	}
	// A public one answers anonymous clients.
	f.env.AddRepo(t, &core.Repository{Name: "ansible-public", Format: ansible.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{AnonymousRead: true}})
	if rec := f.do(t, http.MethodGet, "/repository/ansible-public/api/", nil); rec.Code != http.StatusOK {
		t.Errorf("anonymous discovery of a public repository = %d", rec.Code)
	}
}

func TestAuthorizationHeaderForms(t *testing.T) {
	f := newFixture(t)
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "tools", version: "1.0.0"})
	path := "/repository/ansible-hosted/v3/collections/acme/tools/versions/"
	basic := func(u, p string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(u+":"+p)) }
	for _, tc := range []struct {
		name, header string
		code         int
	}{
		{"token", "Token " + f.token, 200},
		{"token, any case", "token " + f.token, 200},
		{"bearer", "Bearer " + f.token, 200},
		{"basic password", basic("alice", "secret"), 200},
		{"basic token", basic("ci", f.token), 200},
		{"wrong token", "Token hgr_wrong", 401},
		{"wrong password", basic("alice", "nope"), 401},
		{"raw token", f.token, 401},
		{"empty token", "Token ", 401},
		{"unknown scheme", "Digest abc", 401},
		{"none", "", 401},
	} {
		rec := f.do(t, http.MethodGet, path, nil, "Authorization", tc.header)
		if rec.Code != tc.code {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
			continue
		}
		if tc.code == 401 {
			if e := v3Error(t, rec); e["code"] != "not_authenticated" || rec.Header().Get("WWW-Authenticate") == "" {
				t.Errorf("%s: %v %v", tc.name, e, rec.Header())
			}
		}
	}
	// A reader may not publish: 403 in the v3 shape.
	bob := f.env.Auth.AddToken("bob")
	rec := f.publish(t, "ansible-hosted", "acme-tools-2.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "2.0.0"}.build(t), "Token "+bob)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("publish as a reader = %d %s", rec.Code, rec.Body)
	}
	if e := v3Error(t, rec); e["status"] != "403" || e["code"] != "permission_denied" {
		t.Errorf("403 body = %v", e)
	}
	rec = f.publish(t, "ansible-hosted", "acme-tools-2.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "2.0.0"}.build(t), "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous publish = %d", rec.Code)
	}
}

func TestPublishAndInstall(t *testing.T) {
	f := newFixture(t)
	spec := collSpec{ns: "acme", name: "tools", version: "1.2.3", runtime: "---\nrequires_ansible: '>=2.15.0'\nplugin_routing: {}\n",
		info: map[string]any{"dependencies": map[string]string{"acme.base": ">=1.0.0"}, "homepage": "https://acme.example"}}
	tarball := spec.build(t)
	rec := f.publish(t, "ansible-hosted", "acme-tools-1.2.3.tar.gz", tarball)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body)
	}
	var pub map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &pub)
	task := pub["task"]
	if !strings.HasPrefix(task, "/repository/ansible-hosted/api/v3/imports/collections/") || !strings.HasSuffix(task, "/") {
		t.Fatalf("task = %q", task)
	}
	// The import is already done; ansible-galaxy stops polling at finished_at.
	tk := f.getJSON(t, task)
	if tk["state"] != "completed" || tk["finished_at"] == nil || tk["error"] != nil || tk["messages"] == nil {
		t.Errorf("task = %v", tk)
	}

	c, err := f.env.Components.GetComponent(t.Context(), f.hosted.ID, "acme", "tools", "1.2.3")
	if err != nil || c.PublishedBy != "alice" || c.Attributes["requires_ansible"] != ">=2.15.0" || c.Attributes["description"] != "Test collection" {
		t.Fatalf("component = %+v %v", c, err)
	}
	if _, err := f.env.Components.GetAsset(t.Context(), f.hosted.ID, "collections/acme/tools/acme-tools-1.2.3.tar.gz"); err != nil {
		t.Errorf("asset: %v", err)
	}
	if ev := f.env.Events.Published(core.EventComponentPublished); len(ev) != 1 {
		t.Errorf("published events = %d", len(ev))
	}

	// What ansible-galaxy collection install reads, in order.
	coll := f.getJSON(t, "/repository/ansible-hosted/v3/collections/acme/tools/")
	hv, _ := coll["highest_version"].(map[string]any)
	if coll["href"] != "/repository/ansible-hosted/v3/collections/acme/tools/" || coll["versions_url"] != "/repository/ansible-hosted/v3/collections/acme/tools/versions/" ||
		hv["version"] != "1.2.3" || hv["href"] != "/repository/ansible-hosted/v3/collections/acme/tools/versions/1.2.3/" ||
		coll["created_at"] == "" || coll["updated_at"] == "" || coll["deprecated"] != false {
		t.Errorf("collection = %v", coll)
	}
	list := f.getJSON(t, "/repository/ansible-hosted/v3/collections/acme/tools/versions/?limit=100")
	data, _ := list["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("versions = %v", list)
	}
	item := data[0].(map[string]any)
	if item["version"] != "1.2.3" || item["href"] != "/repository/ansible-hosted/v3/collections/acme/tools/versions/1.2.3/" ||
		item["requires_ansible"] != ">=2.15.0" || item["created_at"] == "" {
		t.Errorf("item = %v", item)
	}
	doc := f.getJSON(t, "/repository/ansible-hosted/v3/collections/acme/tools/versions/1.2.3/")
	art, _ := doc["artifact"].(map[string]any)
	meta, _ := doc["metadata"].(map[string]any)
	deps, _ := meta["dependencies"].(map[string]any)
	if doc["download_url"] != "http://hangar.test/repository/ansible-hosted/download/acme-tools-1.2.3.tar.gz" ||
		art["sha256"] != sha256Hex(tarball) || art["filename"] != "acme-tools-1.2.3.tar.gz" || art["size"] != float64(len(tarball)) ||
		deps["acme.base"] != ">=1.0.0" || doc["requires_ansible"] != ">=2.15.0" || meta["homepage"] != "https://acme.example" ||
		doc["href"] != "/repository/ansible-hosted/v3/collections/acme/tools/versions/1.2.3/" {
		t.Errorf("version document = %v", doc)
	}
	if ns, _ := doc["namespace"].(map[string]any); ns["name"] != "acme" {
		t.Errorf("namespace = %v", doc["namespace"])
	}
	if cl, _ := doc["collection"].(map[string]any); cl["name"] != "tools" || cl["href"] != "/repository/ansible-hosted/v3/collections/acme/tools/" {
		t.Errorf("collection = %v", doc["collection"])
	}
	if sigs, ok := doc["signatures"].([]any); !ok || len(sigs) != 0 {
		t.Errorf("signatures = %v", doc["signatures"])
	}
	rec = f.get(t, "/repository/ansible-hosted/download/acme-tools-1.2.3.tar.gz")
	if rec.Code != 200 || rec.Body.String() != string(tarball) || rec.Header().Get("Content-Type") != "application/gzip" {
		t.Errorf("download = %d %v", rec.Code, rec.Header())
	}
	if f.env.Components.Downloads() == 0 {
		t.Error("download not recorded")
	}
	if rec := f.do(t, http.MethodHead, "/repository/ansible-hosted/download/acme-tools-1.2.3.tar.gz", nil, "Authorization", "Token "+f.token); rec.Code != 200 {
		t.Errorf("HEAD download = %d", rec.Code)
	}

	// Without meta/runtime.yml, requires_ansible is JSON null, never a
	// made-up range: ansible-galaxy would skip the version otherwise.
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "tools", version: "1.3.0"})
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "tools", version: "1.4.0", runtime: "plugin_routing: {}\n"})
	rec = f.get(t, "/repository/ansible-hosted/v3/collections/acme/tools/versions/")
	for _, v := range []string{"1.3.0", "1.4.0"} {
		if !strings.Contains(rec.Body.String(), `"version":"`+v+`","href":"/repository/ansible-hosted/v3/collections/acme/tools/versions/`+v+`/"`) {
			t.Errorf("list misses %s: %s", v, rec.Body)
		}
	}
	var raw struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	got := map[string]string{}
	for _, d := range raw.Data {
		var v string
		_ = json.Unmarshal(d["version"], &v)
		got[v] = string(d["requires_ansible"])
	}
	if got["1.2.3"] != `">=2.15.0"` || got["1.3.0"] != "null" || got["1.4.0"] != "null" {
		t.Errorf("requires_ansible by version = %v", got)
	}
	rec = f.get(t, "/repository/ansible-hosted/v3/collections/acme/tools/versions/1.3.0/")
	var docRaw map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &docRaw)
	if ra, ok := docRaw["requires_ansible"]; !ok || string(ra) != "null" {
		t.Errorf("requires_ansible of 1.3.0 = %q (present %v)", ra, ok)
	}
	if hv := f.getJSON(t, "/repository/ansible-hosted/v3/collections/acme/tools/")["highest_version"].(map[string]any); hv["version"] != "1.4.0" {
		t.Errorf("highest = %v", hv)
	}

	// Missing things are 404s in the v3 shape.
	for _, p := range []string{
		"v3/collections/acme/other/", "v3/collections/acme/other/versions/", "v3/collections/acme/tools/versions/9.9.9/",
		"v3/collections/Acme/tools/versions/", "v3/collections/acme/tools/versions/latest/",
		"download/acme-tools-9.9.9.tar.gz", "download/acme-tools.tar.gz", "download/acme-tools-1.2.3.tgz",
		"v3/imports/collections/not-a-uuid/", "v3/imports/collections/0b6ef0c4-9d1e-4f43-a8a2-6f5f1d2c3e4f/",
	} {
		rec := f.get(t, "/repository/ansible-hosted/"+p)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d", p, rec.Code)
			continue
		}
		if e := v3Error(t, rec); e["code"] != "not_found" {
			t.Errorf("%s: %v", p, e)
		}
	}
}

// TestAPIMountAndBasePath: a client configured with .../api/ gets links
// under api/v3/, and server.base_url's path prefixes every link.
func TestAPIMountAndBasePath(t *testing.T) {
	f := newFixture(t, func(_ *coretest.Env, d *core.Deps) { d.BaseURL = "https://hangar.example/pkg" })
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "tools", version: "1.0.0"})
	const root = "/pkg/repository/ansible-hosted/api/v3/collections/acme/tools/"
	coll := f.getJSON(t, "/repository/ansible-hosted/api/v3/collections/acme/tools/")
	if coll["href"] != root || coll["versions_url"] != root+"versions/" {
		t.Errorf("collection = %v", coll)
	}
	list := f.getJSON(t, "/repository/ansible-hosted/api/v3/collections/acme/tools/versions/")
	links, _ := list["links"].(map[string]any)
	if links["first"] != root+"versions/?limit=100&offset=0" || list["data"].([]any)[0].(map[string]any)["href"] != root+"versions/1.0.0/" {
		t.Errorf("list = %v", list)
	}
	doc := f.getJSON(t, "/repository/ansible-hosted/api/v3/collections/acme/tools/versions/1.0.0/")
	if doc["download_url"] != "https://hangar.example/pkg/repository/ansible-hosted/download/acme-tools-1.0.0.tar.gz" || doc["href"] != root+"versions/1.0.0/" {
		t.Errorf("doc = %v", doc)
	}
	// Publishing under v3/ returns a task under v3/.
	tarball := collSpec{ns: "acme", name: "tools", version: "1.1.0"}.build(t)
	body, ct := publishBody(t, "acme-tools-1.1.0.tar.gz", tarball, "")
	rec := f.do(t, http.MethodPost, "/repository/ansible-hosted/v3/artifacts/collections/", body, "Content-Type", ct, "Authorization", "Token "+f.token)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"/pkg/repository/ansible-hosted/v3/imports/collections/`) {
		t.Errorf("publish under v3/ = %d %s", rec.Code, rec.Body)
	}
}

func TestPagination(t *testing.T) {
	f := newFixture(t)
	for _, v := range []string{"1.0.0", "2.0.0-rc.1", "0.9.0", "2.0.0", "1.10.0"} {
		f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "paged", version: v})
	}
	const base = "/repository/ansible-hosted/v3/collections/acme/paged/versions/"
	all := f.getJSON(t, base)
	if got := strings.Join(versionsOf(t, all), ","); got != "2.0.0,2.0.0-rc.1,1.10.0,1.0.0,0.9.0" {
		t.Errorf("order = %s", got)
	}
	if meta, _ := all["meta"].(map[string]any); meta["count"] != float64(5) {
		t.Errorf("meta = %v", all["meta"])
	}
	page := func(q string) (map[string]any, []string) {
		doc := f.getJSON(t, base+q)
		links, _ := doc["links"].(map[string]any)
		return links, versionsOf(t, doc)
	}
	links, vs := page("?limit=2")
	if strings.Join(vs, ",") != "2.0.0,2.0.0-rc.1" || links["next"] != base+"?limit=2&offset=2" || links["previous"] != nil ||
		links["first"] != base+"?limit=2&offset=0" || links["last"] != base+"?limit=2&offset=4" {
		t.Errorf("page 1 = %v %v", vs, links)
	}
	// Follow next the way ansible-galaxy does: an absolute path.
	links, vs = page(strings.TrimPrefix(links["next"].(string), base))
	if strings.Join(vs, ",") != "1.10.0,1.0.0" || links["previous"] != base+"?limit=2&offset=0" || links["next"] != base+"?limit=2&offset=4" {
		t.Errorf("page 2 = %v %v", vs, links)
	}
	links, vs = page("?limit=2&offset=4")
	if strings.Join(vs, ",") != "0.9.0" || links["next"] != nil {
		t.Errorf("page 3 = %v %v", vs, links)
	}
	if _, vs := page("?offset=10"); len(vs) != 0 {
		t.Errorf("past the end = %v", vs)
	}
	if _, vs := page("?limit=1000"); len(vs) != 5 {
		t.Errorf("limit capped = %v", vs)
	}
	for _, q := range []string{"?limit=0", "?limit=x", "?offset=-1"} {
		if rec := f.get(t, base+q); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d", q, rec.Code)
		}
	}
}

func TestPublishValidation(t *testing.T) {
	f := newFixture(t)
	good := collSpec{ns: "acme", name: "tools", version: "1.0.0"}
	link := func(name, target string, typ byte) entry {
		return entry{hdr: tar.Header{Name: name, Linkname: target, Typeflag: typ}}
	}
	for _, tc := range []struct {
		name, file string
		spec       collSpec
		want       string
	}{
		{"bad namespace in file name", "Acme-tools-1.0.0.tar.gz", good, "file name"},
		{"no version", "acme-tools.tar.gz", good, "file name"},
		{"not semver", "acme-tools-1.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0"}, "file name"},
		{"wrong extension", "acme-tools-1.0.0.tgz", good, "file name"},
		{"file name differs from MANIFEST.json", "acme-tools-1.0.1.tar.gz", good, "does not match MANIFEST.json"},
		{"other namespace", "other-tools-1.0.0.tar.gz", good, "does not match MANIFEST.json"},
		{"invalid namespace", "acme__x-tools-1.0.0.tar.gz", collSpec{ns: "acme__x", name: "tools", version: "1.0.0"}, "file name"},
		{"uppercase in MANIFEST.json", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", info: map[string]any{"name": "Tools"}}, "invalid collection name"},
		{"no MANIFEST.json", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", noManifest: true}, "no MANIFEST.json"},
		{"no FILES.json", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", noFiles: true}, "no FILES.json"},
		{"bad dependency", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", info: map[string]any{"dependencies": map[string]string{"nodot": "*"}}}, "dependency"},
		{"parent traversal", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{{hdr: tar.Header{Name: "../evil.py"}, body: "x"}}}, "leaves the collection"},
		{"absolute path", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{{hdr: tar.Header{Name: "/etc/cron.d/x"}, body: "x"}}}, "leaves the collection"},
		{"symlink outside", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{link("plugins/x", "../../../etc/passwd", tar.TypeSymlink)}}, "links outside"},
		{"absolute symlink", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{link("plugins/x", "/etc/passwd", tar.TypeSymlink)}}, "links outside"},
		{"hard link outside", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{link("plugins/x", "../x", tar.TypeLink)}}, "links outside"},
		// Each link stays inside on its own, but "up" is the root, so
		// "deep/x" -> "../up/.." resolves to the root's parent.
		{"symlink through symlink", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{
			link("up", ".", tar.TypeSymlink), link("deep/x", "../up/..", tar.TypeSymlink)}}, "links outside"},
		{"symlink loop", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{
			link("a", "b", tar.TypeSymlink), link("b", "a", tar.TypeSymlink)}}, "links outside"},
		{"device file", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{{hdr: tar.Header{Name: "dev", Typeflag: tar.TypeChar}}}}, "not a file"},
		{"invalid runtime.yml", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", runtime: "requires_ansible: [\n"}, "runtime.yml"},
		{"requires_ansible not a string", "acme-tools-1.0.0.tar.gz", collSpec{ns: "acme", name: "tools", version: "1.0.0", runtime: "requires_ansible: [1, 2]\n"}, "requires_ansible"},
	} {
		rec := f.publish(t, "ansible-hosted", tc.file, tc.spec.build(t))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
			continue
		}
		if e := v3Error(t, rec); e["code"] != "invalid" || !strings.Contains(e["detail"], tc.want) {
			t.Errorf("%s: %v, want detail with %q", tc.name, e, tc.want)
		}
	}
	// Not a tarball at all.
	if rec := f.publish(t, "ansible-hosted", "acme-tools-1.0.0.tar.gz", []byte("not gzip")); rec.Code != http.StatusBadRequest {
		t.Errorf("not gzip = %d %s", rec.Code, rec.Body)
	}
	// The declared sha256 must match.
	tarball := good.build(t)
	body, ct := publishBody(t, "acme-tools-1.0.0.tar.gz", tarball, strings.Repeat("ab", 32))
	rec := f.do(t, http.MethodPost, "/repository/ansible-hosted/v3/artifacts/collections/", body, "Content-Type", ct, "Authorization", "Token "+f.token)
	if rec.Code != http.StatusBadRequest || !strings.Contains(v3Error(t, rec)["detail"], "sha256") {
		t.Errorf("sha256 mismatch = %d %s", rec.Code, rec.Body)
	}
	// A multipart body without a file, and a raw body.
	var fields bytes.Buffer
	mw := multipart.NewWriter(&fields)
	_ = mw.WriteField("sha256", sha256Hex(tarball))
	_ = mw.Close()
	if rec := f.do(t, http.MethodPost, "/repository/ansible-hosted/v3/artifacts/collections/", fields.Bytes(),
		"Content-Type", mw.FormDataContentType(), "Authorization", "Token "+f.token); rec.Code != http.StatusBadRequest {
		t.Errorf("no file part = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodPost, "/repository/ansible-hosted/v3/artifacts/collections/", tarball,
		"Content-Type", "application/octet-stream", "Authorization", "Token "+f.token); rec.Code != http.StatusBadRequest {
		t.Errorf("raw body = %d %s", rec.Code, rec.Body)
	}
	if comps, _ := f.env.Components.ListComponents(t.Context(), core.ComponentQuery{RepositoryID: f.hosted.ID}); len(comps.Items) != 0 {
		t.Errorf("refused publishes stored %d components", len(comps.Items))
	}
	// Links between files of the collection are kept.
	ok := collSpec{ns: "acme", name: "tools", version: "1.0.0", extra: []entry{
		link("plugins/modules/alias.py", "hello.py", tar.TypeSymlink), link("plugins/copy.py", "plugins/modules/hello.py", tar.TypeLink)}}
	f.mustPublish(t, "ansible-hosted", ok)
}

func TestPublishWriteOnce(t *testing.T) {
	f := newFixture(t)
	// Versions are immutable whatever the write policy.
	repo := *f.hosted
	repo.Config.Hosted = &core.HostedConfig{WritePolicy: core.WriteAllow}
	f.env.Repos.Put(&repo)
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "once", version: "1.0.0"})
	for _, v := range []string{"1.0.0", "1.0.0+build.5"} {
		spec := collSpec{ns: "acme", name: "once", version: v, info: map[string]any{"description": "changed " + v}}
		rec := f.publish(t, "ansible-hosted", ansible.ArtifactFile("acme", "once", v), spec.build(t))
		if rec.Code != http.StatusConflict || !strings.Contains(v3Error(t, rec)["detail"], "already published") {
			t.Errorf("republish %s = %d %s", v, rec.Code, rec.Body)
		}
	}
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "once", version: "1.1.0-rc.1"})
}

func TestPublishToProxyAndGroups(t *testing.T) {
	f := newFixture(t)
	f.env.AddRepo(t, &core.Repository{Name: "ansible-proxy", Format: ansible.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://galaxy.example/api/"}}})
	f.env.AddRepo(t, &core.Repository{Name: "ansible-ro", Format: ansible.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"ansible-hosted"}}}})
	tarball := collSpec{ns: "acme", name: "grp", version: "1.0.0"}.build(t)
	for _, repo := range []string{"ansible-proxy", "ansible-ro"} {
		rec := f.publish(t, repo, "acme-grp-1.0.0.tar.gz", tarball)
		if rec.Code != http.StatusMethodNotAllowed || v3Error(t, rec)["code"] != "method_not_allowed" {
			t.Errorf("publish to %s = %d %s", repo, rec.Code, rec.Body)
		}
	}
	// A group with a write member stores the publish there; the task URL is
	// the group's and answers through it.
	f.env.AddRepo(t, &core.Repository{Name: "ansible-group", Format: ansible.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"ansible-hosted"}, WriteMember: "ansible-hosted"}}})
	rec := f.publish(t, "ansible-group", "acme-grp-1.0.0.tar.gz", tarball)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("publish through the group = %d %s", rec.Code, rec.Body)
	}
	var pub map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &pub)
	if !strings.HasPrefix(pub["task"], "/repository/ansible-group/api/v3/imports/collections/") {
		t.Errorf("task = %q", pub["task"])
	}
	if tk := f.getJSON(t, pub["task"]); tk["state"] != "completed" {
		t.Errorf("task through the group = %v", tk)
	}
	if _, err := f.env.Components.GetComponent(t.Context(), f.hosted.ID, "acme", "grp", "1.0.0"); err != nil {
		t.Errorf("not stored in the write member: %v", err)
	}
	// Another repository's task id is not this repository's task.
	other := f.env.AddRepo(t, &core.Repository{Name: "ansible-other", Format: ansible.Name, Type: core.RepoHosted})
	if rec := f.get(t, "/repository/"+other.Name+"/"+strings.TrimPrefix(pub["task"], "/repository/ansible-group/")); rec.Code != http.StatusNotFound {
		t.Errorf("task of another repository = %d", rec.Code)
	}
	// Writing through the group needs the group's write privilege too.
	f.env.AuthZ.Grant("carol", "repo:*:read", "repo:ansible-hosted:write")
	carol := f.env.Auth.AddToken("carol")
	if rec := f.publish(t, "ansible-group", "acme-grp-2.0.0.tar.gz", collSpec{ns: "acme", name: "grp", version: "2.0.0"}.build(t), "Token "+carol); rec.Code != http.StatusForbidden {
		t.Errorf("publish without group write = %d", rec.Code)
	}
}

func TestQuarantineHidesVersions(t *testing.T) {
	f := newFixture(t)
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "risky", version: "1.0.0"})
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "risky", version: "1.1.0"})
	c, _ := f.env.Components.GetComponent(t.Context(), f.hosted.ID, "acme", "risky", "1.1.0")
	f.env.Components.SetQuarantined(c.ID, true)
	if got := versionsOf(t, f.getJSON(t, "/repository/ansible-hosted/v3/collections/acme/risky/versions/")); strings.Join(got, ",") != "1.0.0" {
		t.Errorf("versions = %v", got)
	}
	if hv := f.getJSON(t, "/repository/ansible-hosted/v3/collections/acme/risky/")["highest_version"].(map[string]any); hv["version"] != "1.0.0" {
		t.Errorf("highest = %v", hv)
	}
	for _, p := range []string{"v3/collections/acme/risky/versions/1.1.0/", "download/acme-risky-1.1.0.tar.gz"} {
		rec := f.get(t, "/repository/ansible-hosted/"+p)
		if rec.Code != http.StatusForbidden || !strings.Contains(v3Error(t, rec)["detail"], "quarantined") {
			t.Errorf("%s = %d %s", p, rec.Code, rec.Body)
		}
	}
	// Every version quarantined: the collection is gone for clients.
	c, _ = f.env.Components.GetComponent(t.Context(), f.hosted.ID, "acme", "risky", "1.0.0")
	f.env.Components.SetQuarantined(c.ID, true)
	if rec := f.get(t, "/repository/ansible-hosted/v3/collections/acme/risky/"); rec.Code != http.StatusNotFound {
		t.Errorf("collection with every version quarantined = %d", rec.Code)
	}
}

func TestValidateAndCoordinates(t *testing.T) {
	f := ansible.New()
	for _, tc := range []struct {
		repo core.Repository
		ok   bool
	}{
		{core.Repository{Name: "h", Format: ansible.Name, Type: core.RepoHosted}, true},
		{core.Repository{Name: "p", Format: ansible.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: ansible.DefaultRemoteURL}}}, true},
		{core.Repository{Name: "p", Format: ansible.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://galaxy.example/api/?x=1"}}}, false},
		{core.Repository{Name: "p", Format: ansible.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "ftp://galaxy.example/"}}}, false},
		{core.Repository{Name: "h", Format: ansible.Name, Type: core.RepoHosted, Config: core.RepoConfig{Format: map[string]any{"x": 1}}}, false},
		{core.Repository{Name: "h", Format: "cargo", Type: core.RepoHosted}, false},
	} {
		if err := f.Validate(&tc.repo); (err == nil) != tc.ok {
			t.Errorf("Validate(%+v) = %v", tc.repo, err)
		}
	}
	c := f.Coordinates(&core.Asset{Path: "collections/acme/tools/acme-tools-1.2.3-rc.1.tar.gz"})
	if c.Format != ansible.Name || c.Namespace != "acme" || c.Name != "tools" || c.Version != "1.2.3-rc.1" || c.Extra["filename"] != "acme-tools-1.2.3-rc.1.tar.gz" {
		t.Errorf("coordinates = %+v", c)
	}
	if c := f.Coordinates(&core.Asset{Path: "metadata/acme/tools/versions.json"}); c.Version != "" || c.Name != "metadata/acme/tools/versions.json" {
		t.Errorf("metadata coordinates = %+v", c)
	}
}

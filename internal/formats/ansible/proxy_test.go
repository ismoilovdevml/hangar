package ansible_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/ansible"
)

// remoteVersion is one collection version a fakeGalaxy serves.
type remoteVersion struct {
	version  string
	tarball  []byte
	requires any  // requires_ansible: a string or nil
	badSum   bool // the version document names another sha256
}

// fakeGalaxy mimics galaxy.ansible.com over real HTTP: the API root lists
// v3 at /api/; the v3 collection paths answer with a 302 to the plugin
// index path; version lists come in pages of two with absolute-path next
// links; artifact downloads redirect to the content app and from there to
// object storage on another host.
type fakeGalaxy struct {
	srv, storage *httptest.Server
	colls        map[string][]*remoteVersion // "ns/name" -> versions, in list order
	down         atomic.Bool
	roots        atomic.Int32 // API root answers
	pages        atomic.Int32 // version list pages served
	docs         atomic.Int32 // version documents served
	downloads    atomic.Int32 // tarballs served by the storage host
	storageAuth  atomic.Value // Authorization the storage host last saw

	mu    sync.Mutex
	paths []string
}

const pluginIndex = "/api/v3/plugin/ansible/content/published/collections/index/"

func newFakeGalaxy(t *testing.T) *fakeGalaxy {
	t.Helper()
	g := &fakeGalaxy{colls: map[string][]*remoteVersion{}}
	add := func(ns, name string, vs ...*remoteVersion) {
		for _, v := range vs {
			v.tarball = collSpec{ns: ns, name: name, version: v.version}.build(t)
		}
		g.colls[ns+"/"+name] = vs
	}
	add("community", "general",
		&remoteVersion{version: "1.0.0", requires: ">=2.14.0"},
		&remoteVersion{version: "2.0.0"},
		&remoteVersion{version: "3.0.0-beta.1", requires: ">=2.16.0"},
		&remoteVersion{version: "0.9.0", badSum: true})
	add("acme", "tools", &remoteVersion{version: "99.0.0", requires: ">=2.9"})
	g.srv = httptest.NewServer(http.HandlerFunc(g.serveAPI))
	g.storage = httptest.NewServer(http.HandlerFunc(g.serveStorage))
	t.Cleanup(g.srv.Close)
	t.Cleanup(g.storage.Close)
	return g
}

func (g *fakeGalaxy) find(ns, name, version string) *remoteVersion {
	for _, v := range g.colls[ns+"/"+name] {
		if v.version == version {
			return v
		}
	}
	return nil
}

// asked reports whether a request path mentioned s.
func (g *fakeGalaxy) asked(s string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.paths {
		if strings.Contains(p, s) {
			return true
		}
	}
	return false
}

func writeRaw(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func (g *fakeGalaxy) serveAPI(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.paths = append(g.paths, r.URL.RequestURI())
	g.mu.Unlock()
	if g.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	p := r.URL.Path
	notFound := func() {
		w.WriteHeader(http.StatusNotFound)
		writeRaw(w, map[string]any{"errors": []map[string]string{{"status": "404", "code": "not_found", "title": "Not found."}}})
	}
	switch {
	case p == "/":
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<html>Galaxy</html>")
	case p == "/api/":
		g.roots.Add(1)
		writeRaw(w, map[string]any{"available_versions": map[string]string{"v3": "v3/", "pulp-v3": "pulp/api/v3/"}, "server_version": "4.10"})
	case strings.HasPrefix(p, "/api/v3/collections/"):
		// galaxy.ansible.com moves the v3 collection tree to its plugin path.
		http.Redirect(w, r, pluginIndex+strings.TrimPrefix(r.URL.RequestURI(), "/api/v3/collections/"), http.StatusFound)
	case strings.HasPrefix(p, pluginIndex):
		parts := strings.Split(strings.Trim(strings.TrimPrefix(p, pluginIndex), "/"), "/")
		switch {
		case len(parts) == 3 && parts[2] == "versions":
			g.serveList(w, r, parts[0], parts[1])
		case len(parts) == 4 && parts[2] == "versions":
			g.serveDoc(w, parts[0], parts[1], parts[3])
		default:
			notFound()
		}
	case strings.HasPrefix(p, "/api/v3/plugin/ansible/content/published/collections/artifacts/"):
		file := strings.TrimPrefix(p, "/api/v3/plugin/ansible/content/published/collections/artifacts/")
		http.Redirect(w, r, "/api/pulp/content/published/collections/artifacts/"+file, http.StatusFound)
	case strings.HasPrefix(p, "/api/pulp/content/published/collections/artifacts/"):
		file := strings.TrimPrefix(p, "/api/pulp/content/published/collections/artifacts/")
		http.Redirect(w, r, g.storage.URL+"/bucket/"+file+"?X-Amz-Signature=abc", http.StatusFound)
	default:
		notFound()
	}
}

func (g *fakeGalaxy) serveList(w http.ResponseWriter, r *http.Request, ns, name string) {
	vs := g.colls[ns+"/"+name]
	if len(vs) == 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	g.pages.Add(1)
	const size = 2
	off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	end := min(off+size, len(vs))
	base := pluginIndex + ns + "/" + name + "/versions/"
	var data []map[string]any
	for _, v := range vs[off:end] {
		data = append(data, map[string]any{"version": v.version, "href": base + v.version + "/", "created_at": "2025-01-02T03:04:05.123456Z",
			"updated_at": "2025-01-02T03:04:05.123456Z", "requires_ansible": v.requires, "marks": []any{}})
	}
	var next any
	if end < len(vs) {
		next = base + "?limit=" + strconv.Itoa(size) + "&offset=" + strconv.Itoa(end)
	}
	writeRaw(w, map[string]any{"meta": map[string]int{"count": len(vs)}, "links": map[string]any{
		"first": base + "?limit=2&offset=0", "previous": nil, "next": next, "last": base}, "data": data})
}

func (g *fakeGalaxy) serveDoc(w http.ResponseWriter, ns, name, version string) {
	v := g.find(ns, name, version)
	if v == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	g.docs.Add(1)
	sum := sha256Hex(v.tarball)
	if v.badSum {
		sum = strings.Repeat("ab", 32)
	}
	file := ansible.ArtifactFile(ns, name, version)
	writeRaw(w, map[string]any{
		"version": version, "href": pluginIndex + ns + "/" + name + "/versions/" + version + "/",
		"created_at": "2025-01-02T03:04:05.123456Z", "updated_at": "2025-01-02T03:04:05.123456Z",
		"requires_ansible": v.requires, "marks": []any{},
		"download_url": g.srv.URL + "/api/v3/plugin/ansible/content/published/collections/artifacts/" + file,
		"artifact":     map[string]any{"filename": file, "sha256": sum, "size": len(v.tarball)},
		"collection":   map[string]any{"id": "c0ffee", "name": name, "href": pluginIndex + ns + "/" + name + "/"},
		"namespace":    map[string]any{"name": ns, "metadata_sha256": "feed"},
		"name":         name,
		"git_url":      nil,
		"signatures": []any{map[string]any{"signature": "-----BEGIN PGP SIGNATURE-----", "pubkey_fingerprint": "ABCD",
			"signing_service": "ansible-default"}},
		"metadata": map[string]any{"dependencies": map[string]string{"ansible.utils": ">=2.0.0"}, "authors": []string{"Ansible"},
			"description": "Remote " + name, "license": []string{"GPL-3.0-or-later"}, "tags": []string{"remote"},
			"homepage": nil, "repository": "https://github.com/" + ns + "/" + name, "documentation": nil, "issues": nil},
	})
}

func (g *fakeGalaxy) serveStorage(w http.ResponseWriter, r *http.Request) {
	g.storageAuth.Store(r.Header.Get("Authorization"))
	file := strings.TrimPrefix(r.URL.Path, "/bucket/")
	for key, vs := range g.colls {
		ns, name, _ := strings.Cut(key, "/")
		for _, v := range vs {
			if ansible.ArtifactFile(ns, name, v.version) == file && r.URL.Query().Get("X-Amz-Signature") == "abc" {
				g.downloads.Add(1)
				_, _ = w.Write(v.tarball)
				return
			}
		}
	}
	http.NotFound(w, r)
}

// newProxyFixture adds the proxy "ansible-proxy" of a fake Galaxy at
// remoteURL (relative to the fake's root, "/api/" by default).
func newProxyFixture(t *testing.T, ttl time.Duration, remotePath ...string) (*fixture, *fakeGalaxy, *core.Repository) {
	t.Helper()
	g := newFakeGalaxy(t)
	f := newFixture(t)
	rp := "/api/"
	if len(remotePath) > 0 {
		rp = remotePath[0]
	}
	p := f.env.AddRepo(t, &core.Repository{Name: "ansible-proxy", Format: ansible.Name, Type: core.RepoProxy, Config: core.RepoConfig{
		Proxy: &core.ProxyConfig{RemoteURL: g.srv.URL + rp, MetadataTTL: core.Duration(ttl)}}})
	return f, g, p
}

// rawItems decodes a version list answer keeping requires_ansible as written.
func rawItems(t *testing.T, body []byte) map[string]map[string]json.RawMessage {
	t.Helper()
	var doc struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("version list: %v: %s", err, body)
	}
	out := map[string]map[string]json.RawMessage{}
	for _, d := range doc.Data {
		var v string
		_ = json.Unmarshal(d["version"], &v)
		out[v] = d
	}
	return out
}

func TestProxyInstallFlow(t *testing.T) {
	f, g, p := newProxyFixture(t, time.Hour)
	bob := "Token " + f.env.Auth.AddToken("bob")
	get := func(path string) *httptest.ResponseRecorder {
		return f.do(t, http.MethodGet, "/repository/ansible-proxy/"+path, nil, "Authorization", bob)
	}
	const versions = "v3/collections/community/general/versions/"
	rec := get(versions + "?limit=100")
	if rec.Code != http.StatusOK {
		t.Fatalf("versions = %d %s", rec.Code, rec.Body)
	}
	var list map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if got := strings.Join(versionsOf(t, list), ","); got != "3.0.0-beta.1,2.0.0,1.0.0,0.9.0" {
		t.Errorf("versions = %s", got)
	}
	items := rawItems(t, rec.Body.Bytes())
	// requires_ansible passes through exactly as the remote states it.
	for v, want := range map[string]string{"1.0.0": `">=2.14.0"`, "2.0.0": "null", "3.0.0-beta.1": `">=2.16.0"`} {
		if got := string(items[v]["requires_ansible"]); got != want {
			t.Errorf("requires_ansible of %s = %s, want %s", v, got, want)
		}
	}
	if got := string(items["2.0.0"]["href"]); got != `"/repository/ansible-proxy/v3/collections/community/general/versions/2.0.0/"` {
		t.Errorf("href = %s", got)
	}
	// Both remote pages were read once; the list is cached for the TTL.
	for range 3 {
		get(versions)
	}
	if n := g.pages.Load(); n != 2 {
		t.Errorf("remote list pages fetched = %d, want 2", n)
	}
	if n := g.roots.Load(); n != 1 {
		t.Errorf("remote API root fetched %d times", n)
	}
	coll := f.getJSON(t, "/repository/ansible-proxy/v3/collections/community/general/")
	if hv, _ := coll["highest_version"].(map[string]any); hv["version"] != "3.0.0-beta.1" || coll["created_at"] != "2025-01-02T03:04:05.123456Z" {
		t.Errorf("collection = %v", coll)
	}

	// The version document keeps the remote's facts and points at Hangar.
	rec = get(versions + "2.0.0/")
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || rec.Code != 200 {
		t.Fatalf("version document = %d %s", rec.Code, rec.Body)
	}
	tarball := g.find("community", "general", "2.0.0").tarball
	art, _ := doc["artifact"].(map[string]any)
	sigs, _ := doc["signatures"].([]any)
	meta, _ := doc["metadata"].(map[string]any)
	deps, _ := meta["dependencies"].(map[string]any)
	coll2, _ := doc["collection"].(map[string]any)
	if doc["download_url"] != "http://hangar.test/repository/ansible-proxy/download/community-general-2.0.0.tar.gz" ||
		doc["href"] != "/repository/ansible-proxy/v3/collections/community/general/versions/2.0.0/" ||
		coll2["href"] != "/repository/ansible-proxy/v3/collections/community/general/" || art["sha256"] != sha256Hex(tarball) ||
		len(sigs) != 1 || deps["ansible.utils"] != ">=2.0.0" || doc["created_at"] != "2025-01-02T03:04:05.123456Z" {
		t.Errorf("version document = %v", doc)
	}
	if ra, ok := doc["requires_ansible"]; !ok || ra != nil {
		t.Errorf("requires_ansible of 2.0.0 = %v (present %v)", ra, ok)
	}
	if d := f.getJSON(t, "/repository/ansible-proxy/"+versions+"1.0.0/"); d["requires_ansible"] != ">=2.14.0" {
		t.Errorf("requires_ansible of 1.0.0 = %v", d["requires_ansible"])
	}

	// Download: through Galaxy's redirects to another host, verified, cached forever.
	rec = get("download/community-general-2.0.0.tar.gz")
	if rec.Code != 200 || rec.Body.String() != string(tarball) {
		t.Fatalf("download = %d %s", rec.Code, rec.Body)
	}
	for range 3 {
		if rec := get("download/community-general-2.0.0.tar.gz"); rec.Code != 200 {
			t.Fatal(rec.Code)
		}
	}
	if n := g.downloads.Load(); n != 1 {
		t.Errorf("tarball fetched %d times", n)
	}
	if a, _ := g.storageAuth.Load().(string); a != "" {
		t.Errorf("storage host received credentials %q", a)
	}
	c, err := f.env.Components.GetComponent(t.Context(), p.ID, "community", "general", "2.0.0")
	if err != nil || c.PublishedBy != "bob" || c.Attributes["description"] != "Remote general" {
		t.Errorf("cached component = %+v %v", c, err)
	}
	if _, err := f.env.Components.GetAsset(t.Context(), p.ID, "collections/community/general/community-general-2.0.0.tar.gz"); err != nil {
		t.Errorf("cached asset: %v", err)
	}
	rec = get("download/community-general-1.0.0.tar.gz")
	if c, _ := f.env.Components.GetComponent(t.Context(), p.ID, "community", "general", "1.0.0"); rec.Code != 200 || c == nil || c.Attributes["requires_ansible"] != ">=2.14.0" {
		t.Errorf("download 1.0.0 = %d, component %+v", rec.Code, c)
	}

	// A tarball that does not match the remote's sha256 is refused and not cached.
	rec = get("download/community-general-0.9.0.tar.gz")
	if rec.Code != http.StatusBadGateway || v3Error(t, rec)["code"] != "upstream_error" {
		t.Errorf("sha256 mismatch = %d %s", rec.Code, rec.Body)
	}
	if _, err := f.env.Components.GetAsset(t.Context(), p.ID, "collections/community/general/community-general-0.9.0.tar.gz"); err == nil {
		t.Error("mismatching tarball was cached")
	}
	if _, err := f.env.Components.GetComponent(t.Context(), p.ID, "community", "general", "0.9.0"); err == nil {
		t.Error("component created for a mismatching tarball")
	}
	for _, path := range []string{"v3/collections/community/absent/versions/", "v3/collections/community/absent/", versions + "7.0.0/",
		"download/community-general-7.0.0.tar.gz", "download/community-absent-1.0.0.tar.gz"} {
		if rec := get(path); rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestProxyStaleOnError(t *testing.T) {
	f, g, _ := newProxyFixture(t, time.Nanosecond)
	const list = "/repository/ansible-proxy/v3/collections/community/general/versions/"
	if rec := f.get(t, list); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	if rec := f.get(t, list+"1.0.0/"); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	time.Sleep(time.Millisecond)
	if rec := f.get(t, list); rec.Code != 200 || g.pages.Load() != 4 {
		t.Errorf("revalidation after the TTL: %d, pages %d", rec.Code, g.pages.Load())
	}
	g.down.Store(true)
	time.Sleep(time.Millisecond)
	for _, p := range []string{list, list + "1.0.0/"} {
		if rec := f.get(t, p); rec.Code != 200 || !strings.Contains(rec.Body.String(), "1.0.0") {
			t.Errorf("stale %s while the remote is down = %d %s", p, rec.Code, rec.Body)
		}
	}
	rec := f.get(t, "/repository/ansible-proxy/v3/collections/community/other/versions/")
	if rec.Code != http.StatusBadGateway || v3Error(t, rec)["code"] != "upstream_error" {
		t.Errorf("uncached while the remote is down = %d %s", rec.Code, rec.Body)
	}
}

// TestProxyRemoteRootFallback: a remote_url without available_versions
// (the Galaxy web root) is followed by its api/, as ansible-galaxy does.
func TestProxyRemoteRootFallback(t *testing.T) {
	f, g, _ := newProxyFixture(t, time.Hour, "/")
	rec := f.get(t, "/repository/ansible-proxy/v3/collections/acme/tools/versions/")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"version":"99.0.0"`) {
		t.Fatalf("versions through the root fallback = %d %s", rec.Code, rec.Body)
	}
	if rec := f.get(t, "/repository/ansible-proxy/download/acme-tools-99.0.0.tar.gz"); rec.Code != 200 {
		t.Errorf("download = %d %s", rec.Code, rec.Body)
	}
	if !g.asked("/api/v3/collections/acme/tools/versions/") {
		t.Error("the v3 path under api/ was not used")
	}
}

func TestProxyQuarantine(t *testing.T) {
	f, _, p := newProxyFixture(t, time.Hour)
	if rec := f.get(t, "/repository/ansible-proxy/download/community-general-1.0.0.tar.gz"); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	c, err := f.env.Components.GetComponent(t.Context(), p.ID, "community", "general", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	f.env.Components.SetQuarantined(c.ID, true)
	if got := versionsOf(t, f.getJSON(t, "/repository/ansible-proxy/v3/collections/community/general/versions/")); strings.Join(got, ",") != "3.0.0-beta.1,2.0.0,0.9.0" {
		t.Errorf("versions = %v", got)
	}
	for _, path := range []string{"v3/collections/community/general/versions/1.0.0/", "download/community-general-1.0.0.tar.gz"} {
		if rec := f.get(t, "/repository/ansible-proxy/"+path); rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d", path, rec.Code)
		}
	}
}

func TestGroup(t *testing.T) {
	f, g, _ := newProxyFixture(t, time.Hour)
	f.env.AddRepo(t, &core.Repository{Name: "ansible-group", Format: ansible.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"ansible-hosted", "ansible-proxy"}, WriteMember: "ansible-hosted"}}})
	// The hosted 1.0.0 shadows the remote's (and its null requires_ansible
	// wins over the remote's range); the rest comes from the remote.
	own := f.mustPublish(t, "ansible-group", collSpec{ns: "community", name: "general", version: "1.0.0"})
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "community", name: "general", version: "5.0.0", runtime: "requires_ansible: '>=2.17'\n"})
	const base = "/repository/ansible-group/v3/collections/community/general/"
	rec := f.get(t, base+"versions/")
	var list map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if got := strings.Join(versionsOf(t, list), ","); got != "5.0.0,3.0.0-beta.1,2.0.0,1.0.0,0.9.0" {
		t.Errorf("merged versions = %s", got)
	}
	items := rawItems(t, rec.Body.Bytes())
	if string(items["1.0.0"]["requires_ansible"]) != "null" || string(items["5.0.0"]["requires_ansible"]) != `">=2.17"` ||
		string(items["3.0.0-beta.1"]["requires_ansible"]) != `">=2.16.0"` || string(items["2.0.0"]["href"]) != `"`+base+`versions/2.0.0/"` {
		t.Errorf("merged items = %s", rec.Body)
	}
	if hv := f.getJSON(t, base)["highest_version"].(map[string]any); hv["version"] != "5.0.0" || hv["href"] != base+"versions/5.0.0/" {
		t.Errorf("highest = %v", hv)
	}
	doc := f.getJSON(t, base+"versions/1.0.0/")
	if doc["artifact"].(map[string]any)["sha256"] != sha256Hex(own) || doc["download_url"] != "http://hangar.test/repository/ansible-group/download/community-general-1.0.0.tar.gz" {
		t.Errorf("hosted version through the group = %v", doc)
	}
	doc = f.getJSON(t, base+"versions/2.0.0/")
	if doc["href"] != base+"versions/2.0.0/" || doc["download_url"] != "http://hangar.test/repository/ansible-group/download/community-general-2.0.0.tar.gz" ||
		len(doc["signatures"].([]any)) != 1 {
		t.Errorf("remote version through the group = %v", doc)
	}
	if rec := f.get(t, "/repository/ansible-group/download/community-general-1.0.0.tar.gz"); rec.Body.String() != string(own) {
		t.Errorf("group served the shadowed tarball")
	}
	if g.downloads.Load() != 0 {
		t.Errorf("remote contacted for a hosted tarball")
	}
	// The proxy member fills its cache on the group's read privilege.
	f.env.AuthZ.Grant("erin", "repo:ansible-group:read")
	erin := "Token " + f.env.Auth.AddToken("erin")
	if rec := f.do(t, http.MethodGet, "/repository/ansible-group/download/community-general-2.0.0.tar.gz", nil, "Authorization", erin); rec.Code != 200 {
		t.Errorf("group download with group-only privilege = %d %s", rec.Code, rec.Body)
	}
	// Member order decides: the proxy first gives the remote's 1.0.0.
	f.env.AddRepo(t, &core.Repository{Name: "ansible-group2", Format: ansible.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"ansible-proxy", "ansible-hosted"}}}})
	rec = f.get(t, "/repository/ansible-group2/v3/collections/community/general/versions/")
	if got := string(rawItems(t, rec.Body.Bytes())["1.0.0"]["requires_ansible"]); got != `">=2.14.0"` {
		t.Errorf("proxy-first requires_ansible of 1.0.0 = %s", got)
	}
	// A failing member does not hide the others.
	g.down.Store(true)
	f.env.AddRepo(t, &core.Repository{Name: "ansible-proxy2", Format: ansible.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: g.srv.URL + "/api/"}}})
	f.env.AddRepo(t, &core.Repository{Name: "ansible-group3", Format: ansible.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"ansible-proxy2", "ansible-hosted"}}}})
	if got := versionsOf(t, f.getJSON(t, "/repository/ansible-group3/v3/collections/community/general/versions/")); strings.Join(got, ",") != "5.0.0,1.0.0" {
		t.Errorf("group with a failing member = %v", got)
	}
	if rec := f.get(t, "/repository/ansible-group3/v3/collections/community/general/versions/5.0.0/"); rec.Code != 200 {
		t.Errorf("hosted document behind a failing member = %d %s", rec.Code, rec.Body)
	}
}

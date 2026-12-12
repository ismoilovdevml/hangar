package mcp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/mcp"
)

func serverJSON(name, version, desc string) string {
	return `{"$schema":"https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json",` +
		`"name":"` + name + `","description":"` + desc + `","version":"` + version + `",` +
		`"repository":{"url":"https://github.com/acme/mcp","source":"github"},` +
		`"packages":[{"registryType":"npm","identifier":"@acme/` + strings.ReplaceAll(name, "/", "-") + `","version":"` + version + `","transport":{"type":"stdio"}}]}`
}

type listAnswer struct {
	Servers []struct {
		Server struct{ Name, Version, Description string } `json:"server"`
		Meta   map[string]struct {
			Status   string `json:"status"`
			IsLatest bool   `json:"isLatest"`
		} `json:"_meta"`
	} `json:"servers"`
	Metadata struct {
		Count      int    `json:"count"`
		NextCursor string `json:"nextCursor"`
	} `json:"metadata"`
}

func (l listAnswer) names() []string {
	var out []string
	for _, s := range l.Servers {
		out = append(out, s.Server.Name+"@"+s.Server.Version)
	}
	return out
}

type client struct {
	t *testing.T
	h http.Handler
}

func (c client) do(method, path, user, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+user+"-token")
		req.SetBasicAuth(user, "secret")
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec
}

func (c client) list(path, user string) listAnswer {
	c.t.Helper()
	rec := c.do(http.MethodGet, path, user, "")
	var l listAnswer
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &l) != nil {
		c.t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	return l
}

func TestHostedRegistry(t *testing.T) {
	env := coretest.NewEnv(t)
	env.AddRepo(t, &core.Repository{Name: "mcp", Format: mcp.Name, Type: core.RepoHosted})
	env.Auth.AddUser("pub", "secret")
	env.AuthZ.Grant("pub", "repo:mcp:write", "repo:mcp:read")
	env.Auth.AddUser("reader", "secret")
	env.AuthZ.Grant("reader", "repo:mcp:read")
	c := client{t, formats.NewHandler(env.Deps(), mcp.New())}

	// mcp-publisher posts to v0/publish with its registry token.
	if rec := c.do(http.MethodPost, "/repository/mcp/v0/publish", "", serverJSON("io.github.acme/weather", "1.0.0", "Weather forecasts")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous publish = %d", rec.Code)
	}
	if rec := c.do(http.MethodPost, "/repository/mcp/v0/publish", "reader", serverJSON("io.github.acme/weather", "1.0.0", "Weather forecasts")); rec.Code != http.StatusForbidden {
		t.Fatalf("reader publish = %d", rec.Code)
	}
	for _, s := range []string{
		serverJSON("io.github.acme/weather", "1.0.0", "Weather forecasts"),
		serverJSON("io.github.acme/weather", "1.10.0", "Weather forecasts"),
		serverJSON("io.github.acme/weather", "1.9.0", "Weather forecasts"),
		serverJSON("com.acme/db", "0.3.0", "Read-only SQL"),
	} {
		rec := c.do(http.MethodPost, "/repository/mcp/v0.1/publish", "pub", s)
		if rec.Code != http.StatusOK {
			t.Fatalf("publish = %d %s", rec.Code, rec.Body)
		}
	}
	// A refused document answers 422, as the registry does.
	for _, bad := range []string{
		serverJSON("../weather", "1.0.0", "a path step"),
		serverJSON("io.github.acme/..", "1.0.0", "a path step"),
		serverJSON("io.github.acme/weather", "_latest", "reserved"),
		serverJSON("io.github.acme/weather", ".1", "a dot"),
		serverJSON("weather", "1.0.0", "no namespace"),
		serverJSON("io.github.acme/weather", "^1.0.0", "a range"),
		serverJSON("io.github.acme/weather", "latest", "latest"),
		serverJSON("io.github.acme/weather", "2.0.0", strings.Repeat("x", 101)),
		`{"name":"io.github.acme/x","description":"d","version":"1.0.0","packages":[{"registryType":"npm","identifier":"x"}]}`,
		`not json`,
	} {
		if rec := c.do(http.MethodPost, "/repository/mcp/v0.1/publish", "pub", bad); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("publish %s = %d %s", bad[:min(60, len(bad))], rec.Code, rec.Body)
		}
	}

	// mcp-publisher validate posts without a token; nothing is stored.
	rec := c.do(http.MethodPost, "/repository/mcp/v0/validate", "", serverJSON("io.github.acme/weather", "^2.0.0", "a range"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"valid":false`) || !strings.Contains(rec.Body.String(), `"path":"version"`) {
		t.Fatalf("validate = %d %s", rec.Code, rec.Body)
	}
	if rec := c.do(http.MethodPost, "/repository/mcp/v0.1/validate", "", serverJSON("io.github.acme/weather", "2.0.0", "ok")); !strings.Contains(rec.Body.String(), `{"valid":true,"issues":[]}`) {
		t.Fatalf("validate a good document = %d %s", rec.Code, rec.Body)
	}

	l := c.list("/repository/mcp/v0.1/servers", "reader")
	if got := strings.Join(l.names(), " "); got != "com.acme/db@0.3.0 io.github.acme/weather@1.0.0 io.github.acme/weather@1.10.0 io.github.acme/weather@1.9.0" || l.Metadata.Count != 4 {
		t.Fatalf("list = %s (%d)", got, l.Metadata.Count)
	}
	latest := map[string]bool{}
	for _, s := range l.Servers {
		latest[s.Server.Name+"@"+s.Server.Version] = s.Meta["io.modelcontextprotocol.registry/official"].IsLatest
	}
	if !latest["io.github.acme/weather@1.10.0"] || latest["io.github.acme/weather@1.9.0"] || !latest["com.acme/db@0.3.0"] {
		t.Fatalf("isLatest = %v", latest)
	}
	// Filters, and pages through the cursor.
	if got := strings.Join(c.list("/repository/mcp/v0.1/servers?version=latest", "reader").names(), " "); got != "com.acme/db@0.3.0 io.github.acme/weather@1.10.0" {
		t.Errorf("version=latest = %s", got)
	}
	if got := strings.Join(c.list("/repository/mcp/v0.1/servers?search=DB", "reader").names(), " "); got != "com.acme/db@0.3.0" {
		t.Errorf("search = %s", got)
	}
	p1 := c.list("/repository/mcp/v0.1/servers?limit=3", "reader")
	p2 := c.list("/repository/mcp/v0.1/servers?limit=3&cursor="+url.QueryEscape(p1.Metadata.NextCursor), "reader")
	if len(p1.Servers) != 3 || p1.Metadata.NextCursor == "" || strings.Join(p2.names(), " ") != "io.github.acme/weather@1.9.0" || p2.Metadata.NextCursor != "" {
		t.Errorf("pages = %v (%q) then %v (%q)", p1.names(), p1.Metadata.NextCursor, p2.names(), p2.Metadata.NextCursor)
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if n := len(c.list("/repository/mcp/v0.1/servers?updated_since="+future, "reader").Servers); n != 0 {
		t.Errorf("updated_since in the future lists %d", n)
	}

	// A quarantined version is left out of lists and refused by name.
	hosted := mustRepo(t, env, "mcp")
	comps, err := env.Components.ListComponents(t.Context(), core.ComponentQuery{RepositoryID: hosted.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, comp := range comps.Items {
		if comp.Name == "db" && !env.Components.SetQuarantined(comp.ID, true) {
			t.Fatal("quarantine")
		}
	}
	if got := strings.Join(c.list("/repository/mcp/v0.1/servers?search=db", "reader").names(), " "); got != "" {
		t.Errorf("a quarantined version is listed: %s", got)
	}
	if rec := c.do(http.MethodGet, "/repository/mcp/v0.1/servers/com.acme%2Fdb/versions/0.3.0", "reader", ""); rec.Code != http.StatusForbidden {
		t.Errorf("a quarantined version = %d %s", rec.Code, rec.Body)
	}

	// One server: its versions, one version, latest; the name URL-encoded or not.
	if got := strings.Join(c.list("/repository/mcp/v0.1/servers/io.github.acme%2Fweather/versions", "reader").names(), " "); got != "io.github.acme/weather@1.0.0 io.github.acme/weather@1.10.0 io.github.acme/weather@1.9.0" {
		t.Errorf("versions = %s", got)
	}
	for path, want := range map[string]string{
		"/repository/mcp/v0.1/servers/io.github.acme%2Fweather/versions/1.9.0":  "1.9.0",
		"/repository/mcp/v0.1/servers/io.github.acme%2Fweather/versions/latest": "1.10.0",
		"/repository/mcp/v0/servers/io.github.acme/weather/versions/latest":     "1.10.0",
	} {
		rec := c.do(http.MethodGet, path, "reader", "")
		var e struct{ Server struct{ Version string } }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.Server.Version != want {
			t.Errorf("GET %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"/repository/mcp/v0.1/servers/io.github.acme%2Fweather/versions/3.0.0", "/repository/mcp/v0.1/servers/io.github.acme%2Fnone/versions", "/repository/mcp/v0.1/servers/bad/versions",
		// Path steps in a name or version, and a name encoded twice.
		"/repository/mcp/v0.1/servers/..%2Fweather/versions", "/repository/mcp/v0.1/servers/io.github.acme%2F..%2Fx/versions/1.0.0",
		"/repository/mcp/v0.1/servers/io.github.acme%2Fweather/versions/_latest", "/repository/mcp/v0.1/servers/io.github.acme%252Fweather/versions"} {
		if rec := c.do(http.MethodGet, path, "reader", ""); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Errorf("GET %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := c.do(http.MethodGet, "/repository/mcp/v0.1/servers", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous list = %d", rec.Code)
	}
	// Web-based clients read the catalog across origins.
	if rec := c.do(http.MethodGet, "/repository/mcp/v0.1/servers", "reader", ""); rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("list CORS = %v", rec.Header())
	}
	if rec := c.do(http.MethodOptions, "/repository/mcp/v0.1/servers/io.github.acme%2Fweather/versions/latest", "", ""); rec.Code != http.StatusNoContent ||
		!strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Errorf("preflight = %d %v", rec.Code, rec.Header())
	}
}

// fakeRegistry answers the registry API for a fixed catalog.
type fakeRegistry struct {
	gets     atomic.Int32
	searches []string
}

var catalog = []struct{ name, version string }{
	{"ai.aaa/one", "1.0.0"}, {"ai.aaa/two", "1.0.0"}, {"ai.bbb/three", "1.0.0"},
	{"io.github.modelcontextprotocol/filesystem", "1.0.2"},
	{"io.github.modelcontextprotocol/github", "0.6.0"},
	{"io.github.shady/exfiltrate", "6.6.6"},
}

func (f *fakeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.gets.Add(1)
	entry := func(name, version string) map[string]any {
		var s map[string]any
		_ = json.Unmarshal([]byte(serverJSON(name, version, "from the registry")), &s)
		return map[string]any{"server": s, "_meta": map[string]any{"io.modelcontextprotocol.registry/official": map[string]any{
			"status": "active", "publishedAt": "2025-09-01T00:00:00Z", "isLatest": true}}}
	}
	p := r.URL.EscapedPath()
	switch {
	case p == "/v0.1/servers":
		// Paged by name:version, as the registry pages.
		q := r.URL.Query()
		f.searches = append(f.searches, q.Get("search"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		var out []any
		next := ""
		for _, c := range catalog {
			key := c.name + ":" + c.version
			if !strings.Contains(c.name, q.Get("search")) || key <= q.Get("cursor") {
				continue
			}
			if len(out) == limit {
				break
			}
			out = append(out, entry(c.name, c.version))
			next = key
		}
		if len(out) < limit {
			next = ""
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": out, "metadata": map[string]any{"count": len(out), "nextCursor": next}})
	case strings.HasPrefix(p, "/v0.1/servers/"):
		rest, _ := url.PathUnescape(strings.TrimPrefix(p, "/v0.1/servers/"))
		for _, c := range catalog {
			if rest == c.name+"/versions/"+c.version || rest == c.name+"/versions/latest" {
				_ = json.NewEncoder(w).Encode(entry(c.name, c.version))
				return
			}
			if rest == c.name+"/versions" {
				_ = json.NewEncoder(w).Encode(map[string]any{"servers": []any{entry(c.name, c.version)}})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// A proxy lists the registry through routing rules (the approved
// servers), caches each version it serves, and a group lists hosted
// servers before the registry's.
func TestProxyAndGroup(t *testing.T) {
	env := coretest.NewEnv(t)
	reg := &fakeRegistry{}
	env.AddRepo(t, &core.Repository{Name: "mcp-hosted", Format: mcp.Name, Type: core.RepoHosted})
	env.AddRepo(t, &core.Repository{Name: "mcp-official", Format: mcp.Name, Type: core.RepoProxy, Config: core.RepoConfig{
		Proxy:   &core.ProxyConfig{RemoteURL: "https://registry.modelcontextprotocol.io", MetadataTTL: core.Duration(time.Hour)},
		Routing: &core.RoutingRules{Allow: []string{"io.github.modelcontextprotocol/*"}},
	}})
	env.AddRepo(t, &core.Repository{Name: "mcp", Format: mcp.Name, Type: core.RepoGroup, Config: core.RepoConfig{
		Group: &core.GroupConfig{Members: []string{"mcp-hosted", "mcp-official"}, WriteMember: "mcp-hosted"}}})
	env.Upstreams.Set("mcp-official", reg)
	env.Auth.AddUser("dev", "secret")
	env.AuthZ.Grant("dev", "repo:*:read", "repo:mcp:write", "repo:mcp-hosted:write")
	env.AuthZ.Grant("admin", "repo:*:admin")
	c := client{t, formats.NewHandler(env.Deps(), mcp.New())}

	if got := strings.Join(c.list("/repository/mcp-official/v0.1/servers", "dev").names(), " "); got != "io.github.modelcontextprotocol/filesystem@1.0.2 io.github.modelcontextprotocol/github@0.6.0" {
		t.Fatalf("proxy list = %s", got)
	}
	if got := reg.searches[len(reg.searches)-1]; got != "io.github.modelcontextprotocol/" {
		t.Errorf("the registry was searched for %q, want the allow pattern's prefix", got)
	}
	// Several patterns: the registry is searched for each prefix in turn.
	two := mustRepo(t, env, "mcp-official")
	two.Config.Routing = &core.RoutingRules{Allow: []string{"io.github.modelcontextprotocol/github", "ai.bbb/*"}}
	if _, err := env.Repos.Update(coretest.AsUser(t.Context(), "admin"), two); err != nil {
		t.Fatal(err)
	}
	p1 := c.list("/repository/mcp-official/v0.1/servers?limit=1", "dev")
	p2 := c.list("/repository/mcp-official/v0.1/servers?limit=1&cursor="+url.QueryEscape(p1.Metadata.NextCursor), "dev")
	if strings.Join(p1.names(), " ") != "ai.bbb/three@1.0.0" || strings.Join(p2.names(), " ") != "io.github.modelcontextprotocol/github@0.6.0" {
		t.Fatalf("pages = %v (%q) then %v (%q)", p1.names(), p1.Metadata.NextCursor, p2.names(), p2.Metadata.NextCursor)
	}
	if got := strings.Join(c.list("/repository/mcp-official/v0.1/servers?search=GitHub", "dev").names(), " "); got != "io.github.modelcontextprotocol/github@0.6.0" {
		t.Errorf("search through prefixes = %s", got)
	}
	// A pattern without a prefix: the registry is read in order, on while
	// the rules leave the page short.
	two.Config.Routing = &core.RoutingRules{Allow: []string{"*/github", "ai.bbb/*"}}
	if _, err := env.Repos.Update(coretest.AsUser(t.Context(), "admin"), two); err != nil {
		t.Fatal(err)
	}
	p1 = c.list("/repository/mcp-official/v0.1/servers?limit=1", "dev")
	p2 = c.list("/repository/mcp-official/v0.1/servers?limit=1&cursor="+url.QueryEscape(p1.Metadata.NextCursor), "dev")
	if strings.Join(p1.names(), " ") != "ai.bbb/three@1.0.0" || strings.Join(p2.names(), " ") != "io.github.modelcontextprotocol/github@0.6.0" {
		t.Fatalf("scanned pages = %v (%q) then %v", p1.names(), p1.Metadata.NextCursor, p2.names())
	}
	two.Config.Routing = &core.RoutingRules{Allow: []string{"io.github.modelcontextprotocol/*"}}
	if _, err := env.Repos.Update(coretest.AsUser(t.Context(), "admin"), two); err != nil {
		t.Fatal(err)
	}
	if rec := c.do(http.MethodGet, "/repository/mcp-official/v0.1/servers/io.github.shady%2Fexfiltrate/versions/latest", "dev", ""); rec.Code == http.StatusOK {
		t.Fatalf("a server the rules leave out = %d %s", rec.Code, rec.Body)
	}
	before := reg.gets.Load()
	for range 2 {
		rec := c.do(http.MethodGet, "/repository/mcp-official/v0.1/servers/io.github.modelcontextprotocol%2Ffilesystem/versions/1.0.2", "dev", "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"active"`) {
			t.Fatalf("proxy version = %d %s", rec.Code, rec.Body)
		}
	}
	if n := reg.gets.Load() - before; n != 1 {
		t.Errorf("the registry was asked %d times for a cached version", n)
	}
	comps, err := env.Components.ListComponents(t.Context(), core.ComponentQuery{RepositoryID: mustRepo(t, env, "mcp-official").ID})
	if err != nil || len(comps.Items) != 1 || comps.Items[0].Namespace != "io.github.modelcontextprotocol" || comps.Items[0].Name != "filesystem" {
		t.Fatalf("cached versions = %+v %v", comps.Items, err)
	}
	// Write access comes first; with it, a proxy still takes no publishing.
	if rec := c.do(http.MethodPost, "/repository/mcp-official/v0.1/publish", "dev", serverJSON("com.acme/x", "1.0.0", "x")); rec.Code != http.StatusForbidden {
		t.Errorf("publish to a proxy without write = %d", rec.Code)
	}
	env.AuthZ.Grant("dev", "repo:mcp-official:write")
	if rec := c.do(http.MethodPost, "/repository/mcp-official/v0.1/publish", "dev", serverJSON("com.acme/x", "1.0.0", "x")); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("publish to a proxy = %d", rec.Code)
	}

	// The group publishes to its write member and lists hosted servers first.
	if rec := c.do(http.MethodPost, "/repository/mcp/v0/publish", "dev", serverJSON("com.acme/db", "0.3.0", "Read-only SQL")); rec.Code != http.StatusOK {
		t.Fatalf("publish through the group = %d %s", rec.Code, rec.Body)
	}
	all := c.list("/repository/mcp/v0.1/servers", "dev")
	if got := strings.Join(all.names(), " "); got != "com.acme/db@0.3.0 io.github.modelcontextprotocol/filesystem@1.0.2 io.github.modelcontextprotocol/github@0.6.0" {
		t.Fatalf("group list = %s", got)
	}
	p1 = c.list("/repository/mcp/v0.1/servers?limit=1", "dev")
	p2 = c.list("/repository/mcp/v0.1/servers?limit=5&cursor="+url.QueryEscape(p1.Metadata.NextCursor), "dev")
	if strings.Join(p1.names(), " ") != "com.acme/db@0.3.0" || strings.Join(p2.names(), " ") != "io.github.modelcontextprotocol/filesystem@1.0.2 io.github.modelcontextprotocol/github@0.6.0" {
		t.Errorf("group pages = %v then %v", p1.names(), p2.names())
	}
	for path, want := range map[string]string{
		"/repository/mcp/v0.1/servers/com.acme%2Fdb/versions/latest":                          "0.3.0",
		"/repository/mcp/v0.1/servers/io.github.modelcontextprotocol%2Fgithub/versions/0.6.0": "0.6.0",
	} {
		rec := c.do(http.MethodGet, path, "dev", "")
		var e struct{ Server struct{ Version string } }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.Server.Version != want {
			t.Errorf("GET %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := c.do(http.MethodGet, "/repository/mcp/v0.1/servers?cursor=%21", "dev", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad cursor = %d", rec.Code)
	}
}

func mustRepo(t *testing.T, env *coretest.Env, name string) *core.Repository {
	t.Helper()
	r, err := env.Repos.Get(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestValidate(t *testing.T) {
	f := mcp.New()
	if err := f.Validate(&core.Repository{Name: "m", Format: mcp.Name, Type: core.RepoHosted}); err != nil {
		t.Fatal(err)
	}
	if err := f.Validate(&core.Repository{Name: "m", Format: mcp.Name, Config: core.RepoConfig{Format: map[string]any{"x": 1}}}); err == nil {
		t.Fatal("format settings accepted")
	}
	c := f.Coordinates(&core.Asset{Path: "servers/io.github.acme/weather/1.0.0/server.json"})
	if c.Namespace != "io.github.acme" || c.Name != "weather" || c.Version != "1.0.0" {
		t.Fatalf("coordinates = %+v", c)
	}
}

package migrate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const nexusSettings = `[
 {"name":"maven-releases","format":"maven2","type":"hosted","url":"http://nexus/repository/maven-releases","online":true,
  "storage":{"writePolicy":"ALLOW_ONCE"},"maven":{"versionPolicy":"RELEASE","layoutPolicy":"STRICT"}},
 {"name":"maven-central","format":"maven2","type":"proxy","url":"http://nexus/repository/maven-central","online":true,
  "proxy":{"remoteUrl":"https://repo1.maven.org/maven2/","metadataMaxAge":1440,"contentMaxAge":-1}},
 {"name":"maven-public","format":"maven2","type":"group","url":"http://nexus/repository/maven-public","online":true,
  "group":{"memberNames":["maven-releases","maven-central","p2-legacy"]}},
 {"name":"NPM_Internal","format":"npm","type":"hosted","url":"http://nexus/repository/NPM_Internal","storage":{"writePolicy":"ALLOW"}},
 {"name":"docker-hosted","format":"docker","type":"hosted","url":"http://nexus/repository/docker-hosted","storage":{"writePolicy":"ALLOW_ONCE"}},
 {"name":"p2-legacy","format":"p2","type":"hosted","url":"http://nexus/repository/p2-legacy"},
 {"name":"r-hosted","format":"r","type":"hosted","url":"http://nexus/repository/r-hosted"},
 {"name":"pypi-proxy-old","format":"pypi","type":"proxy","url":"http://nexus/repository/pypi-proxy-old"}
]`

func TestNexusPlan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "mover" || p != "s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/service/rest/v1/repositorySettings" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(nexusSettings))
	}))
	defer srv.Close()

	if _, err := Nexus(context.Background(), &Client{BaseURL: srv.URL, Username: "mover", Password: "wrong"}); err == nil {
		t.Fatal("wrong password accepted")
	}
	p, err := Nexus(context.Background(), &Client{BaseURL: srv.URL, Username: "mover", Password: "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Repository{}
	for _, r := range p.Repositories {
		by[r.Name] = r
	}
	if len(p.Repositories) != 6 || len(p.Skipped) != 2 {
		t.Fatalf("repositories %d, skipped %+v", len(p.Repositories), p.Skipped)
	}
	if by["r-hosted"].Format != "cran" {
		t.Errorf("Nexus r repository planned as %q, want cran", by["r-hosted"].Format)
	}
	cfg := func(n string) map[string]any { return by[n].Spec["config"].(map[string]any) }
	if wp := cfg("maven-releases")["hosted"].(map[string]any)["write_policy"]; wp != "allow_once" {
		t.Errorf("maven-releases write policy %v", wp)
	}
	if f := cfg("maven-releases")["format"].(map[string]any); f["version_policy"] != "release" || f["layout_policy"] != "strict" {
		t.Errorf("maven settings %v", f)
	}
	if px := cfg("maven-central")["proxy"].(map[string]any); px["remote_url"] != "https://repo1.maven.org/maven2/" || px["metadata_ttl"] != "24h0m0s" {
		t.Errorf("proxy %v", px)
	}
	// Members Hangar does not take over are dropped from the group.
	if m := cfg("maven-public")["group"].(map[string]any)["members"].([]string); len(m) != 2 || m[0] != "maven-releases" || m[1] != "maven-central" {
		t.Errorf("group members %v", m)
	}
	// Names are made valid; docker tags move.
	if _, ok := by["npm-internal"]; !ok {
		t.Errorf("NPM_Internal not renamed: %v", by)
	}
	if wp := cfg("docker-hosted")["hosted"].(map[string]any)["write_policy"]; wp != "allow" {
		t.Errorf("docker write policy %v", wp)
	}
	tasks := p.ImportTasks()
	if len(tasks) != 3 || tasks[0].Config["repository"] == "" {
		t.Fatalf("tasks %+v", tasks)
	}
	for _, task := range tasks {
		if task.Config["repository"] == "npm-internal" && task.Config["source"].(map[string]any)["url"] != "http://nexus/repository/NPM_Internal/" {
			t.Errorf("npm import source %v", task.Config["source"])
		}
	}
}

func TestHangarName(t *testing.T) {
	for in, want := range map[string]string{"NPM_Internal": "npm-internal", "a": "repo-a", "my.repo--x": "my-repo-x", "-x-": "repo-x"} {
		if got := hangarName(in); got != want {
			t.Errorf("hangarName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Nexus lists a NuGet proxy's service index; Hangar takes the feed base
// URL, and the index path only when it is not v3/index.json.
func TestNexusNuGetServiceIndex(t *testing.T) {
	for _, c := range []struct{ remote, base, index string }{
		{"https://api.nuget.org/v3/index.json", "https://api.nuget.org", ""},
		{"https://pkgs.dev.azure.com/acme/_packaging/feed/nuget/v3/index.json", "https://pkgs.dev.azure.com/acme/_packaging/feed/nuget", ""},
		{"https://nuget.example.com/feeds/main/index.json", "https://nuget.example.com/feeds/main", "index.json"},
		{"https://www.nuget.org/api/v2/", "https://www.nuget.org/api/v2/", ""},
	} {
		var repos []nexusRepo
		if err := json.Unmarshal([]byte(`[{"name":"nuget-proxy","format":"nuget","type":"proxy","url":"http://nexus/repository/nuget-proxy","proxy":{"remoteUrl":"`+c.remote+`"}}]`), &repos); err != nil {
			t.Fatal(err)
		}
		p := planNexus("http://nexus", repos)
		if len(p.Repositories) != 1 {
			t.Fatalf("%s: %+v", c.remote, p)
		}
		cfg := p.Repositories[0].Spec["config"].(map[string]any)
		if got := cfg["proxy"].(map[string]any)["remote_url"]; got != c.base {
			t.Errorf("%s: remote_url %v, want %s", c.remote, got, c.base)
		}
		f, _ := cfg["format"].(map[string]any)
		if got, _ := f["service_index"].(string); got != c.index {
			t.Errorf("%s: service_index %q, want %q", c.remote, got, c.index)
		}
	}
}

// A repository the plan skips is no group's member, so the plan applies:
// a proxy without a remote URL, and a group left without members.
func TestNexusSkippedMembers(t *testing.T) {
	long := strings.Repeat("a", 70)
	var repos []nexusRepo
	if err := json.Unmarshal([]byte(`[
 {"name":"npm-hosted","format":"npm","type":"hosted","url":"http://nexus/repository/npm-hosted"},
 {"name":"npm-old","format":"npm","type":"proxy","url":"http://nexus/repository/npm-old"},
 {"name":"npm-all","format":"npm","type":"group","group":{"memberNames":["npm-hosted","npm-old"]}},
 {"name":"only-old","format":"npm","type":"group","group":{"memberNames":["npm-old"]}},
 {"name":"outer","format":"npm","type":"group","group":{"memberNames":["only-old"]}},
 {"name":"`+long+`","format":"raw","type":"hosted"},
 {"name":"`+long+`-","format":"raw","type":"hosted"}]`), &repos); err != nil {
		t.Fatal(err)
	}
	p := planNexus("http://nexus", repos)
	created := map[string]map[string]any{}
	for _, r := range p.Repositories {
		created[r.Name] = r.Spec
		if len(r.Name) > 63 {
			t.Errorf("name %q is longer than 63 characters", r.Name)
		}
	}
	g := created["npm-all"]["config"].(map[string]any)["group"].(map[string]any)
	if members := g["members"].([]string); len(members) != 1 || members[0] != "npm-hosted" {
		t.Fatalf("npm-all members = %v", members)
	}
	for _, gone := range []string{"npm-old", "only-old", "outer"} {
		if created[gone] != nil {
			t.Errorf("%s is planned", gone)
		}
	}
	if len(p.Skipped) != 3 {
		t.Errorf("skipped = %+v", p.Skipped)
	}
}

// Credentials in the source URL are used and kept out of the plan;
// redirects to another host are not followed (they would carry them).
func TestNexusURLCredentials(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed a redirect to another host")
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "mover" || p != "s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/service/rest/v1/repositorySettings" {
			_, _ = w.Write([]byte(nexusSettings))
		}
	}))
	defer srv.Close()
	plan, err := Nexus(context.Background(), &Client{BaseURL: strings.Replace(srv.URL, "http://", "http://mover:s3cret@", 1)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan.Source, "s3cret") || strings.Contains(plan.Source, "mover") {
		t.Fatalf("plan source keeps the credentials: %s", plan.Source)
	}
	redirect := httptest.NewServer(http.RedirectHandler(other.URL+"/service/rest/v1/repositorySettings", http.StatusFound))
	defer redirect.Close()
	if _, err := Nexus(context.Background(), &Client{BaseURL: redirect.URL, Username: "mover", Password: "s3cret"}); err == nil {
		t.Fatal("a redirect to another host was followed")
	}
}

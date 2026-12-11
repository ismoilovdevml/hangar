package migrate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

const nexusSettings = `[
 {"name":"maven-releases","format":"maven2","type":"hosted","url":"http://nexus/repository/maven-releases","online":true,
  "storage":{"writePolicy":"ALLOW_ONCE"},"maven":{"versionPolicy":"RELEASE","layoutPolicy":"STRICT"}},
 {"name":"maven-central","format":"maven2","type":"proxy","url":"http://nexus/repository/maven-central","online":true,
  "proxy":{"remoteUrl":"https://repo1.maven.org/maven2/","metadataMaxAge":1440,"contentMaxAge":-1}},
 {"name":"maven-public","format":"maven2","type":"group","url":"http://nexus/repository/maven-public","online":true,
  "group":{"memberNames":["maven-releases","maven-central","r-legacy"]}},
 {"name":"NPM_Internal","format":"npm","type":"hosted","url":"http://nexus/repository/NPM_Internal","storage":{"writePolicy":"ALLOW"}},
 {"name":"docker-hosted","format":"docker","type":"hosted","url":"http://nexus/repository/docker-hosted","storage":{"writePolicy":"ALLOW_ONCE"}},
 {"name":"r-legacy","format":"r","type":"hosted","url":"http://nexus/repository/r-legacy"},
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
	if len(p.Repositories) != 5 || len(p.Skipped) != 2 {
		t.Fatalf("repositories %d, skipped %+v", len(p.Repositories), p.Skipped)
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

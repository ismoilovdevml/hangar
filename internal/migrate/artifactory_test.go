package migrate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestArtifactoryPlan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, basic := r.BasicAuth()
		if (basic && (u != "mover" || p != "tok")) || (!basic && r.Header.Get("Authorization") != "Bearer tok") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/artifactory/api/repositories":
			_, _ = w.Write([]byte(`[
			 {"key":"libs-release-local","type":"LOCAL","packageType":"maven"},
			 {"key":"maven-remote","type":"REMOTE","packageType":"maven","url":"https://repo1.maven.org/maven2/"},
			 {"key":"libs-release","type":"VIRTUAL","packageType":"maven"},
			 {"key":"sbt-plugins","type":"LOCAL","packageType":"sbt"},
			 {"key":"npm-local","type":"LOCAL","packageType":"npm"},
			 {"key":"dockerhub","type":"REMOTE","packageType":"docker"},
			 {"key":"docker-local","type":"LOCAL","packageType":"docker"},
			 {"key":"conda-forge","type":"REMOTE","packageType":"conda"},
			 {"key":"conda-all","type":"VIRTUAL","packageType":"conda"},
			 {"key":"secret-remote","type":"REMOTE","packageType":"pypi"},
			 {"key":"cocoapods-local","type":"LOCAL","packageType":"cocoapods"},
			 {"key":"charts-oci","type":"LOCAL","packageType":"helmoci"},
			 {"key":"hidden-remote","type":"REMOTE","packageType":"npm","url":"http://artifactory.example/artifactory/hidden-remote"},
			 {"key":"oss-remote","type":"REMOTE","packageType":"maven","url":"https://repo.example/maven2/"},
			 {"key":"oss-virtual","type":"VIRTUAL","packageType":"maven"}]`))
		case "/artifactory/api/repositories/oss-remote", "/artifactory/api/repositories/oss-virtual":
			// The free editions: the details API is Pro only.
			w.WriteHeader(http.StatusBadRequest)
		case "/artifactory/api/repositories/hidden-remote":
			// Details without the remote URL (a user who may not read it).
			_, _ = w.Write([]byte(`{"key":"hidden-remote","rclass":"remote","packageType":"npm"}`))
		case "/artifactory/api/repositories/maven-remote":
			_, _ = w.Write([]byte(`{"key":"maven-remote","rclass":"remote","packageType":"maven","url":"https://repo1.maven.org/maven2/"}`))
		case "/artifactory/api/repositories/libs-release":
			_, _ = w.Write([]byte(`{"key":"libs-release","rclass":"virtual","packageType":"maven","repositories":["libs-release-local","maven-remote"],"defaultDeploymentRepo":"libs-release-local"}`))
		case "/artifactory/api/repositories/dockerhub":
			_, _ = w.Write([]byte(`{"key":"dockerhub","rclass":"remote","packageType":"docker","url":"https://registry-1.docker.io/"}`))
		case "/artifactory/api/repositories/conda-forge":
			_, _ = w.Write([]byte(`{"key":"conda-forge","rclass":"remote","packageType":"conda","url":"https://conda.anaconda.org/conda-forge"}`))
		case "/artifactory/api/repositories/conda-all":
			_, _ = w.Write([]byte(`{"key":"conda-all","rclass":"virtual","packageType":"conda","repositories":["conda-forge"]}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()

	p, err := Artifactory(context.Background(), &Client{BaseURL: srv.URL + "/artifactory/", Username: "mover", Password: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Repository{}
	for _, r := range p.Repositories {
		by[r.Name] = r
	}
	skipped := map[string]string{}
	for _, s := range p.Skipped {
		skipped[s.Name] = s.Reason
	}
	if p.Kind != "artifactory" || len(by) != 10 || len(skipped) != 5 || skipped["cocoapods-local"] == "" || skipped["secret-remote"] == "" || skipped["conda-all"] == "" {
		t.Fatalf("repositories %v, skipped %v", by, skipped)
	}
	// A remote whose URL cannot be read is not proxied to Artifactory itself.
	if !strings.Contains(skipped["hidden-remote"], "remote URL is not readable") {
		t.Errorf("hidden remote: %v", skipped["hidden-remote"])
	}
	// Artifactory OSS and JCR: a remote's list url is its remote; a virtual's
	// members are not readable.
	if px := by["oss-remote"].Spec["config"].(map[string]any)["proxy"].(map[string]any); px["remote_url"] != "https://repo.example/maven2/" {
		t.Errorf("free-edition remote: %v", px)
	}
	if !strings.Contains(skipped["oss-virtual"], "Artifactory Pro") {
		t.Errorf("free-edition virtual: %v", skipped["oss-virtual"])
	}
	if by["charts-oci"].Format != "docker" {
		t.Errorf("helm OCI = %+v", by["charts-oci"])
	}
	// An access token alone goes as a bearer token.
	if _, err := Artifactory(context.Background(), &Client{BaseURL: srv.URL + "/artifactory/", Password: "tok"}); err != nil {
		t.Fatalf("access token without a user name: %v", err)
	}
	cfg := func(n string) map[string]any { return by[n].Spec["config"].(map[string]any) }
	if g := cfg("libs-release")["group"].(map[string]any); g["write_member"] != "libs-release-local" || len(g["members"].([]string)) != 2 {
		t.Errorf("virtual = %v", g)
	}
	if f := cfg("sbt-plugins")["format"].(map[string]any); f["layout_policy"] != "permissive" || by["sbt-plugins"].Format != "maven" {
		t.Errorf("sbt = %v", f)
	}
	if by["conda-forge"].Format != "conda" || by["dockerhub"].Spec["type"] != "proxy" {
		t.Errorf("conda %v docker %v", by["conda-forge"], by["dockerhub"])
	}
	urls := map[string]string{}
	for _, task := range p.ImportTasks() {
		urls[task.Config["repository"].(string)] = task.Config["source"].(map[string]any)["url"].(string)
	}
	if len(urls) != 5 || urls["charts-oci"] != srv.URL+"/artifactory/api/docker/charts-oci/" || urls["npm-local"] != srv.URL+"/artifactory/api/npm/npm-local/" ||
		urls["docker-local"] != srv.URL+"/artifactory/api/docker/docker-local/" || urls["libs-release-local"] != srv.URL+"/artifactory/libs-release-local/" {
		t.Fatalf("import sources %v", urls)
	}
}

func TestHarborPlan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2.0/projects":
			// Ten per page at most, whatever page_size asks: paging goes on
			// to an empty page.
			long := strings.Repeat("x", 70)
			switch r.URL.Query().Get("page") {
			case "1":
				_, _ = w.Write([]byte(`[{"name":"team-a","project_id":2,"metadata":{"public":"false"}},
				 {"name":"library","project_id":1,"metadata":{"public":"true"}}]`))
			case "2":
				_, _ = w.Write([]byte(`[{"name":"dockerhub-cache","project_id":3,"registry_id":1,"metadata":{"public":"false"}},
				 {"name":"` + long + `a","project_id":4,"metadata":{}}, {"name":"` + long + `b","project_id":5,"metadata":{}}]`))
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		case "/api/v2.0/registries/1":
			_, _ = w.Write([]byte(`{"name":"hub","url":"https://hub.docker.com","type":"docker-hub"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	p, err := Harbor(context.Background(), &Client{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Repository{}
	for _, r := range p.Repositories {
		by[r.Name] = r
	}
	for n := range by {
		if len(n) > 63 {
			t.Errorf("name %q is longer than 63", n)
		}
	}
	if len(by) != 5 || by["dockerhub-cache"].Type != "proxy" ||
		by["dockerhub-cache"].Spec["config"].(map[string]any)["proxy"].(map[string]any)["remote_url"] != "https://registry-1.docker.io" ||
		by["library"].Spec["config"].(map[string]any)["anonymous_read"] != true {
		t.Fatalf("plan %+v", by)
	}
	tasks := p.ImportTasks()
	if len(tasks) != 4 || tasks[0].Config["strip_prefix"] != "library/" || tasks[0].Config["source"].(map[string]any)["url"] != srv.URL+"/" {
		t.Fatalf("tasks %+v", tasks)
	}
}

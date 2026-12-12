package migrate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestArtifactoryPlan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "mover" || p != "tok" {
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
			 {"key":"cocoapods-local","type":"LOCAL","packageType":"cocoapods"}]`))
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
	if p.Kind != "artifactory" || len(by) != 8 || len(skipped) != 3 || skipped["cocoapods-local"] == "" || skipped["secret-remote"] == "" || skipped["conda-all"] == "" {
		t.Fatalf("repositories %v, skipped %v", by, skipped)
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
	if len(urls) != 4 || urls["npm-local"] != srv.URL+"/artifactory/api/npm/npm-local/" ||
		urls["docker-local"] != srv.URL+"/artifactory/api/docker/docker-local/" || urls["libs-release-local"] != srv.URL+"/artifactory/libs-release-local/" {
		t.Fatalf("import sources %v", urls)
	}
}

func TestHarborPlan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2.0/projects":
			_, _ = w.Write([]byte(`[{"name":"team-a","project_id":2,"metadata":{"public":"false"}},
			 {"name":"library","project_id":1,"metadata":{"public":"true"}},
			 {"name":"dockerhub-cache","project_id":3,"registry_id":1,"metadata":{"public":"false"}}]`))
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
	if len(by) != 3 || by["dockerhub-cache"].Type != "proxy" ||
		by["dockerhub-cache"].Spec["config"].(map[string]any)["proxy"].(map[string]any)["remote_url"] != "https://registry-1.docker.io" ||
		by["library"].Spec["config"].(map[string]any)["anonymous_read"] != true {
		t.Fatalf("plan %+v", by)
	}
	tasks := p.ImportTasks()
	if len(tasks) != 2 || tasks[0].Config["strip_prefix"] != "library/" || tasks[0].Config["source"].(map[string]any)["url"] != srv.URL+"/" {
		t.Fatalf("tasks %+v", tasks)
	}
}

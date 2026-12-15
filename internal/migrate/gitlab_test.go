package migrate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestGitLabPlan(t *testing.T) {
	var listed string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer glpat" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("page") > "1" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		switch r.URL.Path {
		case "/api/v4/user":
			_, _ = w.Write([]byte(`{"username":"mover","is_admin":false}`))
		case "/api/v4/projects":
			listed = r.URL.RawQuery
			_, _ = w.Write([]byte(`[
			 {"id":7,"path_with_namespace":"acme/backend","namespace":{"full_path":"acme"},"visibility":"private"},
			 {"id":9,"path_with_namespace":"acme/web/site","namespace":{"full_path":"acme/web"},"visibility":"public"},
			 {"id":11,"path_with_namespace":"acme/empty","namespace":{"full_path":"acme"},"visibility":"private"}]`))
		case "/api/v4/projects/7/packages":
			_, _ = w.Write([]byte(`[
			 {"id":1,"name":"@acme/client","version":"1.0.0","package_type":"npm","status":"default"},
			 {"id":2,"name":"@acme/client","version":"1.1.0","package_type":"npm","status":"default"},
			 {"id":3,"name":"com/acme/core","version":"2.0.0","package_type":"maven","status":"default"},
			 {"id":4,"name":"tool","version":"3.1.0","package_type":"generic","status":"default"},
			 {"id":5,"name":"half","version":"0.1","package_type":"pypi","status":"processing"},
			 {"id":6,"name":"zlib","version":"1.3","package_type":"conan","status":"default"},
			 {"id":8,"name":"acme/lib","version":"1.0.0","package_type":"composer","status":"default"}]`))
		case "/api/v4/projects/7/packages/4/package_files":
			_, _ = w.Write([]byte(`[{"file_name":"tool-linux-amd64"},{"file_name":"tool-linux-amd64"},{"file_name":"SHA256SUMS"}]`))
		case "/api/v4/projects/7/registry/repositories":
			_, _ = w.Write([]byte(`[{"path":"acme/backend","location":"registry.gitlab.example/acme/backend"},
			 {"path":"acme/backend/worker","location":"registry.gitlab.example/acme/backend/worker"}]`))
		case "/api/v4/projects/9/packages":
			_, _ = w.Write([]byte(`[{"id":20,"name":"site-chart","version":"0.2.0","package_type":"helm","status":"default"}]`))
		case "/api/v4/projects/9/registry/repositories", "/api/v4/projects/11/registry/repositories":
			_, _ = w.Write([]byte(`[]`))
		case "/api/v4/projects/11/packages":
			w.WriteHeader(http.StatusForbidden) // the package registry is off
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// A user name is the package clients' business: the API takes the token alone.
	p, err := GitLab(context.Background(), &Client{BaseURL: srv.URL + "/", Username: "mover", Password: "glpat"})
	if err != nil {
		t.Fatal(err)
	}
	if listed == "" || !strings.Contains(listed, "membership=true") {
		t.Errorf("a non-administrator's projects were listed with %q", listed)
	}
	by := map[string]Repository{}
	for _, r := range p.Repositories {
		by[r.Name] = r
	}
	names := []string{}
	for _, r := range p.Repositories {
		names = append(names, r.Name)
	}
	want := []string{"acme-backend-composer", "acme-backend-raw", "acme-backend-maven", "acme-backend-npm", "acme-backend-docker", "acme-web-site-helm"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("repositories %v, want %v", names, want)
	}
	api := srv.URL + "/api/v4/projects/7/packages/"
	if by["acme-backend-npm"].URL != api+"npm/" || !reflect.DeepEqual(by["acme-backend-npm"].Import["packages"], []string{"@acme/client"}) {
		t.Errorf("npm %+v", by["acme-backend-npm"])
	}
	if !reflect.DeepEqual(by["acme-backend-maven"].Import["packages"], []string{"com.acme:core"}) {
		t.Errorf("maven %+v", by["acme-backend-maven"])
	}
	if !reflect.DeepEqual(by["acme-backend-raw"].Import["files"], []string{"tool/3.1.0/SHA256SUMS", "tool/3.1.0/tool-linux-amd64"}) {
		t.Errorf("generic %+v", by["acme-backend-raw"])
	}
	d := by["acme-backend-docker"]
	if d.URL != "http://registry.gitlab.example" || d.Import["strip_prefix"] != "acme/" ||
		!reflect.DeepEqual(d.Import["packages"], []string{"acme/backend", "acme/backend/worker"}) {
		t.Errorf("docker %+v", d)
	}
	if by["acme-web-site-helm"].URL != srv.URL+"/api/v4/projects/9/packages/helm/stable" {
		t.Errorf("helm %+v", by["acme-web-site-helm"])
	}
	if len(p.Skipped) != 1 || p.Skipped[0].Format != "conan" {
		t.Errorf("skipped %+v", p.Skipped)
	}

	// Composer has no import yet: a repository without a task.
	tasks := map[string]map[string]any{}
	for _, tk := range p.ImportTasks() {
		tasks[tk.Config["repository"].(string)] = tk.Config
	}
	if len(tasks) != 5 || tasks["acme-backend-composer"] != nil {
		t.Fatalf("tasks %+v", tasks)
	}
	if tasks["acme-web-site-helm"]["source"].(map[string]any)["url"] != srv.URL+"/api/v4/projects/9/packages/helm/stable/" ||
		tasks["acme-backend-npm"]["prereleases"] != true ||
		tasks["acme-backend-npm"]["source"].(map[string]any)["token"] != "" || tasks["acme-backend-maven"]["source"].(map[string]any)["username"] != "" {
		t.Errorf("tasks %+v", tasks)
	}
}

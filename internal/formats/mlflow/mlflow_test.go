package mlflow_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/mlflow"
)

const root = "/repository/ml/api/2.0/mlflow-artifacts/artifacts"

type env struct {
	t   *testing.T
	env *coretest.Env
	h   http.Handler
}

func newEnv(t *testing.T) (*env, *core.Repository) {
	t.Helper()
	e := coretest.NewEnv(t)
	e.BaseURL = "https://hangar.example.com"
	e.Auth.AddUser("alice", "secret")
	repo := e.AddRepo(t, &core.Repository{Name: "ml", Format: mlflow.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}}})
	for _, a := range []string{"read", "write", "delete"} {
		e.AuthZ.Grant("alice", "repo:ml:"+a)
	}
	return &env{t: t, env: e, h: formats.NewHandler(e.Deps(), mlflow.New())}, repo
}

func (e *env) do(method, path string, body []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.SetBasicAuth("alice", "secret")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

type listed struct {
	Path     string `json:"path"`
	IsDir    bool   `json:"is_dir"`
	FileSize *int64 `json:"file_size"`
}

func (e *env) list(path string) []listed {
	e.t.Helper()
	rec := e.do(http.MethodGet, "/repository/ml/api/2.0/mlflow-artifacts/artifacts?path="+path, nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("list %q = %d %s", path, rec.Code, rec.Body)
	}
	var doc struct {
		Files []listed `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		e.t.Fatal(err)
	}
	return doc.Files
}

func TestArtifacts(t *testing.T) {
	e, repo := newEnv(t)
	files := map[string]string{
		"1/run9/artifacts/model/MLmodel":             "flavors:\n  python_function: {}\n",
		"1/run9/artifacts/model/model.pkl":           "pickle bytes",
		"1/run9/artifacts/metrics.json":              `{"auc": 0.91}`,
		"1/models/m-7f3a/artifacts/MLmodel":          "flavors: {}\n",
		"1/models/m-7f3a/artifacts/python_model.pkl": "cloudpickle",
		"notes/readme.txt":                           "loose file",
	}
	for p, data := range files {
		if rec := e.do(http.MethodPut, root+"/"+p, []byte(data)); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s = %d %s", p, rec.Code, rec.Body)
		}
	}
	// Refused: other bytes for a stored file, a file over a directory or
	// under a file, a directory path.
	for _, c := range []struct {
		path string
		code int
	}{
		{"1/run9/artifacts/metrics.json", http.StatusConflict},
		{"1/run9/artifacts/model", http.StatusConflict},
		{"1/run9/artifacts/metrics.json/x", http.StatusConflict},
		{"1/run9/artifacts/model/", http.StatusBadRequest},
	} {
		if rec := e.do(http.MethodPut, root+"/"+c.path, []byte("other")); rec.Code != c.code {
			t.Errorf("PUT %s = %d %s, want %d", c.path, rec.Code, rec.Body, c.code)
		}
	}

	// Listings name entries relative to the listed directory; files carry
	// their size, directories none.
	got := e.list("1/run9/artifacts")
	if len(got) != 2 || got[0].Path != "metrics.json" || got[0].IsDir || got[0].FileSize == nil || *got[0].FileSize != int64(len(files["1/run9/artifacts/metrics.json"])) ||
		got[1].Path != "model" || !got[1].IsDir || got[1].FileSize != nil {
		t.Fatalf("list run = %+v", got)
	}
	if top := e.list(""); len(top) != 2 || top[0].Path != "1" || top[1].Path != "notes" {
		t.Fatalf("list root = %+v", top)
	}
	if file := e.list("1/run9/artifacts/metrics.json"); len(file) != 0 {
		t.Fatalf("list of a file = %+v", file)
	}
	if rec := e.do(http.MethodGet, root+"/1/run9/artifacts/model/model.pkl", nil); rec.Code != http.StatusOK || rec.Body.String() != "pickle bytes" {
		t.Fatalf("download = %d %s", rec.Code, rec.Body)
	}

	// One component per run and per logged model, with its files.
	run, err := e.env.Components.GetComponent(t.Context(), repo.ID, "1", "run9", "")
	if err != nil || run.Attributes["kind"] != "run" {
		t.Fatalf("run component = %+v %v", run, err)
	}
	model, err := e.env.Components.GetComponent(t.Context(), repo.ID, "1", "m-7f3a", "")
	if err != nil || model.Attributes["kind"] != "model" {
		t.Fatalf("model component = %+v %v", model, err)
	}
	c := mlflow.New().Coordinates(&core.Asset{Path: "1/models/m-7f3a/artifacts/MLmodel"})
	if c.Namespace != "1" || c.Name != "m-7f3a" || c.Extra["kind"] != "model" {
		t.Fatalf("coordinates = %+v", c)
	}

	// A quarantined run cannot be downloaded.
	e.env.Components.SetQuarantined(run.ID, true)
	if rec := e.do(http.MethodGet, root+"/1/run9/artifacts/metrics.json", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("quarantined download = %d", rec.Code)
	}
	e.env.Components.SetQuarantined(run.ID, false)

	// Deleting a directory deletes its files, and the run once it is empty.
	if rec := e.do(http.MethodDelete, root+"/1/run9/artifacts/model", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete dir = %d %s", rec.Code, rec.Body)
	}
	if got := e.list("1/run9/artifacts"); len(got) != 1 || got[0].Path != "metrics.json" {
		t.Fatalf("after delete = %+v", got)
	}
	if rec := e.do(http.MethodDelete, root+"/1/run9/artifacts/metrics.json", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete file = %d %s", rec.Code, rec.Body)
	}
	if _, err := e.env.Components.GetComponent(t.Context(), repo.ID, "1", "run9", ""); err == nil {
		t.Fatal("the emptied run is still a component")
	}
	for _, p := range []string{root, root + "/", root + "/1/run9"} {
		if rec := e.do(http.MethodDelete, p, nil); rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Errorf("DELETE %s = %d", p, rec.Code)
		}
	}
	// MLflow asks for server-info and multipart routes and falls back on 404.
	for _, p := range []string{"/repository/ml/api/3.0/mlflow/server-info", "/repository/ml/api/2.0/mlflow-artifacts/mpu/create/x"} {
		if rec := e.do(http.MethodPost, p, nil); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s = %d", p, rec.Code)
		}
	}
}

func TestValidate(t *testing.T) {
	f := mlflow.New()
	for _, cfg := range []map[string]any{nil, {"pickle": "scan"}, {"pickle": "deny"}} {
		if err := f.Validate(&core.Repository{Name: "m", Format: mlflow.Name, Type: core.RepoHosted, Config: core.RepoConfig{Format: cfg}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []*core.Repository{
		{Name: "m", Format: mlflow.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://x"}}},
		{Name: "m", Format: mlflow.Name, Type: core.RepoGroup, Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"a"}}}},
		{Name: "m", Format: mlflow.Name, Type: core.RepoHosted, Config: core.RepoConfig{Format: map[string]any{"x": 1}}},
		{Name: "m", Format: mlflow.Name, Type: core.RepoHosted, Config: core.RepoConfig{Format: map[string]any{"pickle": "maybe"}}},
	} {
		if err := f.Validate(r); err == nil {
			t.Errorf("%s %v accepted", r.Type, r.Config)
		}
	}
}

// A pickle that runs os.system when loaded, and one that imports nothing.
var (
	evilPickle  = []byte("cos\nsystem\n(S'id'\ntR.")
	plainPickle = []byte("\x80\x02}q\x00X\x01\x00\x00\x00aq\x01K\x01s.")
)

func TestModelFiles(t *testing.T) {
	e, repo := newEnv(t)
	// requirements.txt and conda.yaml pins land on the model as
	// python_requirements; unpinned and conda entries do not.
	reqs := "mlflow==3.18.1\nscikit-learn == 1.5.0 ; python_version >= '3.9'\nnumpy>=1.20\ngit+https://x/y.git\nurllib3[socks]==1.26.4  # pinned\n"
	conda := "channels:\n- conda-forge\ndependencies:\n- python=3.11.9\n- pip<=24.0\n- pip:\n  - mlflow==3.18.1\n  - cloudpickle==3.1.0\n"
	for p, data := range map[string][]byte{
		"1/models/m-1/artifacts/requirements.txt":  []byte(reqs),
		"1/models/m-1/artifacts/conda.yaml":        []byte(conda),
		"1/models/m-1/artifacts/python_model.pkl":  evilPickle,
		"1/models/m-1/artifacts/model/weights.pkl": plainPickle,
	} {
		if rec := e.do(http.MethodPut, root+"/"+p, data); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s = %d %s", p, rec.Code, rec.Body)
		}
	}
	c, err := e.env.Components.GetComponent(t.Context(), repo.ID, "1", "m-1", "")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(c.Attributes["python_requirements"])
	if string(got) != `["cloudpickle==3.1.0","mlflow==3.18.1","scikit-learn==1.5.0","urllib3==1.26.4"]` {
		t.Fatalf("python_requirements = %s", got)
	}
	unsafeFiles, _ := json.Marshal(c.Attributes["unsafe_files"])
	if string(unsafeFiles) != `["1/models/m-1/artifacts/python_model.pkl"]` {
		t.Fatalf("unsafe_files = %s", unsafeFiles)
	}
	a, err := e.env.Components.GetAsset(t.Context(), repo.ID, "1/models/m-1/artifacts/python_model.pkl")
	if err != nil {
		t.Fatal(err)
	}
	scan, _ := json.Marshal(a.Attributes["modelscan"])
	if !strings.Contains(string(scan), `"unsafe":["os.system"]`) {
		t.Fatalf("modelscan attribute = %s", scan)
	}

	// pickle: scan refuses the pickle that runs code and keeps the plain
	// one; deny refuses both.
	for policy, want := range map[string][2]int{"scan": {http.StatusForbidden, http.StatusOK}, "deny": {http.StatusForbidden, http.StatusForbidden}} {
		name := "ml-" + policy
		e.env.AddRepo(t, &core.Repository{Name: name, Format: mlflow.Name, Type: core.RepoHosted,
			Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}, Format: map[string]any{"pickle": policy}}})
		for _, a := range []string{"read", "write"} {
			e.env.AuthZ.Grant("alice", "repo:"+name+":"+a)
		}
		base := "/repository/" + name + "/api/2.0/mlflow-artifacts/artifacts/2/run1/artifacts/"
		if rec := e.do(http.MethodPut, base+"model.pkl", evilPickle); rec.Code != want[0] || !strings.Contains(rec.Body.String(), "os.system") && policy == "scan" {
			t.Errorf("%s: evil pickle = %d %s, want %d", policy, rec.Code, rec.Body, want[0])
		}
		if rec := e.do(http.MethodPut, base+"weights.pkl", plainPickle); rec.Code != want[1] {
			t.Errorf("%s: plain pickle = %d %s, want %d", policy, rec.Code, rec.Body, want[1])
		}
		if rec := e.do(http.MethodGet, base+"model.pkl", nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: a refused file is served: %d", policy, rec.Code)
		}
	}
}

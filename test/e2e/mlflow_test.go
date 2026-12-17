//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// MLflow (docs/guides/mlflow.md) with the real server and client: an
// MLflow tracking server (SQLite) whose default artifact root is a Hangar
// mlflow repository. The client logs a run with a text artifact and a
// pyfunc model registered as a model version, loads the version back
// through models:/ and predicts with it, lists and downloads the run's
// artifacts, and deletes them; every artifact byte goes through Hangar
// with the credentials the client sends to the tracking server.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_USER and mlflow (its
// uv tool environment's python next to it).
func TestMLflow(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	user := requireEnv(t, "HANGAR_E2E_USER")
	mlflowBin := requireTool(t, "mlflow")
	real, err := filepath.EvalSymlinks(mlflowBin)
	if err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(filepath.Dir(real), "python")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	repo := "mlflow-" + sfx
	if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories",
		map[string]any{"name": repo, "format": "mlflow", "type": "hosted", "config": map[string]any{"scan_on_arrival": true}}); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", repo, code, b)
	}
	// A second store refuses model files whose loading runs code.
	strict := repo + "-strict"
	if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories",
		map[string]any{"name": strict, "format": "mlflow", "type": "hosted", "config": map[string]any{"format": map[string]any{"pickle": "scan"}}}); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", strict, code, b)
	}
	root := base + "/repository/" + repo + "/api/2.0/mlflow-artifacts/artifacts"

	// The tracking server keeps runs and the registry in SQLite and only
	// hands out the artifact root; clients write there themselves.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := exec.CommandContext(ctx, mlflowBin, "server", "--host", "127.0.0.1", "--port", fmt.Sprint(port),
		"--backend-store-uri", "sqlite:///"+filepath.Join(dir, "mlflow.db"),
		"--default-artifact-root", root, "--no-serve-artifacts", "--workers", "1")
	logs, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	server.Stdout, server.Stderr = logs, logs
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	tracking := fmt.Sprintf("http://127.0.0.1:%d", port)
	for deadline := time.Now().Add(2 * time.Minute); ; {
		if resp, err := http.Get(tracking + "/health"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(logs.Name())
			t.Fatalf("mlflow server did not start:\n%s", b)
		}
		time.Sleep(time.Second)
	}

	script := `
import os, sys, tempfile
import mlflow, mlflow.pyfunc
from mlflow import MlflowClient

class AddOne(mlflow.pyfunc.PythonModel):
    def predict(self, context, model_input, params=None):
        return [x + 1 for x in model_input]

mlflow.set_experiment("hangar-e2e-` + sfx + `")
with mlflow.start_run() as run:
    mlflow.log_text("hello from ` + sfx + `", "notes/hello.txt")
    info = mlflow.pyfunc.log_model(name="model", python_model=AddOne(), registered_model_name="adder-` + sfx + `",
        pip_requirements=["mlflow", "urllib3==1.26.4"])
print("MODEL_ID", info.model_id)
print("ARTIFACT_URI", run.info.artifact_uri)

model = mlflow.pyfunc.load_model("models:/adder-` + sfx + `/1")
print("PREDICT", model.predict([1, 41]))

client = MlflowClient()
print("LIST", sorted(f.path for f in client.list_artifacts(run.info.run_id)))
out = mlflow.artifacts.download_artifacts(run_id=run.info.run_id, artifact_path="notes/hello.txt", dst_path=tempfile.mkdtemp())
print("TEXT", open(out).read())

from mlflow.store.artifact.artifact_repository_registry import get_artifact_repository
get_artifact_repository(run.info.artifact_uri).delete_artifacts("notes")
print("AFTER_DELETE", sorted(f.path for f in client.list_artifacts(run.info.run_id)))

# The strict store refuses the pyfunc model: its cloudpickle runs code.
strict = mlflow.create_experiment("strict-` + sfx + `", artifact_location="` + base + `/repository/` + strict + `/api/2.0/mlflow-artifacts/artifacts/strict")
mlflow.set_experiment(experiment_id=strict)
try:
    with mlflow.start_run():
        mlflow.pyfunc.log_model(name="model", python_model=AddOne())
    print("STRICT accepted")
except Exception as e:
    print("STRICT refused", "pickle policy scan" in str(e))
`
	cmd := exec.Command(python, "-c", script)
	cmd.Env = append(os.Environ(), "MLFLOW_TRACKING_URI="+tracking,
		"MLFLOW_TRACKING_USERNAME="+user, "MLFLOW_TRACKING_PASSWORD="+token)
	out, err := cmd.CombinedOutput()
	if err != nil {
		b, _ := os.ReadFile(logs.Name())
		t.Fatalf("mlflow client: %v\n%s\nserver:\n%s", err, out, b)
	}
	s := string(out)
	for _, want := range []string{
		"ARTIFACT_URI " + root + "/",
		"PREDICT [2, 42]",
		"'notes'",
		"TEXT hello from " + sfx,
		"AFTER_DELETE [",
		"STRICT refused True",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in the client output:\n%s", want, s)
		}
	}
	if _, after, _ := strings.Cut(s, "AFTER_DELETE"); strings.Contains(after, "'notes'") {
		t.Fatalf("notes still listed after delete_artifacts:\n%s", s)
	}

	// The logged model's files are in Hangar (MLflow 3 keeps a model under
	// {experiment}/models/{model id}/artifacts), one component per model,
	// its pinned requirements scanned against PyPI advisories and listed
	// in its SBOM.
	_, rest, _ := strings.Cut(s, "MODEL_ID ")
	modelID := strings.Fields(rest)[0]
	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+repo+"&name="+modelID, nil)
	var comps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if code != http.StatusOK || json.Unmarshal(b, &comps) != nil || len(comps.Items) != 1 {
		t.Fatalf("model %s in %s: %d %s", modelID, repo, code, b)
	}
	id := comps.Items[0].ID
	deadline := time.Now().Add(5 * time.Minute)
	for {
		code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components/"+id+"/findings?limit=500", nil)
		var res struct {
			Items []e2eFinding `json:"items"`
			Scan  struct {
				Status string `json:"status"`
			} `json:"scan"`
		}
		if code != http.StatusOK || json.Unmarshal(b, &res) != nil {
			t.Fatalf("findings: %d %s", code, b)
		}
		if res.Scan.Status == "ok" && len(res.Items) > 0 {
			found := false
			for _, f := range res.Items {
				found = found || (f.Package == "urllib3" && f.Installed == "1.26.4")
			}
			if !found {
				t.Fatalf("model findings without urllib3 1.26.4: %s", b)
			}
			t.Logf("model %s: %d findings from its requirements", modelID, len(res.Items))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("model %s not scanned: %s", modelID, b)
		}
		if res.Scan.Status == "ok" {
			// Scanned before requirements.txt arrived: scan again.
			npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/components/"+id+":scan", nil)
		}
		time.Sleep(3 * time.Second)
	}
	code, b = npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components/"+id+"/sbom", nil)
	if code != http.StatusOK || !strings.Contains(string(b), "pkg:pypi/urllib3@1.26.4") || !strings.Contains(string(b), "machine-learning-model") {
		t.Fatalf("model SBOM: %d %s", code, b)
	}
}

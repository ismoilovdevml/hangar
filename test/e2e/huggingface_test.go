//go:build e2e

package e2e

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Hugging Face Hub proxy (docs/guides/huggingface.md) with the real hf CLI
// and huggingface_hub: files of a model on huggingface.co are downloaded
// through a huggingface proxy repository, the LFS weights byte for byte, and
// a second client with an empty cache gets them from Hangar's cache.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, hf (huggingface_hub) with its
// python, and huggingface.co.
func TestHuggingFace(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	hf := requireTool(t, "hf")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	repo := "hf-" + hex.EncodeToString(rb[:])
	if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", map[string]any{"name": repo, "format": "huggingface", "type": "proxy",
		"config": map[string]any{"proxy": map[string]any{"remote_url": "https://huggingface.co"}}}); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", repo, code, b)
	}
	const model = "hf-internal-testing/tiny-random-gpt2"
	const weightsSHA = "8111d5afb0715dbf5a31396d31432cb56370ba23f6650a035ea0fc8a20b4e500" // model.safetensors, as the Hub lists it
	download := func() string {
		t.Helper()
		dir := t.TempDir()
		cmd := exec.Command(hf, "download", model, "config.json", "model.safetensors", "--local-dir", dir)
		cmd.Env = append(os.Environ(), "HF_ENDPOINT="+base+"/repository/"+repo, "HF_TOKEN="+token, "HF_HOME="+t.TempDir(), "HF_HUB_DISABLE_TELEMETRY=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			if strings.Contains(string(out), "huggingface.co") && strings.Contains(string(out), "502") {
				t.Skipf("huggingface.co not reachable: %s", out)
			}
			t.Fatalf("hf download: %v\n%s", err, out)
		}
		return dir
	}
	check := func(dir string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, "model.safetensors"))
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != weightsSHA {
			t.Fatalf("model.safetensors sha256 %x, want %s", sum, weightsSHA)
		}
		if cfg, err := os.ReadFile(filepath.Join(dir, "config.json")); err != nil || !strings.Contains(string(cfg), "gpt2") {
			t.Fatalf("config.json: %v %s", err, cfg)
		}
	}
	check(download())
	// A second client with an empty cache: served from Hangar.
	check(download())
	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+repo, nil)
	if code != http.StatusOK || !strings.Contains(string(b), `"tiny-random-gpt2"`) {
		t.Fatalf("cached components: %d %s", code, b)
	}
	// huggingface_hub's snapshot_download through the same endpoint.
	real, err := filepath.EvalSymlinks(hf) // the python of hf's own environment
	if err != nil {
		t.Fatal(err)
	}
	py := filepath.Join(filepath.Dir(real), "python")
	snap := exec.Command(py, "-c", `import sys; from huggingface_hub import snapshot_download; print(snapshot_download("`+model+`", allow_patterns=["*.json"], local_dir=sys.argv[1]))`, t.TempDir())
	snap.Env = append(os.Environ(), "HF_ENDPOINT="+base+"/repository/"+repo, "HF_TOKEN="+token, "HF_HOME="+t.TempDir())
	if out, err := snap.CombinedOutput(); err != nil {
		t.Fatalf("snapshot_download: %v\n%s", err, out)
	}
}

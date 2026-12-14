//go:build e2e

package e2e

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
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

// Hosted Hugging Face repositories (docs/guides/ai-models.md) with the real
// hf CLI and huggingface_hub: hf upload creates a model and commits files
// through Xet (hf_xet, the default), upload_folder commits a second
// revision over LFS (HF_HUB_DISABLE_XET=1), and hf download and
// snapshot_download get exactly the uploaded bytes back, by branch and by
// commit.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, and hf (huggingface_hub) with its
// python.
func TestHuggingFaceHosted(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	hf := requireTool(t, "hf")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	repo := "hfh-" + hex.EncodeToString(rb[:])
	if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", map[string]any{"name": repo, "format": "huggingface", "type": "hosted"}); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", repo, code, b)
	}
	env := append(os.Environ(), "HF_ENDPOINT="+base+"/repository/"+repo, "HF_TOKEN="+token, "HF_HOME="+t.TempDir(),
		"HF_XET_CACHE="+t.TempDir(), "HF_HUB_DISABLE_TELEMETRY=1")
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return string(out)
	}
	src := t.TempDir()
	weights := make([]byte, 3<<20)
	_, _ = rand.Read(weights)
	if err := os.WriteFile(filepath.Join(src, "model.safetensors"), weights, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "config.json"), []byte(`{"model_type":"gpt2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Compressible weights: Xet stores their chunks LZ4 or byte-grouped.
	floats := make([]byte, 2<<20)
	for i := 0; i+4 <= len(floats); i += 4 {
		binary.LittleEndian.PutUint32(floats[i:], math.Float32bits(float32(i%977)/977))
	}
	if err := os.WriteFile(filepath.Join(src, "adapter.safetensors"), floats, 0o600); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(hf)
	if err != nil {
		t.Fatal(err)
	}
	py := filepath.Join(filepath.Dir(real), "python")
	// The first upload goes through Xet: hf_xet is installed, as by default.
	run(py, "-c", "import hf_xet")
	const id = "acme/tiny-hosted"
	run(hf, "upload", id, src, ".", "--commit-message", "first")

	got := t.TempDir()
	run(hf, "download", id, "--local-dir", got)
	for name, want := range map[string][]byte{"model.safetensors": weights, "adapter.safetensors": floats} {
		if b, err := os.ReadFile(filepath.Join(got, name)); err != nil || !bytes.Equal(b, want) {
			t.Fatalf("downloaded %s: %v, %d bytes", name, err, len(b))
		}
	}

	// A second revision over LFS; the first commit stays as it was.
	env = append(env, "HF_HUB_DISABLE_XET=1")
	if err := os.WriteFile(filepath.Join(src, "README.md"), []byte("---\nlicense: apache-2.0\n---\n# tiny\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `import sys
from huggingface_hub import HfApi, snapshot_download
api = HfApi()
first = api.model_info(sys.argv[1]).sha
api.upload_folder(repo_id=sys.argv[1], folder_path=sys.argv[2], commit_message="second", delete_patterns=["config.json"])
info = api.model_info(sys.argv[1], files_metadata=True)
names = sorted(s.rfilename for s in info.siblings)
assert names == [".gitattributes", "README.md", "adapter.safetensors", "model.safetensors"], names
old = snapshot_download(sys.argv[1], revision=first, local_dir=sys.argv[3])
print(first, info.sha, open(old + "/config.json").read())
`
	_ = os.Remove(filepath.Join(src, "config.json"))
	out := run(py, "-c", script, id, src, t.TempDir())
	if !strings.Contains(out, "gpt2") {
		t.Fatalf("upload_folder and the first commit's snapshot: %s", out)
	}
	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+repo, nil)
	if code != http.StatusOK || strings.Count(string(b), `"tiny-hosted"`) < 3 { // create, first, second
		t.Fatalf("versions: %d %s", code, b)
	}
}

// Pickle policies (docs/guides/ai-models.md#pickle-files) with the real hf
// client: under scan, a real PyTorch checkpoint (tensors only) downloads;
// under deny it is refused and model.safetensors still downloads.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, hf and huggingface.co.
func TestHuggingFacePickle(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	hf := requireTool(t, "hf")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	const model = "hf-internal-testing/tiny-random-gpt2"
	download := func(repo, file string) (string, error) {
		t.Helper()
		cmd := exec.Command(hf, "download", model, file, "--local-dir", t.TempDir())
		cmd.Env = append(os.Environ(), "HF_ENDPOINT="+base+"/repository/"+repo, "HF_TOKEN="+token, "HF_HOME="+t.TempDir(), "HF_HUB_DISABLE_TELEMETRY=1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, policy := range []string{"scan", "deny"} {
		repo := "hf-" + policy + "-" + sfx
		if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", map[string]any{"name": repo, "format": "huggingface", "type": "proxy",
			"config": map[string]any{"proxy": map[string]any{"remote_url": "https://huggingface.co"}, "format": map[string]any{"pickle": policy}}}); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", repo, code, b)
		}
		out, err := download(repo, "pytorch_model.bin")
		if err != nil && strings.Contains(out, "huggingface.co") && strings.Contains(out, "502") {
			t.Skipf("huggingface.co not reachable: %s", out)
		}
		switch policy {
		case "scan":
			if err != nil {
				t.Fatalf("scan: a tensor checkpoint was refused: %v\n%s", err, out)
			}
		case "deny":
			if err == nil || !strings.Contains(out, "403") {
				t.Fatalf("deny: pytorch_model.bin = %v\n%s", err, out)
			}
			if out, err := download(repo, "model.safetensors"); err != nil {
				t.Fatalf("deny: model.safetensors: %v\n%s", err, out)
			}
		}
	}
}

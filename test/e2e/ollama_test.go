//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Ollama models through a docker proxy repository of registry.ollama.ai
// (docs/guides/ai-models.md), with the real ollama client: a model is
// pulled through a connector port, answers an embedding request, is
// described by its version's model attribute, and a second ollama with an
// empty model store gets it from Hangar's cache.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, ollama, and registry.ollama.ai.
func TestOllama(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	ollama := requireTool(t, "ollama")
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	host := u.Hostname()
	if host == "localhost" {
		host = "127.0.0.1" // ollama tries ::1 first; connector ports listen where the server does
	}
	port := freePort(t, host)
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	repo := "ollama-" + hex.EncodeToString(rb[:])
	if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", map[string]any{"name": repo, "format": "docker", "type": "proxy",
		"config": map[string]any{"anonymous_read": true, "proxy": map[string]any{"remote_url": "https://registry.ollama.ai"},
			"connector": map[string]any{"http_port": port}}}); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", repo, code, b)
	}
	registry := net.JoinHostPort(host, fmt.Sprint(port))
	waitPort(t, registry)
	const model = "library/all-minilm:22m" // 46 MB
	ref := registry + "/" + model

	pull := func() string {
		t.Helper()
		api := freePort(t, "127.0.0.1")
		addr := fmt.Sprintf("127.0.0.1:%d", api)
		serve := exec.Command(ollama, "serve")
		serve.Env = append(os.Environ(), "OLLAMA_HOST="+addr, "OLLAMA_MODELS="+t.TempDir(), "HOME="+t.TempDir())
		if err := serve.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = serve.Process.Kill(); _ = serve.Wait() })
		waitPort(t, addr)
		cmd := exec.Command(ollama, "pull", "--insecure", ref)
		cmd.Env = append(os.Environ(), "OLLAMA_HOST="+addr)
		if out, err := cmd.CombinedOutput(); err != nil {
			if strings.Contains(string(out), "registry.ollama.ai") && strings.Contains(string(out), "502") {
				t.Skipf("registry.ollama.ai not reachable: %s", out)
			}
			t.Fatalf("ollama pull %s: %v\n%s", ref, err, out)
		}
		return addr
	}
	addr := pull()
	resp, err := http.Post("http://"+addr+"/api/embed", "application/json", strings.NewReader(`{"model":"`+ref+`","input":"hangar"}`))
	if err != nil {
		t.Fatal(err)
	}
	var emb struct {
		Embeddings [][]float64 `json:"embeddings"`
	}
	err = json.NewDecoder(resp.Body).Decode(&emb)
	_ = resp.Body.Close()
	if err != nil || len(emb.Embeddings) != 1 || len(emb.Embeddings[0]) != 384 {
		t.Fatalf("embedding through the pulled model: %v %d", err, len(emb.Embeddings))
	}

	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+repo, nil)
	if code != http.StatusOK {
		t.Fatalf("components: %d %s", code, b)
	}
	var list struct {
		Items []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"items"`
	}
	if err := json.Unmarshal(b, &list); err != nil || len(list.Items) != 1 || list.Items[0].Name != "all-minilm" {
		t.Fatalf("cached model: %v %s", err, b)
	}
	code, b = npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components/"+list.Items[0].ID, nil)
	var comp struct {
		Attributes struct {
			Model map[string]any `json:"model"`
		} `json:"attributes"`
	}
	if code != http.StatusOK || json.Unmarshal(b, &comp) != nil {
		t.Fatalf("component: %d %s", code, b)
	}
	if m := comp.Attributes.Model; m["runtime"] != "ollama" || m["format"] != "gguf" || m["architecture"] != "bert" || m["parameters"] != "23M" {
		t.Fatalf("model attribute = %v", m)
	}

	// A second ollama with an empty store: from the cache.
	start := time.Now()
	pull()
	t.Logf("second pull from Hangar's cache: %s", time.Since(start).Round(time.Millisecond))
}

// freePort returns a TCP port free on host.
func freePort(t *testing.T, host string) int {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

// waitPort waits up to 45 s for addr to accept connections.
func waitPort(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never opened: %v", addr, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

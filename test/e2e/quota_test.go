//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Repository quotas (docs/guides/README.md, quota_bytes) with the real npm client: a
// hosted repository with a small quota takes the first package and refuses
// the one that would take it over, naming the quota.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN and npm.
func TestRepositoryQuota(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	npm := requireTool(t, "npm")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	repo := "npm-quota-" + sfx
	if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", map[string]any{"name": repo, "format": "npm", "type": "hosted",
		"config": map[string]any{"hosted": map[string]any{"write_policy": "allow_once", "quota_bytes": 6000}}}); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", repo, code, b)
	}
	u, _ := url.Parse(base)
	home := t.TempDir()
	_ = os.WriteFile(filepath.Join(home, ".npmrc"), []byte("fund=false\nupdate-notifier=false\n//"+u.Host+u.Path+"/repository/"+repo+"/:_authToken="+token+"\n"), 0o600)
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CI=true", "npm_config_userconfig=" + filepath.Join(home, ".npmrc"), "npm_config_cache=" + t.TempDir()}
	publish := func(name string, bytes int) (string, error) {
		pkg := t.TempDir()
		npmE2EWriteJSON(t, filepath.Join(pkg, "package.json"), map[string]any{"name": name, "version": "1.0.0"})
		// Random content does not compress: the tarball is about this big.
		b := make([]byte, bytes)
		_, _ = rand.Read(b)
		_ = os.WriteFile(filepath.Join(pkg, "data.bin"), b, 0o600)
		return npmE2ERun(t, pkg, env, npm, "publish", "--registry", base+"/repository/"+repo+"/")
	}
	if out, err := publish("small-"+sfx, 2000); err != nil {
		t.Fatalf("first package within the quota: %v\n%s", err, out)
	}
	out, err := publish("large-"+sfx, 8000)
	if err == nil {
		t.Fatalf("a package over the quota was published:\n%s", out)
	}
	if !strings.Contains(out, "quota") {
		t.Errorf("npm does not show the quota:\n%s", out)
	}
}

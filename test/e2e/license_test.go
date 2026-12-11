//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// License policies (docs/guides/license-policy.md) with the real npm client:
//
//   - hosted: a package declaring AGPL-3.0 published to a repository that
//     denies AGPL-* is quarantined; npm install of it fails, a MIT package
//     next to it installs.
//   - proxy of registry.npmjs.org with an allow list (MIT): a WTFPL package
//     cached through it is quarantined once checked; a fresh install fails.
//     Removing the policy releases it.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN and npm; the proxy part needs
// registry.npmjs.org.
func TestLicensePolicy(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	npm := requireTool(t, "npm")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	u, _ := url.Parse(base)
	reg := func(repo string) string { return base + "/repository/" + repo + "/" }

	create := func(t *testing.T, body map[string]any) {
		t.Helper()
		if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", body); code != http.StatusCreated {
			t.Fatalf("create %v: %d %s", body["name"], code, b)
		}
	}
	// quarantined polls the version until its quarantine state is want
	// (the check runs as a job shortly after the version arrives).
	quarantined := func(t *testing.T, repo, name, version string, want bool) string {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for {
			code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+url.QueryEscape(repo)+"&name="+url.QueryEscape(name), nil)
			if code != http.StatusOK {
				t.Fatalf("list %s: %d %s", repo, code, b)
			}
			var page struct {
				Items []struct {
					ID      string `json:"id"`
					Version string `json:"version"`
				} `json:"items"`
			}
			_ = json.Unmarshal(b, &page)
			for _, it := range page.Items {
				if it.Version != version {
					continue
				}
				code, d := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components/"+it.ID, nil)
				var c struct {
					Quarantined bool   `json:"quarantined"`
					Reason      string `json:"quarantine_reason"`
				}
				if code == http.StatusOK && json.Unmarshal(d, &c) == nil && c.Quarantined == want {
					return c.Reason
				}
				b = d
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s %s@%s: quarantined never became %v: %s", repo, name, version, want, b)
			}
			time.Sleep(time.Second)
		}
	}
	home := t.TempDir()
	newEnv := func(repos ...string) []string {
		rc := "fund=false\nupdate-notifier=false\naudit=false\n"
		for _, r := range repos {
			rc += "//" + u.Host + u.Path + "/repository/" + r + "/:_authToken=" + token + "\n"
		}
		_ = os.WriteFile(filepath.Join(home, ".npmrc"), []byte(rc), 0o600)
		return []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CI=true",
			"npm_config_userconfig=" + filepath.Join(home, ".npmrc"), "npm_config_cache=" + t.TempDir()}
	}
	install := func(t *testing.T, env []string, repo, spec string) error {
		t.Helper()
		project := t.TempDir()
		npmE2EWriteJSON(t, filepath.Join(project, "package.json"), map[string]any{"name": "consumer", "version": "1.0.0", "private": true})
		_, err := npmE2ERun(t, project, env, npm, "install", spec, "--registry", reg(repo))
		return err
	}

	t.Run("hosted", func(t *testing.T) {
		repo := "npm-licensed-" + sfx
		create(t, map[string]any{"name": repo, "format": "npm", "type": "hosted",
			"config": map[string]any{"license_policy": map[string]any{"deny": []string{"AGPL-*", "SSPL-1.0"}}}})
		env := newEnv(repo)
		for name, lic := range map[string]string{"copyleft": "AGPL-3.0-only", "permissive": "MIT"} {
			pkg := t.TempDir()
			npmE2EWriteJSON(t, filepath.Join(pkg, "package.json"), map[string]any{"name": "@hangar-e2e/" + name + "-" + sfx, "version": "1.0.0", "license": lic})
			_ = os.WriteFile(filepath.Join(pkg, "index.js"), []byte("module.exports = 1;\n"), 0o600)
			npmE2EMust(t, pkg, env, npm, "publish", "--registry", reg(repo))
		}
		if reason := quarantined(t, repo, "copyleft-"+sfx, "1.0.0", true); reason != "License not accepted: AGPL-3.0-only" {
			t.Errorf("quarantine reason = %q", reason)
		}
		quarantined(t, repo, "permissive-"+sfx, "1.0.0", false)
		if err := install(t, env, repo, "@hangar-e2e/copyleft-"+sfx+"@1.0.0"); err == nil {
			t.Error("npm install of the quarantined AGPL package succeeded")
		}
		if err := install(t, env, repo, "@hangar-e2e/permissive-"+sfx+"@1.0.0"); err != nil {
			t.Errorf("npm install of the MIT package: %v", err)
		}
	})

	t.Run("proxy", func(t *testing.T) {
		repo := "npmjs-licensed-" + sfx
		create(t, map[string]any{"name": repo, "format": "npm", "type": "proxy",
			"config": map[string]any{"proxy": map[string]any{"remote_url": "https://registry.npmjs.org"},
				"license_policy": map[string]any{"allow": []string{"MIT", "ISC"}}}})
		env := newEnv(repo)
		// The first fetch fills the cache; the check follows it.
		if err := install(t, env, repo, "left-pad@1.3.0"); err != nil {
			t.Skipf("registry.npmjs.org not reachable: %v", err)
		}
		if reason := quarantined(t, repo, "left-pad", "1.3.0", true); !strings.Contains(reason, "WTFPL") {
			t.Errorf("quarantine reason = %q", reason)
		}
		if err := install(t, env, repo, "left-pad@1.3.0"); err == nil {
			t.Error("npm install of the quarantined WTFPL package succeeded")
		}
		if err := install(t, env, repo, "is-number@7.0.0"); err != nil {
			t.Errorf("npm install of a MIT package: %v", err)
		}
		quarantined(t, repo, "is-number", "7.0.0", false)

		// Removing the policy releases what it quarantined.
		code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/repositories/"+repo, nil)
		if code != http.StatusOK {
			t.Fatalf("get %s: %d %s", repo, code, b)
		}
		var r map[string]any
		_ = json.Unmarshal(b, &r)
		cfg, _ := r["config"].(map[string]any)
		delete(cfg, "license_policy")
		if code, b := npmE2EAPI(t, base, token, http.MethodPut, "/api/v1/repositories/"+repo, r); code != http.StatusOK {
			t.Fatalf("update %s: %d %s", repo, code, b)
		}
		quarantined(t, repo, "left-pad", "1.3.0", false)
		if err := install(t, env, repo, "left-pad@1.3.0"); err != nil {
			t.Errorf("npm install after the release: %v", err)
		}
	})
}

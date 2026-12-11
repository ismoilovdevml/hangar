//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Offline bundles (docs/guides/offline-bundles.md) with the real clients:
// packages npm fetched through a registry.npmjs.org proxy, and an image
// pushed with docker, are exported, imported into new hosted repositories,
// and installed from there with npm and pulled with crane.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_USER/PASSWORD, npm,
// docker, crane and registry.npmjs.org.
func TestBundle(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	u, _ := url.Parse(base)

	// export streams a bundle of a repository; importBundle posts it.
	export := func(t *testing.T, repo string) []byte {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/repositories/"+repo+"/bundle:export", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("export %s: %d %s", repo, resp.StatusCode, b)
		}
		t.Logf("bundle of %s: %s versions, %s blobs, %d bytes", repo, resp.Header.Get("X-Hangar-Bundle-Components"), resp.Header.Get("X-Hangar-Bundle-Blobs"), len(b))
		return b
	}
	importBundle := func(t *testing.T, repo string, b []byte) map[string]any {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/repositories/"+repo+"/bundle:import", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("import into %s: %d %s", repo, resp.StatusCode, out)
		}
		var res map[string]any
		_ = json.Unmarshal(out, &res)
		return res
	}
	create := func(t *testing.T, body map[string]any) {
		t.Helper()
		if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", body); code != http.StatusCreated {
			t.Fatalf("create %v: %d %s", body["name"], code, b)
		}
	}

	t.Run("npm", func(t *testing.T) {
		npm := requireTool(t, "npm")
		mirror, offline := "npmjs-bundle-"+sfx, "npm-offline-"+sfx
		create(t, map[string]any{"name": mirror, "format": "npm", "type": "proxy", "config": map[string]any{"proxy": map[string]any{"remote_url": "https://registry.npmjs.org"}}})
		create(t, map[string]any{"name": offline, "format": "npm", "type": "hosted"})
		home := t.TempDir()
		rc := "fund=false\nupdate-notifier=false\naudit=false\n"
		for _, r := range []string{mirror, offline} {
			rc += "//" + u.Host + u.Path + "/repository/" + r + "/:_authToken=" + token + "\n"
		}
		_ = os.WriteFile(filepath.Join(home, ".npmrc"), []byte(rc), 0o600)
		env := func() []string {
			return []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CI=true",
				"npm_config_userconfig=" + filepath.Join(home, ".npmrc"), "npm_config_cache=" + t.TempDir()}
		}
		install := func(repo string) (string, error) {
			project := t.TempDir()
			npmE2EWriteJSON(t, filepath.Join(project, "package.json"), map[string]any{"name": "consumer", "version": "1.0.0", "private": true})
			out, err := npmE2ERun(t, project, env(), npm, "install", "is-odd@3.0.1", "--registry", base+"/repository/"+repo+"/")
			if err == nil {
				if _, serr := os.Stat(filepath.Join(project, "node_modules", "is-number", "package.json")); serr != nil {
					return out, fmt.Errorf("dependency is-number not installed: %w", serr)
				}
			}
			return out, err
		}
		// Collect on the connected side: is-odd and its dependency is-number.
		if out, err := install(mirror); err != nil {
			t.Skipf("registry.npmjs.org not reachable: %v\n%s", err, out)
		}
		res := importBundle(t, offline, export(t, mirror))
		if res["components"].(float64) < 2 {
			t.Fatalf("import = %v", res)
		}
		if out, err := install(offline); err != nil {
			t.Fatalf("npm install from the imported repository: %v\n%s", err, out)
		}
	})

	t.Run("docker", func(t *testing.T) {
		user, pass := dockerE2ECreds(t)
		docker := requireTool(t, "docker")
		crane := requireTool(t, "crane")
		src, dst := "docker-bundle-"+sfx, "docker-offline-"+sfx
		for _, r := range []string{src, dst} {
			dockerE2ECreateRepo(t, base, user, pass, map[string]any{"name": r, "format": "docker", "type": "hosted"})
		}
		dir := t.TempDir()
		if out, err := dockerE2ERun(t, dir, "", docker, "info"); err != nil {
			unavailable(t, "docker daemon not available: %v\n%s", err, out)
		}
		if out, err := dockerE2ERun(t, dir, pass, docker, "login", u.Host, "-u", user, "--password-stdin"); err != nil {
			t.Fatalf("login: %s", out)
		}
		ctx := filepath.Join(dir, "ctx")
		_ = os.Mkdir(ctx, 0o700)
		_ = os.WriteFile(filepath.Join(ctx, "app.txt"), []byte("offline "+sfx+"\n"), 0o600)
		_ = os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY app.txt /app.txt\n"), 0o600)
		img := u.Host + "/" + src + "/team/app:1.0"
		dockerE2EMust(t, dir, "", docker, "build", "-t", img, ctx)
		dockerE2EMust(t, dir, "", docker, "push", img)
		res := importBundle(t, dst, export(t, src))
		if res["components"].(float64) < 1 {
			t.Fatalf("import = %v", res)
		}
		if out, err := dockerE2ERun(t, dir, pass, crane, "auth", "login", u.Host, "-u", user, "--password-stdin"); err != nil {
			t.Fatalf("crane auth login: %v\n%s", err, out)
		}
		tarball := filepath.Join(dir, "app.tar")
		if out, err := dockerE2ERun(t, dir, "", crane, "pull", "--insecure", u.Host+"/"+dst+"/team/app:1.0", tarball); err != nil {
			t.Fatalf("pull the imported image: %v\n%s", err, out)
		}
		srcDigest, _ := dockerE2ERun(t, dir, "", crane, "digest", "--insecure", img)
		dstDigest, _ := dockerE2ERun(t, dir, "", crane, "digest", "--insecure", u.Host+"/"+dst+"/team/app:1.0")
		if strings.TrimSpace(srcDigest) == "" || strings.TrimSpace(srcDigest) != strings.TrimSpace(dstDigest) {
			t.Fatalf("digest changed: %q -> %q", srcDigest, dstDigest)
		}
	})
}

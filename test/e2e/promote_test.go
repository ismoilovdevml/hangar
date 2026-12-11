//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Artifact promotion (docs/guides/promotion.md): a version published to a
// dev repository is promoted through the REST API to a prod repository and
// installed from there by the real client, without rebuilding it.
//
//   - Docker: an image pushed to docker-dev, signed with cosign (tag-based
//     signature), promoted; docker pull from prod by tag and by digest, and
//     cosign verify against prod (the signature came along).
//   - npm: a package published to npm-dev, promoted; npm view on prod shows
//     it as latest and npm install takes it from prod.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_USER/PASSWORD, docker,
// npm; cosign is optional.
func TestPromote(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])

	componentID := func(t *testing.T, repo, name, version string) string {
		t.Helper()
		code, body := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+url.QueryEscape(repo)+"&name="+url.QueryEscape(name), nil)
		if code != http.StatusOK {
			t.Fatalf("list components of %s: %d %s", repo, code, body)
		}
		var page struct {
			Items []struct {
				ID, Version string
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			if it.Version == version {
				return it.ID
			}
		}
		t.Fatalf("no %s@%s in %s: %s", name, version, repo, body)
		return ""
	}
	promote := func(t *testing.T, id, to string) map[string]any {
		t.Helper()
		code, body := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/components/"+id+":promote", map[string]any{"repository": to, "max_severity": "critical"})
		if code != http.StatusOK {
			t.Fatalf("promote to %s: %d %s", to, code, body)
		}
		var res map[string]any
		_ = json.Unmarshal(body, &res)
		return res
	}

	t.Run("docker", func(t *testing.T) {
		user, pass := dockerE2ECreds(t)
		docker := requireTool(t, "docker")
		u, _ := url.Parse(base)
		host := u.Host
		dev, prod := "docker-dev-"+sfx, "docker-prod-"+sfx
		for _, r := range []string{dev, prod} {
			dockerE2ECreateRepo(t, base, user, pass, map[string]any{"name": r, "format": "docker", "type": "hosted"})
		}
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "app.txt"), []byte("release "+sfx+"\n"), 0o600)
		_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\nCOPY app.txt /app.txt\n"), 0o600)
		if out, err := dockerE2ERun(t, dir, "", docker, "info"); err != nil {
			unavailable(t, "docker daemon not available: %v\n%s", err, out)
		}
		if out, err := dockerE2ERun(t, dir, pass, docker, "login", host, "-u", user, "--password-stdin"); err != nil {
			t.Fatalf("login: %s", out)
		}
		devImg, prodImg := host+"/"+dev+"/team/app:1.0.0", host+"/"+prod+"/team/app:1.0.0"
		dockerE2EMust(t, dir, "", docker, "build", "-t", devImg, ".")
		push := dockerE2EMust(t, dir, "", docker, "push", devImg)
		digest := ""
		if i := strings.Index(push, "digest: "); i >= 0 {
			digest = strings.Fields(push[i+len("digest: "):])[0]
		}
		cosign, cosignErr := exec.LookPath("cosign")
		// The credentials docker login stored (dockerE2ERun uses DOCKER_CONFIG=<dir>/.docker).
		cosignEnv := append(os.Environ(), "COSIGN_PASSWORD=e2e", "COSIGN_YES=true", "DOCKER_CONFIG="+filepath.Join(dir, ".docker"))
		runCosign := func(args ...string) (string, error) {
			cmd := exec.Command(cosign, args...)
			cmd.Dir, cmd.Env = dir, cosignEnv
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
		if cosignErr == nil && digest != "" {
			if out, err := runCosign("generate-key-pair"); err != nil {
				t.Fatalf("cosign generate-key-pair: %v\n%s", err, out)
			}
			ref := host + "/" + dev + "/team/app@" + digest
			if out, err := runCosign("sign", "--key", "cosign.key", "--allow-http-registry", "--tlog-upload=false", ref); err != nil {
				t.Fatalf("cosign sign: %v\n%s", err, out)
			}
		}

		res := promote(t, componentID(t, dev, "app", "1.0.0"), prod)
		t.Logf("promotion: %v", res)
		if res["bytes_copied"].(float64) != 0 {
			t.Errorf("promotion within one blob store copied %v bytes", res["bytes_copied"])
		}
		dockerE2EMust(t, dir, "", docker, "rmi", devImg)
		dockerE2EMust(t, dir, "", docker, "pull", prodImg)
		if digest != "" {
			dockerE2EMust(t, dir, "", docker, "pull", host+"/"+prod+"/team/app@"+digest)
		}
		if cosignErr == nil && digest != "" {
			out, err := runCosign("verify", "--key", "cosign.pub", "--allow-http-registry", "--insecure-ignore-tlog=true", host+"/"+prod+"/team/app@"+digest)
			if err != nil {
				t.Fatalf("cosign verify against prod: %v\n%s", err, out)
			}
		} else {
			t.Log("cosign not installed or no digest: signature promotion not checked")
		}
	})

	t.Run("npm", func(t *testing.T) {
		npm := requireTool(t, "npm")
		dev, prod := "npm-dev-"+sfx, "npm-prod-"+sfx
		for _, r := range []string{dev, prod} {
			if code, body := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", map[string]any{"name": r, "format": "npm", "type": "hosted"}); code != http.StatusCreated {
				t.Fatalf("create %s: %d %s", r, code, body)
			}
		}
		u, _ := url.Parse(base)
		reg := func(repo string) string { return base + "/repository/" + repo + "/" }
		home := t.TempDir()
		rc := "fund=false\nupdate-notifier=false\n"
		for _, r := range []string{dev, prod} {
			rc += "//" + u.Host + u.Path + "/repository/" + r + "/:_authToken=" + token + "\n"
		}
		_ = os.WriteFile(filepath.Join(home, ".npmrc"), []byte(rc), 0o600)
		env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CI=true",
			"npm_config_userconfig=" + filepath.Join(home, ".npmrc"), "npm_config_cache=" + filepath.Join(home, "cache")}
		name := "@hangar-e2e/promoted-" + sfx
		pkg := t.TempDir()
		npmE2EWriteJSON(t, filepath.Join(pkg, "package.json"), map[string]any{"name": name, "version": "2.0.0", "main": "index.js", "license": "MIT"})
		_ = os.WriteFile(filepath.Join(pkg, "index.js"), []byte("module.exports = 'promoted';\n"), 0o600)
		npmE2EMust(t, pkg, env, npm, "publish", "--registry", reg(dev))

		promote(t, componentID(t, dev, "promoted-"+sfx, "2.0.0"), prod)
		if out := npmE2EMust(t, home, env, npm, "view", name, "dist-tags.latest", "--registry", reg(prod)); strings.TrimSpace(out) != "2.0.0" {
			t.Fatalf("latest on prod = %q, want 2.0.0", out)
		}
		project := t.TempDir()
		npmE2EWriteJSON(t, filepath.Join(project, "package.json"), map[string]any{"name": "consumer", "version": "1.0.0", "private": true})
		npmE2EMust(t, project, env, npm, "install", name+"@2.0.0", "--registry", reg(prod))
		b, err := os.ReadFile(filepath.Join(project, "node_modules", "@hangar-e2e", "promoted-"+sfx, "index.js"))
		if err != nil || !strings.Contains(string(b), "promoted") {
			t.Fatalf("installed package: %v %s", err, b)
		}
	})
}

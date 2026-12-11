//go:build e2e

package e2e

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Moving from Nexus (docs/guides/migrate.md) with a real Nexus Repository 3
// and the real hangar and npm clients: repositories created in Nexus and a
// package published there with npm are planned with hangar plan-migration,
// applied with hangar apply, the hosted content copied by the planned import
// task, and the package installed from Hangar with npm.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_HANGAR_BIN, npm and
// HANGAR_E2E_NEXUS_URL with HANGAR_E2E_NEXUS_USER/PASSWORD (an admin of a
// Nexus the Hangar server may reach; sonatype/nexus3:3.76.1 needs no
// setup, Community Edition its EULA accepted).
func TestNexusMigration(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	bin := requireEnv(t, "HANGAR_E2E_HANGAR_BIN")
	nexus := os.Getenv("HANGAR_E2E_NEXUS_URL")
	if nexus == "" {
		t.Skip("no Nexus configured: set HANGAR_E2E_NEXUS_URL, HANGAR_E2E_NEXUS_USER and HANGAR_E2E_NEXUS_PASSWORD (docker run -p 8081:8081 sonatype/nexus3:3.76.1)")
	}
	nuser, npass := requireEnvs(t, "HANGAR_E2E_NEXUS_USER", "HANGAR_E2E_NEXUS_PASSWORD")
	npm := requireTool(t, "npm")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])

	nexusDo := func(method, path string, body any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, nexus+path, bytes.NewReader(b))
		req.SetBasicAuth(nuser, npass)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("nexus %s %s: %d", method, path, resp.StatusCode)
		}
	}
	// Nexus Community Edition (3.77 and later) refuses writes until its EULA
	// is accepted; that is the operator's decision, not the test's.
	if req, _ := http.NewRequest(http.MethodGet, nexus+"/service/rest/v1/system/eula", nil); req != nil {
		req.SetBasicAuth(nuser, npass)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			var eula struct {
				Accepted bool `json:"accepted"`
			}
			if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&eula) == nil && !eula.Accepted {
				_ = resp.Body.Close()
				t.Fatalf("the Nexus at %s has not accepted its EULA (Community Edition): accept it in the onboarding wizard or use Nexus OSS 3.76", nexus)
			}
			_ = resp.Body.Close()
		}
	}
	hosted, proxy, group := "NPM_Internal_"+sfx, "npmjs-"+sfx, "npm-all-"+sfx
	storage := map[string]any{"blobStoreName": "default", "strictContentTypeValidation": true, "writePolicy": "allow_once"}
	nexusDo(http.MethodPost, "/service/rest/v1/repositories/npm/hosted", map[string]any{"name": hosted, "online": true, "storage": storage})
	nexusDo(http.MethodPost, "/service/rest/v1/repositories/npm/proxy", map[string]any{"name": proxy, "online": true,
		"storage":       map[string]any{"blobStoreName": "default", "strictContentTypeValidation": true},
		"proxy":         map[string]any{"remoteUrl": "https://registry.npmjs.org", "contentMaxAge": 1440, "metadataMaxAge": 60},
		"negativeCache": map[string]any{"enabled": true, "timeToLive": 1440}, "httpClient": map[string]any{"blocked": false, "autoBlock": true}})
	nexusDo(http.MethodPost, "/service/rest/v1/repositories/npm/group", map[string]any{"name": group, "online": true,
		"storage": map[string]any{"blobStoreName": "default", "strictContentTypeValidation": true},
		"group":   map[string]any{"memberNames": []string{hosted, proxy}}})

	// Publish to Nexus with npm.
	nu, _ := url.Parse(nexus)
	home := t.TempDir()
	auth := base64.StdEncoding.EncodeToString([]byte(nuser + ":" + npass))
	rc := "fund=false\nupdate-notifier=false\naudit=false\n//" + nu.Host + "/repository/" + hosted + "/:_auth=" + auth + "\n"
	hu, _ := url.Parse(base)
	newName := hangarName(hosted)
	rc += "//" + hu.Host + hu.Path + "/repository/" + newName + "/:_authToken=" + token + "\n"
	_ = os.WriteFile(filepath.Join(home, ".npmrc"), []byte(rc), 0o600)
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CI=true", "npm_config_userconfig=" + filepath.Join(home, ".npmrc"), "npm_config_cache=" + t.TempDir()}
	pkgName := "moved-" + sfx
	pkg := t.TempDir()
	npmE2EWriteJSON(t, filepath.Join(pkg, "package.json"), map[string]any{"name": pkgName, "version": "1.0.0", "main": "index.js"})
	_ = os.WriteFile(filepath.Join(pkg, "index.js"), []byte("module.exports = 'moved';\n"), 0o600)
	npmE2EMust(t, pkg, env, npm, "publish", "--registry", nexus+"/repository/"+hosted+"/")

	// Plan, apply.
	out := filepath.Join(t.TempDir(), "plan")
	cmd := exec.Command(bin, "plan-migration", "--from", "nexus", "--url", nexus, "--username", nuser, "--password-stdin", "-o", out)
	cmd.Stdin = strings.NewReader(npass)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plan-migration: %v\n%s", err, b)
	}
	t.Logf("plan-migration: %s", b)
	plan, _ := os.ReadFile(filepath.Join(out, "repositories.yaml"))
	for _, want := range []string{"name: " + newName, "name: " + proxy, "name: " + group, "remote_url: https://registry.npmjs.org", "write_policy: allow_once"} {
		if !strings.Contains(string(plan), want) {
			t.Fatalf("repositories.yaml lacks %q:\n%s", want, plan)
		}
	}
	apply := exec.Command(bin, "apply", "-f", filepath.Join(out, "repositories.yaml"), "--apply-set", "nexus-"+sfx)
	apply.Env = append(os.Environ(), "HANGAR_TOKEN="+token, "HANGAR_URL="+base)
	if b, err := apply.CombinedOutput(); err != nil {
		var ee *exec.ExitError
		_ = errors.As(err, &ee)
		t.Fatalf("apply: %v\n%s", err, b)
	}

	// The planned import task, with the credentials filled in.
	var tasks []map[string]any
	tb, _ := os.ReadFile(filepath.Join(out, "import-tasks.json"))
	if err := json.Unmarshal(tb, &tasks); err != nil {
		t.Fatal(err)
	}
	var task map[string]any
	for _, tk := range tasks {
		if tk["config"].(map[string]any)["repository"] == newName {
			task = tk
		}
	}
	if task == nil {
		t.Fatalf("no import task for %s: %s", newName, tb)
	}
	src := task["config"].(map[string]any)["source"].(map[string]any)
	src["username"], src["password"] = nuser, npass
	code, body := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/tasks", task)
	if code != http.StatusCreated {
		t.Fatalf("create the import task: %d %s", code, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &created)
	code, body = npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/tasks/"+created.ID+"/run", nil)
	if code >= 300 {
		t.Fatalf("run the import task: %d %s", code, body)
	}
	var run struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &run)
	deadline := time.Now().Add(3 * time.Minute)
	for {
		code, body = npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/tasks/"+created.ID+"/runs/"+run.ID, nil)
		var r struct {
			Status, Message string
		}
		_ = json.Unmarshal(body, &r)
		if r.Status == "succeeded" {
			break
		}
		if r.Status == "failed" || r.Status == "cancelled" || time.Now().After(deadline) {
			t.Fatalf("import run: %d %s", code, body)
		}
		time.Sleep(2 * time.Second)
	}

	// Installed from Hangar.
	project := t.TempDir()
	npmE2EWriteJSON(t, filepath.Join(project, "package.json"), map[string]any{"name": "consumer", "version": "1.0.0", "private": true})
	npmE2EMust(t, project, env, npm, "install", pkgName+"@1.0.0", "--registry", base+"/repository/"+newName+"/")
	if got, err := os.ReadFile(filepath.Join(project, "node_modules", pkgName, "index.js")); err != nil || !strings.Contains(string(got), "moved") {
		t.Fatalf("installed package: %v %s", err, got)
	}
}

// hangarName mirrors internal/migrate's renaming for the test's names.
func hangarName(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

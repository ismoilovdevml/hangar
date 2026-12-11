//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Config-as-Code for CI OIDC trust policies (docs/guides/config-as-code.md)
// with the real hangar binary: hangar apply creates a TrustPolicy document,
// diff reports no change and then the edit, apply updates it, and pruning
// its apply set deletes it.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN (with system:* to create the
// service account and policy) and HANGAR_E2E_HANGAR_BIN, the hangar binary.
func TestApplyTrustPolicy(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	bin := requireEnv(t, "HANGAR_E2E_HANGAR_BIN")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	sa, policy := "ci-deployer-"+sfx, "github-"+sfx
	if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/users", map[string]any{"username": sa, "kind": "service_account"}); code != http.StatusCreated {
		t.Fatalf("create service account: %d %s", code, b)
	}
	dir := t.TempDir()
	write := func(ttl int) {
		doc := `apiVersion: hangar/v1
kind: TrustPolicy
metadata:
  name: ` + policy + `
spec:
  description: Deploys from the main branch of acme/app
  issuer: https://token.actions.githubusercontent.com
  conditions:
    - claim: repository
      values: [acme/app]
    - claim: ref
      values: [refs/heads/main]
  service_account: ` + sa + `
  scopes: ["repo:*:read"]
  max_ttl_seconds: ` + itoa(ttl) + `
`
		if err := os.WriteFile(filepath.Join(dir, "trust.yaml"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (string, int) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "HANGAR_TOKEN="+token, "HANGAR_URL="+base)
		out, err := cmd.CombinedOutput()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%s: %v", strings.Join(args, " "), err)
		}
		return string(out), code
	}
	live := func() map[string]any {
		code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/trust-policies/"+policy, nil)
		if code != http.StatusOK {
			return nil
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m
	}

	write(900)
	if out, code := run("apply", "-f", dir, "--apply-set", "ci-"+sfx); code != 0 {
		t.Fatalf("apply: exit %d\n%s", code, out)
	}
	p := live()
	if p == nil || p["service_account"] != sa || p["max_ttl_seconds"].(float64) != 900 {
		t.Fatalf("policy after apply = %v", p)
	}
	if out, code := run("diff", "-f", dir, "--apply-set", "ci-"+sfx); code != 0 {
		t.Fatalf("diff right after apply: exit %d\n%s", code, out)
	}
	write(600)
	out, code := run("diff", "-f", dir, "--apply-set", "ci-"+sfx)
	if code != 2 || !strings.Contains(out, "max_ttl_seconds") {
		t.Fatalf("diff of an edit: exit %d\n%s", code, out)
	}
	if out, code := run("apply", "-f", dir, "--apply-set", "ci-"+sfx); code != 0 {
		t.Fatalf("apply of the edit: exit %d\n%s", code, out)
	}
	if p := live(); p == nil || p["max_ttl_seconds"].(float64) != 600 {
		t.Fatalf("policy after the edit = %v", p)
	}
	// Exported, it comes back as a TrustPolicy document.
	if out, code := run("export", "--kind", "TrustPolicy"); code != 0 || !strings.Contains(out, "name: "+policy) {
		t.Fatalf("export: exit %d\n%s", code, out)
	}
	// Removed from the files and pruned: deleted. (apply refuses an empty
	// set of files, so a role stays in the set.)
	if err := os.Remove(filepath.Join(dir, "trust.yaml")); err != nil {
		t.Fatal(err)
	}
	role := "apiVersion: hangar/v1\nkind: Role\nmetadata:\n  name: readers-" + sfx + "\nspec:\n  privileges: [\"repo:*:read\"]\n"
	_ = os.WriteFile(filepath.Join(dir, "role.yaml"), []byte(role), 0o600)
	if out, code := run("apply", "-f", dir, "--apply-set", "ci-"+sfx, "--prune"); code != 0 {
		t.Fatalf("apply --prune: exit %d\n%s", code, out)
	}
	if p := live(); p != nil {
		t.Fatalf("pruned policy still there: %v", p)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Config-as-Code for webhooks with the real hangar binary: the webhook is
// created with its write-only URL from the environment, an edit of its
// events is applied by id, export writes the URL as a reference, and prune
// deletes it.
func TestApplyWebhook(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	bin := requireEnv(t, "HANGAR_E2E_HANGAR_BIN")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	name, set := "deploys-"+sfx, "hooks-"+sfx
	dir := t.TempDir()
	write := func(events string) {
		doc := `apiVersion: hangar/v1
kind: Webhook
metadata:
  name: ` + name + `
spec:
  url: {valueFrom: {env: HOOK_URL}}
  events: [` + events + `]
  repositories: ["npm-*"]
  format: generic
`
		if err := os.WriteFile(filepath.Join(dir, "hook.yaml"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (string, int) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "HANGAR_TOKEN="+token, "HANGAR_URL="+base, "HOOK_URL=http://127.0.0.1:9/hooks/"+sfx)
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return string(out), ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%s: %v", strings.Join(args, " "), err)
		}
		return string(out), 0
	}
	find := func() map[string]any {
		code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/webhooks", nil)
		if code != http.StatusOK {
			t.Fatalf("list webhooks: %d %s", code, b)
		}
		var page struct {
			Items []map[string]any `json:"items"`
		}
		_ = json.Unmarshal(b, &page)
		for _, h := range page.Items {
			if h["name"] == name {
				return h
			}
		}
		return nil
	}

	write("component.published")
	if out, code := run("apply", "-f", dir, "--apply-set", set); code != 0 {
		t.Fatalf("apply: exit %d\n%s", code, out)
	}
	h := find()
	if h == nil || h["url"] != "http://127.0.0.1:9/***" {
		t.Fatalf("webhook after apply = %v", h)
	}
	id := h["id"]
	if out, code := run("diff", "-f", dir, "--apply-set", set); code != 0 {
		t.Fatalf("diff right after apply: exit %d\n%s", code, out)
	}
	write("component.published, component.quarantined")
	if out, code := run("apply", "-f", dir, "--apply-set", set); code != 0 {
		t.Fatalf("apply of the edit: exit %d\n%s", code, out)
	}
	if h := find(); h == nil || h["id"] != id || len(h["events"].([]any)) != 2 {
		t.Fatalf("webhook after the edit = %v", h)
	}
	if out, code := run("export", "--kind", "Webhook"); code != 0 || !strings.Contains(out, "name: "+name) || !strings.Contains(out, "valueFrom") {
		t.Fatalf("export: exit %d\n%s", code, out)
	}
	if err := os.Remove(filepath.Join(dir, "hook.yaml")); err != nil {
		t.Fatal(err)
	}
	role := "apiVersion: hangar/v1\nkind: Role\nmetadata:\n  name: hook-readers-" + sfx + "\nspec:\n  privileges: [\"repo:*:read\"]\n"
	_ = os.WriteFile(filepath.Join(dir, "role.yaml"), []byte(role), 0o600)
	if out, code := run("apply", "-f", dir, "--apply-set", set, "--prune"); code != 0 {
		t.Fatalf("apply --prune: exit %d\n%s", code, out)
	}
	if h := find(); h != nil {
		t.Fatalf("pruned webhook still there: %v", h)
	}
}

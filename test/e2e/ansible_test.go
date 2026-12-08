//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Ansible acceptance (docs/FORMATS.md, "Ansible"): ansible-galaxy collection
// publish into a private hosted repository, the refusal of a second publish
// of the same version, ansible-galaxy collection install through a group of
// that hosted repository and a galaxy.ansible.com proxy (the collection
// depends on ansible.posix, which only the proxy has), and the refusal
// without a token.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN (a token allowed to create
// repositories), ansible-galaxy and internet access for the proxy;
// HANGAR_E2E_BLOB_STORE defaults to "default".
func TestAnsible(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	bin := requireTool(t, "ansible-galaxy")
	store := os.Getenv("HANGAR_E2E_BLOB_STORE")
	if store == "" {
		store = "default"
	}
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	suffix := hex.EncodeToString(rb[:])
	hosted, proxy, group := "ansible-e2e-hosted-"+suffix, "ansible-e2e-proxy-"+suffix, "ansible-e2e-group-"+suffix
	namespace, name := "hangar_e2e", "tiny_"+suffix

	cargoCreateRepo(t, base, token, map[string]any{"name": hosted, "format": "ansible", "type": "hosted", "blob_store": store,
		"config": map[string]any{"hosted": map[string]any{"write_policy": "allow_once"}}})
	cargoCreateRepo(t, base, token, map[string]any{"name": proxy, "format": "ansible", "type": "proxy", "blob_store": store,
		"config": map[string]any{"proxy": map[string]any{"remote_url": "https://galaxy.ansible.com/api/", "metadata_ttl": "1h"}}})
	cargoCreateRepo(t, base, token, map[string]any{"name": group, "format": "ansible", "type": "group",
		"config": map[string]any{"group": map[string]any{"members": []string{hosted, proxy}, "write_member": hosted}}})

	// ansible-galaxy reads its servers from ANSIBLE_GALAXY_SERVER_*; HOME and
	// the cache directory are per test so nothing leaks between runs.
	env := func(withToken bool) []string {
		home := t.TempDir()
		e := append(os.Environ(),
			"HOME="+home,
			"ANSIBLE_CONFIG="+filepath.Join(home, "none.cfg"),
			"ANSIBLE_GALAXY_CACHE_DIR="+filepath.Join(home, "cache"),
			"ANSIBLE_GALAXY_SERVER_LIST=hosted,group",
			"ANSIBLE_GALAXY_SERVER_HOSTED_URL="+base+"/repository/"+hosted+"/",
			"ANSIBLE_GALAXY_SERVER_GROUP_URL="+base+"/repository/"+group+"/",
			"ANSIBLE_NOCOLOR=1",
		)
		if withToken {
			e = append(e, "ANSIBLE_GALAXY_SERVER_HOSTED_TOKEN="+token, "ANSIBLE_GALAXY_SERVER_GROUP_TOKEN="+token)
		}
		return e
	}
	authed := env(true)
	run := func(e []string, args ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = e
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(authed, args...)
		if err != nil {
			t.Fatalf("ansible-galaxy %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}

	// A collection built by the real tooling, depending on a public one.
	src := t.TempDir()
	must("collection", "init", namespace+"."+name, "--init-path", src)
	dir := filepath.Join(src, namespace, name)
	galaxyYML := filepath.Join(dir, "galaxy.yml")
	b, err := os.ReadFile(galaxyYML)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\ndependencies: {}") {
		t.Fatalf("galaxy.yml from collection init has no empty dependencies line:\n%s", b)
	}
	b = []byte(strings.Replace(string(b), "\ndependencies: {}", "\ndependencies:\n  ansible.posix: '>=1.5.0'", 1))
	if err := os.WriteFile(galaxyYML, b, 0o600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	must("collection", "build", dir, "--output-path", out)
	tarball := filepath.Join(out, namespace+"-"+name+"-1.0.0.tar.gz")
	if _, err := os.Stat(tarball); err != nil {
		t.Fatalf("collection build: %v", err)
	}

	if o := must("collection", "publish", tarball, "--server", "hosted"); !strings.Contains(o, "successfully published") {
		t.Errorf("publish:\n%s", o)
	}
	if o, err := run(authed, "collection", "publish", tarball, "--server", "hosted"); err == nil {
		t.Errorf("second publish of 1.0.0 succeeded:\n%s", o)
	}

	inst := t.TempDir()
	must("collection", "install", namespace+"."+name, "--server", "group", "-p", inst)
	for _, p := range []string{
		filepath.Join(inst, "ansible_collections", namespace, name, "MANIFEST.json"),
		filepath.Join(inst, "ansible_collections", "ansible", "posix", "MANIFEST.json"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("not installed: %v", err)
		}
	}

	// The dependency came through the proxy and is now in its cache.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/repository/"+proxy+"/v3/collections/ansible/posix/", nil)
	req.Header.Set("Authorization", "Token "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("proxy collection summary = %d", resp.StatusCode)
	}

	if o, err := run(env(false), "collection", "install", namespace+"."+name, "--server", "group", "-p", t.TempDir()); err == nil {
		t.Errorf("installed without a token:\n%s", o)
	}
}

//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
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

// Composer (docs/guides/composer.md) with the real composer client: a
// package uploaded to a hosted repository through a group, and psr/log and
// symfony/console (with its dependencies) from Packagist through a proxy
// member of the group, installed by composer install; a second install with
// empty caches gets them all from Hangar.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_USER, composer (with
// php) and repo.packagist.org.
func TestComposer(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	user := requireEnv(t, "HANGAR_E2E_USER")
	composer := requireTool(t, "composer")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	hosted, proxy, group := "php-hosted-"+sfx, "packagist-"+sfx, "php-"+sfx
	for _, body := range []map[string]any{
		{"name": hosted, "format": "composer", "type": "hosted"},
		{"name": proxy, "format": "composer", "type": "proxy", "config": map[string]any{"proxy": map[string]any{"remote_url": "https://repo.packagist.org"}}},
		{"name": group, "format": "composer", "type": "group", "config": map[string]any{"group": map[string]any{"members": []string{hosted, proxy}, "write_member": hosted}}},
	} {
		if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", body); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", body["name"], code, b)
		}
	}

	// Upload acme/widget-<sfx> 1.0.0 through the group, as Nexus users do with curl.
	pkg := "acme/widget-" + sfx
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for name, body := range map[string]string{
		"widget/composer.json":  `{"name":"` + pkg + `","type":"library","license":"MIT","require":{"psr/log":"^3.0"},"autoload":{"psr-4":{"Acme\\Widget\\":"src/"}}}`,
		"widget/src/Widget.php": "<?php\nnamespace Acme\\Widget;\nfinal class Widget { public const NAME = 'widget-" + sfx + "'; }\n",
	} {
		f, _ := zw.Create(name)
		_, _ = f.Write([]byte(body))
	}
	_ = zw.Close()
	req, _ := http.NewRequest(http.MethodPut, base+"/repository/"+group+"/packages/upload/"+pkg+"/1.0.0", bytes.NewReader(zb.Bytes()))
	req.SetBasicAuth(user, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d", resp.StatusCode)
	}

	u, _ := url.Parse(base)
	install := func() string {
		t.Helper()
		dir := t.TempDir()
		project := map[string]any{
			"name": "acme/app", "type": "project", "minimum-stability": "stable",
			"require": map[string]any{pkg: "^1.0", "psr/log": "^3.0", "symfony/console": "^7.0"},
			"repositories": []any{
				map[string]any{"type": "composer", "url": base + "/repository/" + group},
				map[string]any{"packagist.org": false},
			},
			"config": map[string]any{"secure-http": u.Scheme == "https"},
		}
		npmE2EWriteJSON(t, filepath.Join(dir, "composer.json"), project)
		home := t.TempDir()
		auth, _ := json.Marshal(map[string]any{"http-basic": map[string]any{u.Host: map[string]string{"username": user, "password": token}}})
		if err := os.WriteFile(filepath.Join(home, "auth.json"), auth, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(composer, "install", "--no-interaction", "--no-progress", "--prefer-dist")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "COMPOSER_HOME="+home, "COMPOSER_CACHE_DIR="+t.TempDir(), "COMPOSER_NO_INTERACTION=1", "COMPOSER_ALLOW_SUPERUSER=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			if strings.Contains(string(out), "packagist.org") && strings.Contains(string(out), "502") {
				t.Skipf("repo.packagist.org not reachable: %s", out)
			}
			t.Fatalf("composer install: %v\n%s", err, out)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "vendor", pkg, "src", "Widget.php")); err != nil || !strings.Contains(string(b), "widget-"+sfx) {
			t.Fatalf("installed widget: %v\n%s", err, out)
		}
		for _, f := range []string{"psr/log/src/LoggerInterface.php", "symfony/console/Application.php", "symfony/string/UnicodeString.php"} {
			if _, err := os.Stat(filepath.Join(dir, "vendor", f)); err != nil {
				t.Fatalf("installed %s: %v\n%s", f, err, out)
			}
		}
		lock, _ := os.ReadFile(filepath.Join(dir, "composer.lock"))
		if strings.Contains(string(lock), "github.com") && !strings.Contains(string(lock), "/repository/"+group+"/dists/") {
			t.Fatalf("composer.lock does not point at Hangar:\n%s", lock)
		}
		return string(out)
	}
	t.Log(install())
	// Empty caches: both packages from Hangar (psr/log from the proxy's cache).
	install()
	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+proxy, nil)
	if code != http.StatusOK || !strings.Contains(string(b), `"log"`) {
		t.Fatalf("cached psr/log: %d %s", code, b)
	}
}

//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// RubyGems (docs/guides/rubygems.md) with the real gem and bundle clients:
// a gem pushed through a group with gem push, then bundle install of it and
// of rack (from rubygems.org through a proxy member of the group), gem
// install of the pushed gem, and gem yank.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_USER, gem and bundle
// (RubyGems 4) and rubygems.org.
func TestRubyGems(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	user := requireEnv(t, "HANGAR_E2E_USER")
	gem := requireTool(t, "gem")
	bundle := requireTool(t, "bundle")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	hosted, proxy, group := "gems-hosted-"+sfx, "rubygems-org-"+sfx, "gems-"+sfx
	for _, body := range []map[string]any{
		{"name": hosted, "format": "rubygems", "type": "hosted"},
		{"name": proxy, "format": "rubygems", "type": "proxy", "config": map[string]any{"proxy": map[string]any{"remote_url": "https://rubygems.org"}}},
		{"name": group, "format": "rubygems", "type": "group", "config": map[string]any{"group": map[string]any{"members": []string{hosted, proxy}, "write_member": hosted}}},
	} {
		if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", body); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", body["name"], code, b)
		}
	}
	groupURL := base + "/repository/" + group
	home := t.TempDir()
	env := append(os.Environ(), "HOME="+home, "GEM_HOME="+filepath.Join(home, "gems"), "GEM_SPEC_CACHE="+filepath.Join(home, "specs"),
		"BUNDLE_APP_CONFIG="+filepath.Join(home, "bundle"), "BUNDLE_USER_HOME="+filepath.Join(home, "bundle-home"), "GEM_HOST_API_KEY="+token)
	run := func(dir, name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", filepath.Base(name), strings.Join(args, " "), err, out)
		}
		return string(out)
	}

	// Build widget-<sfx> 1.0.0, which needs rack, and push it through the group.
	name := "widget-" + sfx
	src := t.TempDir()
	_ = os.MkdirAll(filepath.Join(src, "lib"), 0o750)
	_ = os.WriteFile(filepath.Join(src, "lib", "widget.rb"), []byte("module Widget\n  NAME = \""+name+"\"\nend\n"), 0o600)
	spec := `Gem::Specification.new do |s|
  s.name = "` + name + `"
  s.version = "1.0.0"
  s.summary = "A widget"
  s.authors = ["Acme"]
  s.license = "MIT"
  s.files = ["lib/widget.rb"]
  s.add_dependency "rack", ">= 3.0", "< 4"
end
`
	_ = os.WriteFile(filepath.Join(src, name+".gemspec"), []byte(spec), 0o600)
	run(src, gem, "build", name+".gemspec")
	if out := run(src, gem, "push", "--host", groupURL, name+"-1.0.0.gem"); !strings.Contains(out, "Successfully registered gem") {
		t.Fatalf("gem push:\n%s", out)
	}

	// bundle install: the pushed gem from the hosted member, rack from rubygems.org.
	u, _ := url.Parse(groupURL + "/")
	app := t.TempDir()
	_ = os.WriteFile(filepath.Join(app, "Gemfile"), []byte("source \""+u.String()+"\"\ngem \""+name+"\", \"1.0.0\"\n"), 0o600)
	run(app, bundle, "config", "set", "--local", u.String(), user+":"+token)
	run(app, bundle, "config", "set", "--local", "path", "vendor/bundle")
	out := run(app, bundle, "install")
	t.Log(out)
	lock, _ := os.ReadFile(filepath.Join(app, "Gemfile.lock"))
	if !strings.Contains(string(lock), name+" (1.0.0)") || !strings.Contains(string(lock), "rack (3.") {
		t.Fatalf("Gemfile.lock:\n%s", lock)
	}
	if !strings.Contains(string(lock), "/repository/"+group+"/") {
		t.Fatalf("Gemfile.lock does not name Hangar:\n%s", lock)
	}

	// gem install from the group, credentials in the source URL.
	auth := *u
	auth.User = url.UserPassword(user, token)
	run(t.TempDir(), gem, "install", name, "-v", "1.0.0", "--clear-sources", "--source", auth.String(), "--no-document")
	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+proxy, nil)
	if code != http.StatusOK || !strings.Contains(string(b), `"rack"`) {
		t.Fatalf("cached rack: %d %s", code, b)
	}

	// gem yank removes the version.
	run(src, gem, "yank", name, "-v", "1.0.0", "--host", groupURL)
	code, b = npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+hosted, nil)
	if code != http.StatusOK || strings.Contains(string(b), name) {
		t.Fatalf("after yank: %d %s", code, b)
	}
}

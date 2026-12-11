//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// Docker proxy mirrors (docs/guides/docker.md): a proxy whose remote cannot
// be reached pulls through its mirror, mirror.gcr.io, with crane.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_USER/PASSWORD, crane, mirror.gcr.io, and
// a server that allows 127.0.0.0/8 as a remote (http.allow_private_networks),
// or the refused remote fails before it is dialled; both count as down.
func TestDockerProxyMirror(t *testing.T) {
	base := baseURL(t)
	user, pass := dockerE2ECreds(t)
	crane := requireTool(t, "crane")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	repo := "hub-mirrored-" + hex.EncodeToString(rb[:])
	dockerE2ECreateRepo(t, base, user, pass, map[string]any{"name": repo, "format": "docker", "type": "proxy",
		"config": map[string]any{"proxy": map[string]any{"remote_url": "http://127.0.0.1:9"},
			"format": map[string]any{"mirrors": []string{"https://mirror.gcr.io"}}}})
	u, _ := url.Parse(base)
	dir := t.TempDir()
	if out, err := dockerE2ERun(t, dir, pass, crane, "auth", "login", u.Host, "-u", user, "--password-stdin"); err != nil {
		t.Fatalf("crane auth login: %v\n%s", err, out)
	}
	ref := u.Host + "/" + repo + "/library/busybox:1.36"
	out, err := dockerE2ERun(t, dir, "", crane, "pull", "--insecure", ref, filepath.Join(dir, "busybox.tar"))
	if err != nil {
		if strings.Contains(out, "mirror.gcr.io") {
			t.Skipf("mirror.gcr.io not reachable: %s", out)
		}
		t.Fatalf("pull through the mirror: %v\n%s", err, out)
	}
	// Cached now: a second pull is served without any remote.
	if out, err := dockerE2ERun(t, dir, "", crane, "digest", "--insecure", ref); err != nil || !strings.HasPrefix(strings.TrimSpace(out), "sha256:") {
		t.Fatalf("digest of the cached image: %v %s", err, out)
	}
}

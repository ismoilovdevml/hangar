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
	"time"
)

// Signature policies (docs/guides/signature-policy.md) with the real docker,
// crane and cosign clients: a repository that enforces a signature policy
// with a cosign public key refuses pulls with read-only credentials of an
// image until cosign sign --key has signed it; an image signed with another
// key stays refused. Accounts that may write (the publisher signing) are
// not held to the policy.
//
// Pulls are checked with crane, which keeps no local content: docker built
// the images, so its image store would resolve the tag with a HEAD request
// and never ask for the manifest.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_USER/PASSWORD, docker,
// crane and cosign.
func TestSignaturePolicy(t *testing.T) {
	base := baseURL(t)
	user, pass := dockerE2ECreds(t)
	docker := requireTool(t, "docker")
	cosign := requireTool(t, "cosign")
	crane := requireTool(t, "crane")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	u, _ := url.Parse(base)
	host := u.Host

	dir := t.TempDir()
	if out, err := dockerE2ERun(t, dir, "", docker, "info"); err != nil {
		unavailable(t, "docker daemon not available: %v\n%s", err, out)
	}
	cosignIn := func(wd string, args ...string) (string, error) {
		cmd := exec.Command(cosign, args...)
		cmd.Dir = wd
		cmd.Env = append(os.Environ(), "COSIGN_PASSWORD=e2e", "COSIGN_YES=true", "DOCKER_CONFIG="+filepath.Join(dir, ".docker"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	otherDir := filepath.Join(dir, "other")
	_ = os.Mkdir(otherDir, 0o700)
	for _, wd := range []string{dir, otherDir} {
		if out, err := cosignIn(wd, "generate-key-pair"); err != nil {
			t.Fatalf("cosign generate-key-pair: %v\n%s", err, out)
		}
	}
	pub, err := os.ReadFile(filepath.Join(dir, "cosign.pub"))
	if err != nil {
		t.Fatal(err)
	}
	repo := "docker-signed-" + sfx
	dockerE2ECreateRepo(t, base, user, pass, map[string]any{"name": repo, "format": "docker", "type": "hosted",
		"config": map[string]any{"format": map[string]any{"signature_policy": map[string]any{"enforce": true, "keys": []string{string(pub)}}}}})
	if out, err := dockerE2ERun(t, dir, pass, docker, "login", host, "-u", user, "--password-stdin"); err != nil {
		t.Fatalf("login: %s", out)
	}

	push := func(name string) (string, string) {
		t.Helper()
		ctx := filepath.Join(dir, name)
		_ = os.Mkdir(ctx, 0o700)
		_ = os.WriteFile(filepath.Join(ctx, "app.txt"), []byte(name+" "+sfx+"\n"), 0o600)
		_ = os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY app.txt /app.txt\n"), 0o600)
		img := host + "/" + repo + "/team/" + name + ":1.0.0"
		// Run from dir: dockerE2ERun keeps docker's config (the login) in <dir>/.docker.
		dockerE2EMust(t, dir, "", docker, "build", "-t", img, ctx)
		out := dockerE2EMust(t, dir, "", docker, "push", img)
		i := strings.Index(out, "digest: ")
		if i < 0 {
			t.Fatalf("no digest in docker push output:\n%s", out)
		}
		digest := strings.Fields(out[i+len("digest: "):])[0]
		dockerE2EMust(t, dir, "", docker, "rmi", img)
		return img, host + "/" + repo + "/team/" + name + "@" + digest
	}

	// A read-only token, as a deployment would use, in crane's own config.
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	code, body := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/tokens", map[string]any{
		"name": "pull-" + sfx, "scopes": []string{"repo:" + repo + ":read"},
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create read-only token: %d %s", code, body)
	}
	var tok struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(body, &tok)
	readerDir := t.TempDir()
	if out, err := dockerE2ERun(t, readerDir, tok.Secret, crane, "auth", "login", host, "-u", user, "--password-stdin"); err != nil {
		t.Fatalf("crane auth login: %v\n%s", err, out)
	}
	pull := func(ref string) (string, error) {
		return dockerE2ERun(t, readerDir, "", crane, "pull", "--insecure", ref, filepath.Join(t.TempDir(), "image.tar"))
	}
	img, ref := push("app")
	out, err := pull(img)
	if err == nil {
		t.Fatalf("pull of an unsigned image succeeded:\n%s", out)
	}
	if !strings.Contains(out, "signature") {
		t.Errorf("refusal does not name the signature policy:\n%s", out)
	}
	if out, err := cosignIn(dir, "sign", "--key", "cosign.key", "--allow-http-registry", "--tlog-upload=false", ref); err != nil {
		t.Fatalf("cosign sign: %v\n%s", err, out)
	}
	for _, r := range []string{img, ref} {
		if out, err := pull(r); err != nil {
			t.Errorf("pull of the signed image %s: %v\n%s", r, err, out)
		}
	}
	dockerE2EMust(t, dir, "", docker, "pull", img)
	if out, err := cosignIn(dir, "verify", "--key", "cosign.pub", "--allow-http-registry", "--insecure-ignore-tlog=true", ref); err != nil {
		t.Errorf("cosign verify: %v\n%s", err, out)
	}

	foreignImg, foreignRef := push("foreign")
	if out, err := cosignIn(otherDir, "sign", "--key", "cosign.key", "--allow-http-registry", "--tlog-upload=false", foreignRef); err != nil {
		t.Fatalf("cosign sign with the other key: %v\n%s", err, out)
	}
	if out, err := pull(foreignImg); err == nil {
		t.Errorf("pull of an image signed with an unlisted key succeeded:\n%s", out)
	}
}

//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Alpine (docs/guides/apk.md) with the real client, apk-tools in an Alpine
// container whose own repositories are replaced: abuild and curl installed
// through a proxy of Alpine's CDN (indexes verified with the image's
// Alpine keys), a package built with abuild and uploaded to a hosted
// repository with curl, then installed with apk add from the hosted
// repository's index, signed with Hangar's key installed into
// /etc/apk/keys. The proxy keeps what it served.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, docker, the image
// HANGAR_E2E_APK_IMAGE (default alpine:3.25) and cdn.alpinelinux.org.
func TestAPK(t *testing.T) {
	e := newLinuxE2E(t)
	image := envOr("HANGAR_E2E_APK_IMAGE", "alpine:3.25")
	branch := envOr("HANGAR_E2E_APK_BRANCH", "v3.25")
	proxy, hosted := "alpine-"+e.suffix, "alpine-local-"+e.suffix
	e.createRepo(t, map[string]any{"name": proxy, "format": "apk", "type": "proxy",
		"config": map[string]any{"proxy": map[string]any{"remote_url": "https://cdn.alpinelinux.org/"}}})
	e.createRepo(t, map[string]any{"name": hosted, "format": "apk", "type": "hosted"})

	u, err := url.Parse(e.inside)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("e2e", e.token)
	repoURL := func(repo string) string { return u.String() + "/repository/" + repo }
	keyName := "hangar-" + u.Hostname() + "-" + hosted + ".rsa.pub"
	pkgName := "hangar-e2e-" + e.suffix

	script := `set -eux
arch=$(apk --print-arch)
printf '%s\n' "` + repoURL(proxy) + `/` + branch + `/main" "` + repoURL(proxy) + `/` + branch + `/community" > /etc/apk/repositories
apk update
apk add abuild curl

adduser -D builder
addgroup builder abuild
mkdir -p /home/builder/repo/` + pkgName + `
cat > /home/builder/repo/` + pkgName + `/APKBUILD <<'EOF'
pkgname=` + pkgName + `
pkgver=1.0.0
pkgrel=0
pkgdesc="Hangar apk acceptance test"
url="https://example.com"
arch="noarch"
license="MIT"
options="!check"
package() {
	mkdir -p "$pkgdir"/usr/share/hangar-e2e
	echo "hello from ` + e.suffix + `" > "$pkgdir"/usr/share/hangar-e2e/hello.txt
}
EOF
chown -R builder /home/builder
su builder -c "abuild-keygen -a -n >/dev/null 2>&1"
cp /home/builder/.config/abuild/*.rsa.pub /etc/apk/keys/
su builder -c "cd /home/builder/repo/` + pkgName + ` && REPODEST=/home/builder/out abuild -d"
file=$(find /home/builder/out -name '` + pkgName + `-1.0.0-r0.apk' | head -1)
curl -fsS -T "$file" "` + repoURL(hosted) + `/` + branch + `/main/$arch/"

curl -fsS -o /etc/apk/keys/` + keyName + ` "` + repoURL(hosted) + `/keys/` + keyName + `"
echo "` + repoURL(hosted) + `/` + branch + `/main" >> /etc/apk/repositories
apk update
apk add ` + pkgName + `
cat /usr/share/hangar-e2e/hello.txt
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, e.docker, "run", "--rm", "--network", e.network, "-v", dir+":/hangar:ro",
		image, "sh", "/hangar/run.sh").CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "502") || strings.Contains(string(out), "Bad Gateway") {
			t.Skipf("cdn.alpinelinux.org not reachable: %s", out)
		}
		t.Fatalf("%s: %v\n%s", image, err, out)
	}
	if !strings.Contains(string(out), "hello from "+e.suffix) {
		t.Fatalf("the hosted package was not installed:\n%s", out)
	}

	code, b := e.api(t, http.MethodGet, "/api/v1/components?repository="+proxy+"&name=abuild", nil)
	if code != http.StatusOK || !strings.Contains(string(b), `"abuild"`) {
		t.Fatalf("cached abuild: %d %s", code, b)
	}
}

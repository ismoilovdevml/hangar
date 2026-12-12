//go:build e2e

package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// Conda (docs/guides/conda.md) with the real clients: a noarch package
// uploaded to a hosted channel with rattler-build upload artifactory, then
// installed with its dependency (ca-certificates) from conda-forge through
// a proxy channel, by micromamba and by pixi; the proxy keeps the
// dependency it served.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_USER, micromamba, pixi,
// rattler-build and conda.anaconda.org.
func TestConda(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	user := requireEnv(t, "HANGAR_E2E_USER")
	micromamba := requireTool(t, "micromamba")
	pixi := requireTool(t, "pixi")
	rattler := requireTool(t, "rattler-build")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	hosted, proxy := "conda-local-"+sfx, "conda-forge-"+sfx
	for _, body := range []map[string]any{
		{"name": hosted, "format": "conda", "type": "hosted"},
		{"name": proxy, "format": "conda", "type": "proxy", "config": map[string]any{"proxy": map[string]any{"remote_url": "https://conda.anaconda.org/conda-forge/"}}},
	} {
		if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", body); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", body["name"], code, b)
		}
	}

	name := "hangar-e2e-" + sfx
	marker := "share/" + name + "/hello.txt"
	pkg := filepath.Join(t.TempDir(), name+"-1.0.0-0.conda")
	if err := os.WriteFile(pkg, condaPackage(t, name, marker, "hello from "+sfx+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(rattler, "upload", "artifactory", "--url", base+"/repository/", "--channel", hosted,
		"--username", user, "--password", token, "--log-style", "plain", pkg)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rattler-build upload: %v\n%s", err, out)
	}

	u, _ := url.Parse(base)
	channel := func(repo string) string {
		c := *u
		c.User = url.UserPassword(user, token)
		c.Path = "/repository/" + repo + "/"
		return c.String()
	}
	unreachable := func(out []byte) {
		if strings.Contains(string(out), "502") || strings.Contains(string(out), "Bad Gateway") {
			t.Skipf("conda.anaconda.org not reachable: %s", out)
		}
	}

	// micromamba (conda's and mamba's solver): credentials in the channel URLs.
	prefix := filepath.Join(t.TempDir(), "env")
	cmd = exec.Command(micromamba, "create", "-y", "-p", prefix, "--override-channels",
		"-c", channel(hosted), "-c", channel(proxy), name, "ca-certificates")
	cmd.Env = append(os.Environ(), "MAMBA_ROOT_PREFIX="+t.TempDir(), "CONDA_PKGS_DIRS="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		unreachable(out)
		t.Fatalf("micromamba create: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(filepath.Join(prefix, marker)); err != nil || !strings.Contains(string(b), sfx) {
		t.Fatalf("installed %s: %v\n%s", marker, err, out)
	}
	if _, err := os.Stat(filepath.Join(prefix, "ssl", "cacert.pem")); err != nil {
		t.Fatalf("ca-certificates from the proxy: %v\n%s", err, out)
	}

	// pixi: plain channel URLs, the credentials stored with pixi auth login.
	project := t.TempDir()
	platform := "linux-64"
	if runtime.GOARCH == "arm64" {
		platform = "linux-aarch64"
	}
	plain := func(repo string) string { return base + "/repository/" + repo + "/" }
	manifest := "[workspace]\nname = \"e2e\"\nchannels = [\"" + plain(hosted) + "\", \"" + plain(proxy) + "\"]\nplatforms = [\"" + platform + "\"]\n\n" +
		"[dependencies]\n\"" + name + "\" = \"*\"\nca-certificates = \"*\"\n"
	if err := os.WriteFile(filepath.Join(project, "pixi.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "RATTLER_AUTH_FILE="+filepath.Join(t.TempDir(), "credentials.json"),
		"PIXI_HOME="+t.TempDir(), "PIXI_CACHE_DIR="+t.TempDir(), "RATTLER_CACHE_DIR="+t.TempDir())
	// pixi keys credentials by host name, without the port.
	login := exec.Command(pixi, "auth", "login", u.Hostname(), "--username", user, "--password", token)
	login.Env = env
	if out, err := login.CombinedOutput(); err != nil {
		t.Fatalf("pixi auth login: %v\n%s", err, out)
	}
	install := exec.Command(pixi, "install")
	install.Dir, install.Env = project, env
	out, err = install.CombinedOutput()
	if err != nil {
		unreachable(out)
		t.Fatalf("pixi install: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(filepath.Join(project, ".pixi", "envs", "default", marker)); err != nil || !strings.Contains(string(b), sfx) {
		t.Fatalf("pixi env %s: %v\n%s", marker, err, out)
	}

	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+proxy, nil)
	if code != http.StatusOK || !strings.Contains(string(b), `"ca-certificates"`) {
		t.Fatalf("cached ca-certificates: %d %s", code, b)
	}
}

// condaPackage builds a noarch .conda that installs one text file.
func condaPackage(t *testing.T, name, file, content string) []byte {
	t.Helper()
	stem := name + "-1.0.0-0"
	sum := sha256.Sum256([]byte(content))
	jsonOf := func(v any) []byte { b, _ := json.Marshal(v); return b }
	tarZst := func(files [][2]string) []byte {
		var tb bytes.Buffer
		tw := tar.NewWriter(&tb)
		for _, f := range files {
			if err := tw.WriteHeader(&tar.Header{Name: f[0], Mode: 0o644, Size: int64(len(f[1])), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			_, _ = tw.Write([]byte(f[1]))
		}
		_ = tw.Close()
		var zb bytes.Buffer
		zw, err := zstd.NewWriter(&zb)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = zw.Write(tb.Bytes())
		_ = zw.Close()
		return zb.Bytes()
	}
	index := jsonOf(map[string]any{"name": name, "version": "1.0.0", "build": "0", "build_number": 0, "subdir": "noarch",
		"noarch": "generic", "depends": []string{"ca-certificates"}, "license": "Apache-2.0", "timestamp": 1765500000000})
	paths := jsonOf(map[string]any{"paths_version": 1, "paths": []any{map[string]any{
		"_path": file, "path_type": "hardlink", "sha256": hex.EncodeToString(sum[:]), "size_in_bytes": len(content)}}})
	about := jsonOf(map[string]any{"summary": "Hangar e2e package", "license": "Apache-2.0"})
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"metadata.json", []byte(`{"conda_pkg_format_version": 2}`)},
		{"pkg-" + stem + ".tar.zst", tarZst([][2]string{{file, content}})},
		{"info-" + stem + ".tar.zst", tarZst([][2]string{
			{"info/index.json", string(index)}, {"info/paths.json", string(paths)},
			{"info/files", file + "\n"}, {"info/about.json", string(about)},
		})},
	} {
		// Sizes and CRC in the local header, no data descriptor: conda
		// packages are written so, and rattler reads them as a stream.
		w, err := zw.CreateRaw(&zip.FileHeader{Name: f.name, Method: zip.Store, CRC32: crc32.ChecksumIEEE(f.data),
			CompressedSize64: uint64(len(f.data)), UncompressedSize64: uint64(len(f.data))})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(f.data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

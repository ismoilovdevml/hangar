//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The offline OSV database (docs/guides/vulnerabilities.md#offline-osv-database)
// on a server started with scanning.osv.source: offline
// (HANGAR_E2E_SERVER_SCANNING_OSV_SOURCE=offline): the hangar CLI downloads
// OSV's real PyPI export and imports it, pip downloads a vulnerable urllib3
// through a PyPI proxy, and the scan finds its advisories without asking
// api.osv.dev. Skipped on a server that reads the OSV API.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, go (to build the CLI), pip and
// osv-vulnerabilities.storage.googleapis.com.
func TestOSVOffline(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/scanning/osv-database", nil)
	if code != http.StatusOK {
		t.Fatalf("osv-database: %d %s", code, b)
	}
	var db struct {
		Source string `json:"source"`
	}
	_ = json.Unmarshal(b, &db)
	if db.Source != "offline" {
		t.Skip("the server reads the OSV API; start it with HANGAR_E2E_SERVER_SCANNING_OSV_SOURCE=offline")
	}
	gobin := requireTool(t, "go")
	pip := requireTool(t, "pip")

	dir := t.TempDir()
	cli := filepath.Join(dir, "hangar")
	if out, err := exec.Command(gobin, "build", "-o", cli, "../../cmd/hangar").CombinedOutput(); err != nil {
		t.Fatalf("build the CLI: %v\n%s", err, out)
	}
	exports := filepath.Join(dir, "exports")
	if out, err := exec.Command(cli, "osv", "download", "--ecosystem", "PyPI", "-o", exports).CombinedOutput(); err != nil {
		t.Fatalf("hangar osv download: %v\n%s", err, out)
	}
	imp := exec.Command(cli, "osv", "import", "--server", base, filepath.Join(exports, "PyPI.zip"))
	imp.Env = append(os.Environ(), "HANGAR_TOKEN="+token, "HOME="+dir)
	out, err := imp.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Imported PyPI: ") {
		t.Fatalf("hangar osv import: %v\n%s", err, out)
	}
	t.Logf("%s", strings.TrimSpace(string(out)))

	var rb [3]byte
	_, _ = rand.Read(rb[:])
	repo := "pypi-osv-" + hex.EncodeToString(rb[:])
	if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", map[string]any{
		"name": repo, "format": "pypi", "type": "proxy", "config": map[string]any{"scan_on_arrival": true, "proxy": map[string]any{"remote_url": "https://pypi.org"}},
	}); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", repo, code, b)
	}
	index := strings.Replace(base, "://", "://e2e:"+token+"@", 1) + "/repository/" + repo + "/simple/"
	if out, err := exec.Command(pip, "download", "--no-deps", "-d", filepath.Join(dir, "wheels"), "-i", index, "urllib3==1.26.4").CombinedOutput(); err != nil {
		t.Fatalf("pip download: %v\n%s", err, out)
	}

	code, b = npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+repo+"&name=urllib3", nil)
	var comps struct {
		Items []struct {
			ID      string `json:"id"`
			Version string `json:"version"`
		} `json:"items"`
	}
	if code != http.StatusOK || json.Unmarshal(b, &comps) != nil || len(comps.Items) == 0 {
		t.Fatalf("cached urllib3: %d %s", code, b)
	}
	id := comps.Items[0].ID
	deadline := time.Now().Add(5 * time.Minute)
	for {
		code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components/"+id+"/findings?limit=500", nil)
		var res struct {
			Items []e2eFinding `json:"items"`
			Scan  struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			} `json:"scan"`
		}
		if code != http.StatusOK || json.Unmarshal(b, &res) != nil {
			t.Fatalf("findings: %d %s", code, b)
		}
		if res.Scan.Status == "ok" {
			var ids []string
			for _, f := range res.Items {
				ids = append(ids, f.AdvisoryID)
			}
			// urllib3 1.26.4 is affected by CVE-2021-33503 (GHSA-q2q7-5pp4-w6pg) among others.
			if !strings.Contains(strings.Join(ids, " "), "GHSA-q2q7-5pp4-w6pg") {
				t.Fatalf("urllib3 1.26.4 findings from the offline database: %v", ids)
			}
			t.Logf("urllib3 1.26.4: %d findings from the offline database", len(ids))
			return
		}
		if res.Scan.Status == "failed" || res.Scan.Status == "unsupported" || time.Now().After(deadline) {
			t.Fatalf("scan of urllib3: %q %s", res.Scan.Status, res.Scan.Error)
		}
		time.Sleep(3 * time.Second)
	}
}

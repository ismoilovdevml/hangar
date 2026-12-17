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

// R (docs/guides/cran.md) with the real client: two versions of a source
// package built with R CMD build and uploaded to a hosted repository with
// curl; install.packages installs the newest with its dependency (R6) from
// CRAN through a proxy, remotes::install_version the older one through the
// generated Meta/archive.rds; an archived CRAN version is installed from
// its Archive/ URL; the proxy keeps what it served.
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, HANGAR_E2E_USER, R, Rscript, curl
// and cloud.r-project.org.
func TestCRAN(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	user := requireEnv(t, "HANGAR_E2E_USER")
	r := requireTool(t, "R")
	rscript := requireTool(t, "Rscript")
	curl := requireTool(t, "curl")
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	sfx := hex.EncodeToString(rb[:])
	hosted, proxy := "r-local-"+sfx, "cran-"+sfx
	for _, body := range []map[string]any{
		{"name": hosted, "format": "cran", "type": "hosted"},
		{"name": proxy, "format": "cran", "type": "proxy", "config": map[string]any{"proxy": map[string]any{"remote_url": "https://cloud.r-project.org/"}}},
	} {
		if code, b := npmE2EAPI(t, base, token, http.MethodPost, "/api/v1/repositories", body); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", body["name"], code, b)
		}
	}

	// A package that imports R6, built with R CMD build in two versions.
	name := "hangarE2E" + sfx
	publish := func(version string) {
		t.Helper()
		src := filepath.Join(t.TempDir(), name)
		files := map[string]string{
			"DESCRIPTION": "Package: " + name + "\nType: Package\nTitle: Hangar E2E\nVersion: " + version + "\n" +
				"Description: Says hello through an R6 class.\nLicense: MIT\nImports: R6\nEncoding: UTF-8\n" +
				"Authors@R: person(\"Hangar\", \"E2E\", email = \"e2e@example.com\", role = c(\"aut\", \"cre\"))\n",
			"NAMESPACE": "export(hello)\nimportFrom(R6, R6Class)\n",
			"R/hello.R": "Greeter <- R6Class(\"Greeter\", public = list(hi = function() \"hello from " + sfx + " " + version + "\"))\n" +
				"hello <- function() Greeter$new()$hi()\n",
		}
		for f, data := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(src, f)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(src, f), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		build := exec.Command(r, "CMD", "build", "--no-build-vignettes", "--no-manual", src)
		build.Dir = t.TempDir()
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("R CMD build: %v\n%s", err, out)
		}
		file := name + "_" + version + ".tar.gz"
		up := exec.Command(curl, "-sS", "-f", "-u", user+":"+token, "-T", filepath.Join(build.Dir, file),
			base+"/repository/"+hosted+"/src/contrib/")
		if out, err := up.CombinedOutput(); err != nil {
			t.Fatalf("curl upload %s: %v\n%s", file, err, out)
		}
	}
	publish("1.0.0")
	publish("1.1.0")

	u, _ := url.Parse(base)
	repoURL := func(repo string) string {
		c := *u
		c.User = url.UserPassword(user, token)
		c.Path = "/repository/" + repo
		return c.String()
	}
	unreachable := func(out []byte) {
		if strings.Contains(string(out), "502") || strings.Contains(string(out), "Bad Gateway") {
			t.Skipf("cloud.r-project.org not reachable: %s", out)
		}
	}
	lib := t.TempDir()
	run := func(expr string) string {
		t.Helper()
		cmd := exec.Command(rscript, "--vanilla", "-e", expr)
		cmd.Env = append(os.Environ(), "R_LIBS_USER="+lib)
		out, err := cmd.CombinedOutput()
		if err != nil {
			unreachable(out)
			t.Fatalf("Rscript %s: %v\n%s", expr, err, out)
		}
		return string(out)
	}

	// install.packages resolves the hosted package and R6 from the proxy,
	// in the order of repos, credentials in the URLs.
	repos := `options(repos = c(local = "` + repoURL(hosted) + `", cran = "` + repoURL(proxy) + `")); `
	out := run(repos + `install.packages("` + name + `", lib = "` + lib + `", type = "source"); ` +
		`library(` + name + `, lib.loc = "` + lib + `"); cat(hello(), "\n")`)
	if !strings.Contains(out, "hello from "+sfx+" 1.1.0") {
		t.Fatalf("installed package says:\n%s", out)
	}

	// remotes (itself from the proxy) finds the older hosted version in
	// the generated src/contrib/Meta/archive.rds.
	run(repos + `install.packages("remotes", lib = "` + lib + `", type = "source")`)
	out = run(repos + `.libPaths(c("` + lib + `", .libPaths())); ` +
		`remotes::install_version("` + name + `", version = "1.0.0", lib = "` + lib + `", upgrade = "never", type = "source"); ` +
		`library(` + name + `, lib.loc = "` + lib + `"); cat(hello(), "\n")`)
	if !strings.Contains(out, "hello from "+sfx+" 1.0.0") {
		t.Fatalf("remotes::install_version 1.0.0:\n%s", out)
	}

	// An archived version straight from its Archive/ URL.
	out = run(`install.packages("` + repoURL(proxy) + `/src/contrib/Archive/R6/R6_2.5.0.tar.gz", repos = NULL, type = "source", lib = "` + lib + `"); ` +
		`cat(as.character(packageVersion("R6", lib.loc = "` + lib + `")), "\n")`)
	if !strings.Contains(out, "2.5.0") {
		t.Fatalf("archived R6:\n%s", out)
	}

	code, b := npmE2EAPI(t, base, token, http.MethodGet, "/api/v1/components?repository="+proxy, nil)
	if code != http.StatusOK || !strings.Contains(string(b), `"R6"`) || !strings.Contains(string(b), `"2.5.0"`) {
		t.Fatalf("cached R6: %d %s", code, b)
	}
}

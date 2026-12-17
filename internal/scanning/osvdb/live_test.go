//go:build osvlive

package osvdb_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/scanning/osv"
	"github.com/ismoilovdevml/hangar/internal/scanning/osvdb"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
)

// TestParityWithAPI imports OSV's real exports and checks that the offline
// database answers what api.osv.dev answers for known vulnerable versions.
// It needs the internet and a test database:
//
//	go test -tags osvlive -run TestParityWithAPI -v ./internal/scanning/osvdb/
func TestParityWithAPI(t *testing.T) {
	ctx := context.Background()
	s := osvdb.New(pgtest.Pool(t))
	dir := t.TempDir()
	client := &http.Client{Timeout: 30 * time.Minute}
	for _, eco := range []string{"PyPI", "npm", "Maven", "Debian", "Alpine", "crates.io"} {
		start := time.Now()
		resp, err := client.Get(osvdb.ExportURL(osvdb.DefaultExportURL, eco))
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(dir, eco+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		n, err := io.Copy(f, resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.Import(ctx, eco, f, n, "test")
		_ = f.Close()
		if err != nil {
			t.Fatalf("import %s: %v", eco, err)
		}
		t.Logf("%s: %d bytes, %d advisories, %d packages in %s", eco, n, res.Vulns, res.Packages, time.Since(start).Round(time.Second))
	}

	queries := []osv.Query{}
	add := func(eco, name, version string) {
		queries = append(queries, osv.Query{Package: osv.Package{Ecosystem: eco, Name: name}, Version: version})
	}
	for _, q := range [][3]string{
		{"PyPI", "django", "3.2.0"}, {"PyPI", "Django", "4.2.0"}, {"PyPI", "requests", "2.25.0"}, {"PyPI", "jinja2", "2.11.0"},
		{"PyPI", "flask", "0.12"}, {"PyPI", "urllib3", "1.26.4"}, {"PyPI", "pillow", "8.0.0"}, {"PyPI", "PyYAML", "5.3"},
		{"PyPI", "cryptography", "3.2"}, {"PyPI", "numpy", "1.19.0"},
		{"npm", "lodash", "4.17.15"}, {"npm", "minimist", "1.2.0"}, {"npm", "axios", "0.21.0"}, {"npm", "express", "4.17.0"},
		{"npm", "jsonwebtoken", "8.5.1"},
		{"Maven", "org.apache.logging.log4j:log4j-core", "2.14.1"}, {"Maven", "com.fasterxml.jackson.core:jackson-databind", "2.9.8"},
		{"Maven", "org.springframework:spring-webmvc", "5.3.0"}, {"Maven", "org.apache.commons:commons-text", "1.9"},
		{"Debian:12", "openssl", "3.0.11-1~deb12u1"}, {"Debian:12", "curl", "7.88.1-10+deb12u5"}, {"Debian:12", "glibc", "2.36-9+deb12u3"},
		{"Alpine:v3.20", "openssl", "3.3.1-r0"}, {"Alpine:v3.20", "curl", "8.9.0-r0"}, {"Alpine:v3.20", "busybox", "1.36.1-r29"},
		{"crates.io", "tokio", "1.0.0"}, {"crates.io", "hyper", "0.14.0"}, {"crates.io", "regex", "1.5.4"},
		{"PyPI", "hangar-no-such-package", "1.0"},
	} {
		add(q[0], q[1], q[2])
	}
	offline, err := s.QueryBatch(ctx, queries)
	if err != nil {
		t.Fatal(err)
	}
	api, err := osv.New(osv.Options{})
	if err != nil {
		t.Fatal(err)
	}
	online, err := api.QueryBatch(ctx, queries)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(refs []osv.VulnRef) []string {
		var out []string
		for _, r := range refs {
			out = append(out, r.ID)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	total, mismatched := 0, 0
	for i, q := range queries {
		off, on := ids(offline[i]), ids(online[i])
		total += len(on)
		if !slices.Equal(off, on) {
			mismatched++
			t.Errorf("%s %s %s:\n  offline %d %s\n  api.osv.dev %d %s", q.Package.Ecosystem, q.Package.Name, q.Version,
				len(off), strings.Join(off, " "), len(on), strings.Join(on, " "))
		}
	}
	t.Logf("%d queries, %d advisories from api.osv.dev, %d queries differ", len(queries), total, mismatched)
}

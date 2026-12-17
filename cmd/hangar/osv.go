package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ismoilovdevml/hangar/internal/scanning/osvdb"
)

// defaultOSVEcosystems are the exports the formats Hangar scans need:
// package ecosystems, and the distributions of APT, RPM and apk repositories.
var defaultOSVEcosystems = []string{"npm", "Maven", "PyPI", "NuGet", "Go", "crates.io", "Packagist", "RubyGems", "CRAN",
	"Debian", "Ubuntu", "Rocky Linux", "AlmaLinux", "Red Hat", "Alpine"}

// osvCmd moves OSV advisories to an offline server: download on a connected
// machine, import into the server (scanning.osv.source: offline).
func osvCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const usage = "usage: hangar osv download [--ecosystem NAME]... [--url BASE] -o DIR, or hangar osv import FILE"
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "download":
		return osvDownload(ctx, args[1:], stdout, stderr)
	case "import":
		return osvImport(ctx, args[1:], stdout, stderr)
	}
	return errors.New(usage)
}

func osvDownload(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := cliFlagSet("osv download", stderr)
	var ecos stringList
	fs.Var(&ecos, "ecosystem", "an OSV ecosystem to download (repeat); default: those of every format Hangar scans")
	base := fs.String("url", osvdb.DefaultExportURL, "where OSV publishes its exports")
	out := fs.String("o", "", "directory to write {ecosystem}.zip files to (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("-o DIR is required")
	}
	if len(ecos) == 0 {
		ecos = defaultOSVEcosystems
	}
	if err := os.MkdirAll(*out, 0o755); err != nil { //nolint:gosec // the user names the directory; exports are public data
		return err
	}
	client := &http.Client{Timeout: time.Hour}
	for _, eco := range ecos {
		if !osvdb.ValidDataset(eco) {
			return fmt.Errorf("ecosystem %q: name an OSV ecosystem such as PyPI or Debian", eco)
		}
		target := filepath.Join(*out, eco+".zip")
		n, err := downloadFile(ctx, client, osvdb.ExportURL(*base, eco), target)
		if err != nil {
			return fmt.Errorf("%s: %w", eco, err)
		}
		if _, err := fmt.Fprintf(stdout, "Wrote %s (%d bytes).\n", target, n); err != nil {
			return err
		}
	}
	return nil
}

// downloadFile writes url to target through a part file renamed when complete.
func downloadFile(ctx context.Context, client *http.Client, u, target string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*.part")
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), target)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return 0, err
	}
	return n, nil
}

func osvImport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := cliFlagSet("osv import", stderr)
	var r remoteFlags
	r.register(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: hangar osv import FILE... (each {ecosystem}.zip, as hangar osv download writes them)")
	}
	c, err := r.client(stderr)
	if err != nil {
		return err
	}
	for _, file := range fs.Args() {
		eco := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
		if !osvdb.ValidDataset(eco) {
			return fmt.Errorf("%s: name the file {ecosystem}.zip (PyPI.zip, Debian.zip)", file)
		}
		f, err := os.Open(file) //nolint:gosec // the user names the export
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return err
		}
		var answer strings.Builder
		err = c.Stream(ctx, http.MethodPut, "/scanning/osv-database/"+url.PathEscape(eco), "application/octet-stream", f, st.Size(), &answer)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		var res osvdb.ImportResult
		if err := json.Unmarshal([]byte(answer.String()), &res); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(stdout, "Imported %s: %d advisories for %d packages.\n", res.Name, res.Vulns, res.Packages); err != nil {
			return err
		}
	}
	return nil
}

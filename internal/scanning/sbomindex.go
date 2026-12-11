package scanning

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// sbomPackage is one package of an SBOM, as component_sbom_packages holds it.
type sbomPackage struct {
	purl, typ, name, version string
}

// sbomPackages reads the package URLs of a CycloneDX document: the base
// purl (no qualifiers or subpath) and its type, name and version. A
// document that is not CycloneDX JSON, or whose components are not a list,
// has none.
func sbomPackages(doc []byte) []sbomPackage {
	var bom struct {
		Components json.RawMessage `json:"components"`
	}
	if json.Unmarshal(doc, &bom) != nil {
		return nil
	}
	var comps []struct {
		Purl string `json:"purl"`
	}
	if json.Unmarshal(bom.Components, &comps) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []sbomPackage
	for _, c := range comps {
		base, _, _ := strings.Cut(c.Purl, "?")
		base, _, _ = strings.Cut(base, "#")
		rest, ok := strings.CutPrefix(base, "pkg:")
		if !ok || seen[base] {
			continue
		}
		typ, path, ok := strings.Cut(rest, "/")
		last := path[strings.LastIndex(path, "/")+1:]
		name, version, okV := strings.Cut(last, "@")
		if !ok || !okV || typ == "" || name == "" || version == "" {
			continue
		}
		// Names and versions are percent-encoded in a purl (Trivy writes
		// 1:2.3+dfsg as 1%3A2.3%2Bdfsg); the index holds them as packages
		// name them.
		if n, err := url.PathUnescape(name); err == nil {
			name = n
		}
		if v, err := url.PathUnescape(version); err == nil {
			version = v
		}
		seen[base] = true
		out = append(out, sbomPackage{purl: base, typ: typ, name: name, version: version})
	}
	return out
}

// indexSBOM replaces the packages of componentID's SBOM for platform in
// component_sbom_packages with those of doc, in tx. imageDigest is the
// digest of the tag the SBOM was made for.
func indexSBOM(ctx context.Context, tx pgx.Tx, componentID, platform, imageDigest string, doc []byte) error {
	if _, err := tx.Exec(ctx, `DELETE FROM component_sbom_packages WHERE component_id = $1 AND platform = $2`, componentID, platform); err != nil {
		return fmt.Errorf("index SBOM: %w", err)
	}
	pkgs := sbomPackages(doc)
	if len(pkgs) == 0 {
		return nil
	}
	rows := make([][]any, 0, len(pkgs))
	for _, p := range pkgs {
		rows = append(rows, []any{componentID, platform, imageDigest, p.purl, p.typ, p.name, p.version})
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"component_sbom_packages"},
		[]string{"component_id", "platform", "image_digest", "purl", "type", "name", "version"}, pgx.CopyFromRows(rows)); err != nil {
		return fmt.Errorf("index SBOM: %w", err)
	}
	return nil
}

// IndexSBOM records the packages of a stored CycloneDX SBOM (tests and
// tools that write component_sboms themselves).
func IndexSBOM(ctx context.Context, pool *pgxpool.Pool, componentID, platform, imageDigest string, doc []byte) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return indexSBOM(ctx, tx, componentID, platform, imageDigest, doc) })
}

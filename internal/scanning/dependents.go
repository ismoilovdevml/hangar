package scanning

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// maxDependents bounds the images a dependents answer lists.
const maxDependents = 500

// Dependent is a container image that contains a package version.
type Dependent struct {
	ComponentID string `json:"component_id"`
	Repository  string `json:"repository"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	// Sources say how the package was found: "sbom" (the image's generated
	// SBOM lists it) and "findings" (the image scanner reported a
	// vulnerability of it).
	Sources []string `json:"sources"`
}

// Dependents is the blast radius of a version: the images that contain it
// and who downloaded it.
type Dependents struct {
	ComponentID string `json:"component_id"`
	// PackageURL is what image SBOMs were searched for.
	PackageURL string      `json:"package_url"`
	Items      []Dependent `json:"items"`
	// Truncated is set when more images contain it than are listed.
	Truncated bool `json:"truncated,omitempty"`
	// SBOMImages counts the images in the searched repositories that have an
	// SBOM: images without one are only found through their findings.
	SBOMImages int      `json:"sbom_images"`
	Pulls      *Pullers `json:"pulls"`
}

// Dependents finds the images in repositories repoIDs (nil: all) that
// contain version c of a package of format, and who pulled c within the
// last windowDays days.
func (s *Service) Dependents(ctx context.Context, c *core.Component, format string, repoIDs []string, windowDays int) (*Dependents, error) {
	pulls, err := s.ComponentPullers(ctx, c.ID, windowDays)
	if err != nil {
		return nil, err
	}
	purl := core.PackageURL(format, c.Namespace, c.Name, c.Version)
	// An image's SBOM lists the package by its purl; a distribution package
	// (pkg:deb/debian/openssl@...) by type, name and version, whatever the
	// vendor, its version possibly followed by a release (an epoch
	// qualifier is cut off with the rest of the qualifiers).
	sbomMatch := "p.purl = $1"
	sbomArgs := []any{purl}
	switch format {
	case "apt", "rpm":
		typ := map[string]string{"apt": "deb", "rpm": "rpm"}[format]
		sbomMatch = "p.type = $1 AND p.name = $6 AND (p.version = $7 OR p.version LIKE $8 ESCAPE '\\')"
		sbomArgs = []any{typ}
	}
	pkg := PackageName(format, c.Namespace, c.Name, c.Attributes)
	out := &Dependents{ComponentID: c.ID, PackageURL: purl, Items: []Dependent{}, Pulls: pulls}
	args := []any{sbomArgs[0], pkg, c.Version, maxDependents + 1, repoIDs}
	if format == "apt" || format == "rpm" {
		// The version, or it followed by a release ("1.0" finds 1.0-3, not 1.0.1).
		args = append(args, c.Name, c.Version, likeEscape(c.Version)+"-%")
	}
	scope := "($5::uuid[] IS NULL OR c.repo_id = ANY($5::uuid[]))"
	rows, err := s.opts.Pool.Query(ctx, `WITH hits AS (
	SELECT p.component_id, 'sbom' AS source FROM component_sbom_packages p JOIN components ic ON ic.id = p.component_id
	WHERE `+sbomMatch+` AND p.image_digest = coalesce(ic.attributes ->> 'digest', '')
	UNION
	SELECT f.component_id, 'findings' FROM findings f
	WHERE f.package = $2 AND f.installed = $3 AND f.source = 'trivy' AND f.status <> 'fixed')
SELECT c.id::text, r.name, c.namespace, c.name, c.version, array_agg(DISTINCT h.source ORDER BY h.source)
FROM hits h JOIN components c ON c.id = h.component_id JOIN repositories r ON r.id = c.repo_id
WHERE `+scope+`
GROUP BY c.id, r.name ORDER BY r.name, c.namespace, c.name, c.version LIMIT $4`, args...)
	if err != nil {
		return nil, fmt.Errorf("dependents: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Dependent, error) {
		var d Dependent
		return d, r.Scan(&d.ComponentID, &d.Repository, &d.Namespace, &d.Name, &d.Version, &d.Sources)
	})
	if err != nil {
		return nil, fmt.Errorf("dependents: %w", err)
	}
	if len(list) > maxDependents {
		list, out.Truncated = list[:maxDependents], true
	}
	out.Items = append(out.Items, list...)
	countScope, countArgs := "true", []any{}
	if repoIDs != nil {
		countScope, countArgs = "c.repo_id = ANY($1::uuid[])", []any{repoIDs}
	}
	if err := s.opts.Pool.QueryRow(ctx, `SELECT count(DISTINCT s.component_id) FROM component_sboms s
JOIN components c ON c.id = s.component_id WHERE s.format = 'cyclonedx' AND `+countScope, countArgs...).Scan(&out.SBOMImages); err != nil {
		return nil, fmt.Errorf("dependents: %w", err)
	}
	return out, nil
}

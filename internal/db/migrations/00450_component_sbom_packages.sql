-- +goose Up
-- The packages of container image SBOMs, one row per package and platform,
-- so the blast radius of a version (GET /components/{id}/dependents) is an
-- index lookup instead of parsing every stored SBOM. purl is the package
-- URL without qualifiers or subpath; type, name and version are its parts
-- (distribution packages are found by name and version, whatever vendor).
-- image_digest is the digest the tag had when the SBOM was made: a tag pushed
-- again no longer counts its old packages.
CREATE TABLE component_sbom_packages (
    component_id uuid NOT NULL REFERENCES components (id) ON DELETE CASCADE,
    platform     text NOT NULL DEFAULT '',
    image_digest text NOT NULL DEFAULT '',
    purl         text NOT NULL,
    type         text NOT NULL,
    name         text NOT NULL,
    version      text NOT NULL,
    PRIMARY KEY (component_id, platform, purl)
);
CREATE INDEX component_sbom_packages_purl_idx ON component_sbom_packages (purl);
CREATE INDEX component_sbom_packages_name_idx ON component_sbom_packages (type, name, version text_pattern_ops);

-- The SBOMs already stored. Documents whose "components" is not an array
-- (null in an SBOM of an empty image) list nothing.
INSERT INTO component_sbom_packages (component_id, platform, image_digest, purl, type, name, version)
SELECT DISTINCT s.component_id, s.platform, coalesce(c.attributes ->> 'digest', ''), p.base,
       split_part(substr(p.base, 5), '/', 1),
       split_part(regexp_replace(p.base, '^.*/', ''), '@', 1),
       substr(regexp_replace(p.base, '^.*/', ''), strpos(regexp_replace(p.base, '^.*/', ''), '@') + 1)
FROM component_sboms s
JOIN components c ON c.id = s.component_id
CROSS JOIN LATERAL (SELECT convert_from(s.document, 'UTF8')::jsonb AS doc) d
CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(d.doc -> 'components') = 'array' THEN d.doc -> 'components' ELSE '[]'::jsonb END) e
CROSS JOIN LATERAL (SELECT split_part(split_part(e ->> 'purl', '?', 1), '#', 1) AS base) p
WHERE s.format = 'cyclonedx' AND p.base LIKE 'pkg:%/%@%'
ON CONFLICT DO NOTHING;

-- Findings of a package version (dependents, and the rescans that look them up).
CREATE INDEX findings_package_installed_idx ON findings (package, installed) WHERE source = 'trivy';

-- +goose Down
DROP INDEX findings_package_installed_idx;
DROP TABLE component_sbom_packages;

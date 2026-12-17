-- +goose Up
-- An offline copy of OSV advisories (scanning.osv.source: offline), imported
-- from OSV's per-ecosystem exports (all.zip). A dataset is one imported
-- export ("PyPI", "Debian"); an advisory affecting packages of two datasets
-- is stored once.
CREATE TABLE osv_vulns (
    id       text PRIMARY KEY,
    modified timestamptz,
    data     jsonb NOT NULL
);

-- The packages an advisory names, by dataset, ecosystem ("Debian:12") and
-- normalized name: what a scan looks up.
CREATE TABLE osv_affected (
    dataset   text NOT NULL,
    ecosystem text NOT NULL,
    name      text NOT NULL,
    vuln_id   text NOT NULL REFERENCES osv_vulns (id) ON DELETE CASCADE,
    PRIMARY KEY (ecosystem, name, vuln_id, dataset)
);
CREATE INDEX osv_affected_dataset ON osv_affected (dataset);
CREATE INDEX osv_affected_vuln ON osv_affected (vuln_id);

CREATE TABLE osv_datasets (
    name        text PRIMARY KEY,
    imported_at timestamptz NOT NULL,
    imported_by text        NOT NULL DEFAULT '',
    sha256      text        NOT NULL,
    vulns       integer     NOT NULL,
    packages    integer     NOT NULL,
    newest      timestamptz
);

-- +goose Down
DROP TABLE osv_datasets;
DROP TABLE osv_affected;
DROP TABLE osv_vulns;

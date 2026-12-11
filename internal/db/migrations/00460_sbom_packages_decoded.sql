-- +goose Up
-- Names and versions in component_sbom_packages are kept decoded (as the
-- packages name them): those indexed by 0.4.1 kept a purl's percent
-- escapes, so 1:2.3+dfsg did not match 1%3A2.3%2Bdfsg. The escapes Trivy
-- writes in Debian, RPM and Alpine versions are decoded here.
-- +goose StatementBegin
DO $$
BEGIN
    IF to_regclass('component_sbom_packages') IS NOT NULL THEN
        UPDATE component_sbom_packages
           SET name = replace(replace(replace(replace(replace(name, '%3A', ':'), '%2B', '+'), '%7E', '~'), '%40', '@'), '%25', '%'),
               version = replace(replace(replace(replace(replace(version, '%3A', ':'), '%2B', '+'), '%7E', '~'), '%40', '@'), '%25', '%')
         WHERE name LIKE '%\%%' OR version LIKE '%\%%';
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;

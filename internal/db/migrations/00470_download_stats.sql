-- +goose Up
-- Download counters move out of components and assets into tables of their
-- own. Every download flush updated download_count and last_downloaded_at,
-- which indexes cover, so no update was HOT: each one wrote a new row
-- version into every index of the row, the GIN search indexes included.
-- The counters now live in narrow tables whose updates touch two or three
-- small indexes, and components and assets are rewritten only when their
-- content changes.
--
-- Every component has a component_downloads row (made by a trigger), so
-- lists sorted by downloads read an index. Assets get an asset_downloads row
-- on their first download.

CREATE TABLE component_downloads (
    component_id       uuid PRIMARY KEY REFERENCES components (id) ON DELETE CASCADE,
    repo_id            uuid NOT NULL,
    download_count     bigint NOT NULL DEFAULT 0,
    last_downloaded_at timestamptz
);
CREATE INDEX component_downloads_count_idx ON component_downloads (download_count DESC, component_id DESC);
CREATE INDEX component_downloads_repo_last_idx ON component_downloads (repo_id, last_downloaded_at);

CREATE TABLE asset_downloads (
    asset_id           uuid PRIMARY KEY REFERENCES assets (id) ON DELETE CASCADE,
    repo_id            uuid NOT NULL,
    download_count     bigint NOT NULL DEFAULT 0,
    last_downloaded_at timestamptz
);
CREATE INDEX asset_downloads_repo_last_idx ON asset_downloads (repo_id, last_downloaded_at);

INSERT INTO component_downloads (component_id, repo_id, download_count, last_downloaded_at)
SELECT id, repo_id, download_count, last_downloaded_at FROM components;
INSERT INTO asset_downloads (asset_id, repo_id, download_count, last_downloaded_at)
SELECT id, repo_id, download_count, last_downloaded_at FROM assets
 WHERE download_count > 0 OR last_downloaded_at IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION hangar_component_downloads_added() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO component_downloads (component_id, repo_id) SELECT id, repo_id FROM component_downloads_new;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hangar_downloads_moved() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME = 'components' THEN
        UPDATE component_downloads SET repo_id = NEW.repo_id WHERE component_id = NEW.id;
    ELSE
        UPDATE asset_downloads SET repo_id = NEW.repo_id WHERE asset_id = NEW.id;
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER component_downloads_added AFTER INSERT ON components
    REFERENCING NEW TABLE AS component_downloads_new
    FOR EACH STATEMENT EXECUTE FUNCTION hangar_component_downloads_added();
CREATE TRIGGER component_downloads_moved AFTER UPDATE OF repo_id ON components
    FOR EACH ROW WHEN (OLD.repo_id IS DISTINCT FROM NEW.repo_id)
    EXECUTE FUNCTION hangar_downloads_moved();
CREATE TRIGGER asset_downloads_moved AFTER UPDATE OF repo_id ON assets
    FOR EACH ROW WHEN (OLD.repo_id IS DISTINCT FROM NEW.repo_id)
    EXECUTE FUNCTION hangar_downloads_moved();

-- Last activity of a repository: its newest upload or cache fill, and its
-- newest download, one index probe each.
CREATE INDEX assets_repo_updated_idx ON assets (repo_id, updated_at);

DROP INDEX components_downloads_idx;
DROP INDEX components_last_downloaded_idx;
DROP INDEX assets_repo_activity_idx;
ALTER TABLE components DROP COLUMN download_count, DROP COLUMN last_downloaded_at;
ALTER TABLE assets DROP COLUMN download_count, DROP COLUMN last_downloaded_at;

-- +goose Down
ALTER TABLE components ADD COLUMN download_count bigint NOT NULL DEFAULT 0, ADD COLUMN last_downloaded_at timestamptz;
ALTER TABLE assets ADD COLUMN download_count bigint NOT NULL DEFAULT 0, ADD COLUMN last_downloaded_at timestamptz;
UPDATE components c SET download_count = d.download_count, last_downloaded_at = d.last_downloaded_at
  FROM component_downloads d WHERE d.component_id = c.id;
UPDATE assets a SET download_count = d.download_count, last_downloaded_at = d.last_downloaded_at
  FROM asset_downloads d WHERE d.asset_id = a.id;
CREATE INDEX components_downloads_idx ON components (download_count DESC, id DESC);
CREATE INDEX components_last_downloaded_idx ON components (repo_id, last_downloaded_at);
CREATE INDEX assets_repo_activity_idx ON assets (repo_id, (GREATEST(updated_at, last_downloaded_at)));
DROP INDEX assets_repo_updated_idx;
DROP TRIGGER asset_downloads_moved ON assets;
DROP TRIGGER component_downloads_moved ON components;
DROP TRIGGER component_downloads_added ON components;
DROP FUNCTION hangar_downloads_moved();
DROP FUNCTION hangar_component_downloads_added();
DROP TABLE asset_downloads;
DROP TABLE component_downloads;

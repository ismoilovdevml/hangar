-- +goose Up
-- When a version's content last changed (a tag pointed elsewhere, a file
-- added to a SNAPSHOT): replication sends a version again when it changed
-- after it was sent. NULL: never changed since it was created.
ALTER TABLE components ADD COLUMN content_changed_at timestamptz;
-- A target being synced, until when: a manual sync and the scheduled one
-- do not push the same versions at once.
ALTER TABLE replication_targets ADD COLUMN running_until timestamptz;

-- +goose Down
ALTER TABLE replication_targets DROP COLUMN running_until;
ALTER TABLE components DROP COLUMN content_changed_at;

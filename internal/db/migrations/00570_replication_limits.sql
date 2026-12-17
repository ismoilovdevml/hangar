-- +goose Up
-- The bandwidth a target's syncs may use (bytes per second, 0 for no
-- limit) and the daily windows in which its scheduled sync does not run,
-- [{"start": "02:00", "end": "03:00"}], in the target's time zone.
ALTER TABLE replication_targets
  ADD COLUMN max_bytes_per_second bigint NOT NULL DEFAULT 0 CHECK (max_bytes_per_second >= 0),
  ADD COLUMN pause_windows jsonb NOT NULL DEFAULT '[]',
  ADD COLUMN timezone text NOT NULL DEFAULT 'UTC';

-- +goose Down
ALTER TABLE replication_targets
  DROP COLUMN timezone,
  DROP COLUMN pause_windows,
  DROP COLUMN max_bytes_per_second;

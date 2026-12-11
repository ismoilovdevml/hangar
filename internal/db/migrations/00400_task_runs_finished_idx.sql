-- +goose Up
-- Task-run retention deletes finished runs older than the retention period.
-- Without an index on the finish time it read every run of every task on
-- each prune.
CREATE INDEX task_runs_finished_idx ON task_runs ((coalesce(finished_at, created_at)))
    WHERE status IN ('succeeded', 'failed', 'cancelled');

-- +goose Down
DROP INDEX task_runs_finished_idx;

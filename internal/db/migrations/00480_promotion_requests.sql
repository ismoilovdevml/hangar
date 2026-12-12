-- +goose Up
-- Promotions into a hosted repository with hosted.promotion_approval wait
-- here until a second person approves or rejects them (four eyes).
CREATE TABLE promotion_requests (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    component_id   uuid NOT NULL REFERENCES components (id) ON DELETE CASCADE,
    target_repo_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    move           boolean NOT NULL DEFAULT false,
    max_severity   text NOT NULL DEFAULT '',
    require_scan   boolean NOT NULL DEFAULT false,
    status         text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'failed')),
    note           text NOT NULL DEFAULT '',
    requested_by   text NOT NULL,
    requested_at   timestamptz NOT NULL DEFAULT now(),
    decided_by     text,
    decided_at     timestamptz,
    decision_note  text NOT NULL DEFAULT '',
    error          text NOT NULL DEFAULT ''
);
-- One open request per version and target.
CREATE UNIQUE INDEX promotion_requests_pending_idx ON promotion_requests (component_id, target_repo_id) WHERE status = 'pending';
CREATE INDEX promotion_requests_status_idx ON promotion_requests (status, requested_at DESC);

-- +goose Down
DROP TABLE promotion_requests;

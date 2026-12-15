-- +goose Up
-- When an approved promotion finished copying. The status turns approved
-- when an approver claims the request, before the copy: a client waiting
-- for the promotion waits for this.
ALTER TABLE promotion_requests ADD COLUMN promoted_at timestamptz;
UPDATE promotion_requests SET promoted_at = decided_at WHERE status = 'approved';

-- +goose Down
ALTER TABLE promotion_requests DROP COLUMN promoted_at;

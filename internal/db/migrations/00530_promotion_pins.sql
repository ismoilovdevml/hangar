-- +goose Up
-- A promotion request pins what it asked for: the digest of the version's
-- files (an approval of a version changed since fails), and the account
-- that asked (a rename does not make it someone else).
ALTER TABLE promotion_requests
    ADD COLUMN content_digest  text NOT NULL DEFAULT '',
    ADD COLUMN requested_by_id uuid;

-- +goose Down
ALTER TABLE promotion_requests DROP COLUMN content_digest, DROP COLUMN requested_by_id;

-- +goose Up
-- CI OIDC trust policies and webhooks carry labels too, so hangar apply
-- can own them.
ALTER TABLE resource_labels DROP CONSTRAINT resource_labels_kind_check;
ALTER TABLE resource_labels ADD CONSTRAINT resource_labels_kind_check
    CHECK (kind IN ('repository', 'blob_store', 'cleanup_policy', 'role', 'proxy', 'trust_policy', 'webhook'));

-- +goose Down
DELETE FROM resource_labels WHERE kind IN ('trust_policy', 'webhook');
ALTER TABLE resource_labels DROP CONSTRAINT resource_labels_kind_check;
ALTER TABLE resource_labels ADD CONSTRAINT resource_labels_kind_check
    CHECK (kind IN ('repository', 'blob_store', 'cleanup_policy', 'role', 'proxy'));

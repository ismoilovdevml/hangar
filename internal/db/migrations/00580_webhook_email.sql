-- +goose Up
-- Email webhooks: the URL is mailto:<addresses>, sent through smtp.*.
ALTER TABLE webhooks DROP CONSTRAINT webhooks_format_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_format_check
    CHECK (format IN ('generic', 'slack', 'teams', 'discord', 'mattermost', 'telegram', 'pagerduty', 'email'));
ALTER TABLE webhooks DROP CONSTRAINT webhooks_url_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_url_check
    CHECK (url ~* '^https?://' OR (format = 'email' AND url ~ '^mailto:'));

-- +goose Down
DELETE FROM webhooks WHERE format = 'email';
ALTER TABLE webhooks DROP CONSTRAINT webhooks_url_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_url_check CHECK (url ~* '^https?://');
ALTER TABLE webhooks DROP CONSTRAINT webhooks_format_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_format_check
    CHECK (format IN ('generic', 'slack', 'teams', 'discord', 'mattermost', 'telegram', 'pagerduty'));

-- +goose Up
-- PagerDuty Events API v2 as a webhook format.
ALTER TABLE webhooks DROP CONSTRAINT webhooks_format_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_format_check
    CHECK (format IN ('generic', 'slack', 'teams', 'discord', 'mattermost', 'telegram', 'pagerduty'));

-- +goose Down
UPDATE webhooks SET format = 'generic' WHERE format = 'pagerduty';
ALTER TABLE webhooks DROP CONSTRAINT webhooks_format_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_format_check
    CHECK (format IN ('generic', 'slack', 'teams', 'discord', 'mattermost', 'telegram'));

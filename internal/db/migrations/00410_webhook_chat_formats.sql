-- +goose Up
-- Discord, Mattermost and Telegram message formats for webhooks.
ALTER TABLE webhooks DROP CONSTRAINT webhooks_format_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_format_check
    CHECK (format IN ('generic', 'slack', 'teams', 'discord', 'mattermost', 'telegram'));

-- +goose Down
UPDATE webhooks SET format = 'generic' WHERE format IN ('discord', 'mattermost', 'telegram');
ALTER TABLE webhooks DROP CONSTRAINT webhooks_format_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_format_check
    CHECK (format IN ('generic', 'slack', 'teams'));

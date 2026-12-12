-- +goose Up
-- SAML 2.0 sign-in settings are stored next to OIDC's and LDAP's.
ALTER TABLE settings DROP CONSTRAINT settings_key_check;
ALTER TABLE settings ADD CONSTRAINT settings_key_check CHECK (key IN ('auth.oidc', 'auth.ldap', 'auth.saml'));

-- +goose Down
DELETE FROM settings WHERE key = 'auth.saml';
ALTER TABLE settings DROP CONSTRAINT settings_key_check;
ALTER TABLE settings ADD CONSTRAINT settings_key_check CHECK (key IN ('auth.oidc', 'auth.ldap'));

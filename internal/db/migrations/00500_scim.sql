-- +goose Up
-- SCIM 2.0 provisioning: the identity provider creates, updates and
-- deactivates users and maintains groups whose roles come from the group
-- mapping of the sign-in provider the users belong to.

ALTER TABLE users ADD COLUMN scim_external_id text;

CREATE TABLE scim_groups (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    display_name text NOT NULL UNIQUE CHECK (display_name <> ''),
    external_id  text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE scim_group_members (
    group_id uuid NOT NULL REFERENCES scim_groups (id) ON DELETE CASCADE,
    user_id  uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, user_id)
);
CREATE INDEX scim_group_members_user_idx ON scim_group_members (user_id);

ALTER TABLE settings DROP CONSTRAINT settings_key_check;
ALTER TABLE settings ADD CONSTRAINT settings_key_check CHECK (key IN ('auth.oidc', 'auth.ldap', 'auth.saml', 'auth.scim'));

-- +goose Down
DELETE FROM settings WHERE key = 'auth.scim';
ALTER TABLE settings DROP CONSTRAINT settings_key_check;
ALTER TABLE settings ADD CONSTRAINT settings_key_check CHECK (key IN ('auth.oidc', 'auth.ldap', 'auth.saml'));
DROP TABLE scim_group_members;
DROP TABLE scim_groups;
ALTER TABLE users DROP COLUMN scim_external_id;

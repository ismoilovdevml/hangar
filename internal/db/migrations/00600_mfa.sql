-- +goose Up
-- Two-factor sign-in with time-based one-time passwords (ADR 0012).
--
-- users.mfa_secret is the TOTP secret, sealed with security.secret_key and
-- bound to the row and field (users/<id>/mfa_secret). While mfa_enabled_at
-- is NULL it is a pending secret from an unfinished set-up and never signs
-- anyone in. mfa_last_step is the last 30-second step a code was accepted
-- for; a code is accepted only for a later step, so it works once.
ALTER TABLE users
    ADD COLUMN mfa_secret text CHECK (mfa_secret IS NULL OR mfa_secret LIKE 'hgs1.%' OR mfa_secret LIKE 'hgs2.%'),
    ADD COLUMN mfa_enabled_at timestamptz,
    ADD COLUMN mfa_last_step bigint NOT NULL DEFAULT 0,
    ADD CONSTRAINT users_mfa_enabled_secret CHECK (mfa_enabled_at IS NULL OR mfa_secret IS NOT NULL);

-- Recovery codes: the SHA-256 of each code. A used code keeps its row with
-- used_at set, so the account page can say how many are left.
CREATE TABLE mfa_recovery_codes (
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    hash       bytea NOT NULL CHECK (length(hash) = 32),
    created_at timestamptz NOT NULL DEFAULT now(),
    used_at    timestamptz,
    PRIMARY KEY (user_id, hash)
);

-- Sessions started by single sign-on (OIDC, SAML, Kerberos) are never asked
-- for a second factor, so auth.mfa.require does not restrict them.
ALTER TABLE sessions ADD COLUMN single_sign_on boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE sessions DROP COLUMN single_sign_on;
DROP TABLE mfa_recovery_codes;
ALTER TABLE users
    DROP CONSTRAINT users_mfa_enabled_secret,
    DROP COLUMN mfa_last_step,
    DROP COLUMN mfa_enabled_at,
    DROP COLUMN mfa_secret;

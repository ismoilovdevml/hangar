-- +goose Up
-- Two built-in roles for security teams. Like the other built-in roles they
-- cannot be changed or deleted.
--
-- Security Auditor: read-only, for an InfoSec or audit team.
--   repo:*:read            every repository, its packages, SBOMs and findings
--   system:security:read   the fix plan, who pulls a vulnerable version, the
--                          advisory database, rescan status, security posture
--   system:audit:read      the audit log and its export
--   system:users:read      members, service accounts, roles, sign-in providers
--                          and effective permissions
--   system:tokens:read     every access token (names, scopes, expiry; never the secret)
--   system:settings:read   settings: sign-in, proxies, CI trust policies
--   system:cluster:read    system status, nodes and replication
--
-- Security Officer: the auditor's privileges plus triage.
--   system:security:admin  instead of :read: waive findings and revoke
--                          waivers (which releases or re-quarantines the
--                          versions they held back), assign findings, scan
--                          on demand, rescan everything, import and delete
--                          offline advisory datasets
--
-- Neither role can publish, delete or change repositories (approving a
-- promotion needs write on the target repository), create repositories,
-- manage people, roles or tokens, or change settings.
--
-- A server that already has a custom role with one of these names keeps it
-- as it is: sign-in group mappings name roles, so replacing it would change
-- what those groups may do.
INSERT INTO roles (name, description, builtin) VALUES
    ('Security Auditor', 'Read every repository, finding, the audit log, people, roles and settings; change nothing', true),
    ('Security Officer', 'Security Auditor plus triage: waive and assign findings, scan, manage the advisory database', true)
ON CONFLICT (name) DO NOTHING;
INSERT INTO privileges (role_id, privilege)
SELECT r.id, p.privilege
FROM roles r
JOIN (VALUES
    ('Security Auditor', 'repo:*:read'),
    ('Security Auditor', 'system:security:read'),
    ('Security Auditor', 'system:audit:read'),
    ('Security Auditor', 'system:users:read'),
    ('Security Auditor', 'system:tokens:read'),
    ('Security Auditor', 'system:settings:read'),
    ('Security Auditor', 'system:cluster:read'),
    ('Security Officer', 'repo:*:read'),
    ('Security Officer', 'system:security:admin'),
    ('Security Officer', 'system:audit:read'),
    ('Security Officer', 'system:users:read'),
    ('Security Officer', 'system:tokens:read'),
    ('Security Officer', 'system:settings:read'),
    ('Security Officer', 'system:cluster:read')
) AS p (role, privilege) ON p.role = r.name
WHERE r.builtin
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM roles WHERE builtin AND name IN ('Security Auditor', 'Security Officer');

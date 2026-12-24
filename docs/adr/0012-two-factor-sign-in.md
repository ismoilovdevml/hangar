# 0012. Two-factor sign-in with TOTP

Date: 2026-12-24 · Status: Accepted

## Context
Local accounts sign in with a password alone. That includes the first
administrator, the account that still works when single sign-on is down
(the break-glass account), and LDAP users on servers without SSO. Banks,
telecoms and ISO 27001 or PCI DSS audits ask for a second factor on exactly
those accounts. People who sign in through OIDC, SAML or Kerberos already get
their identity provider's second factor, and Hangar should not ask again.

Package clients and CI use access tokens, but a local or LDAP password is
also accepted as the HTTP Basic password of API and package requests
(`MethodBasic`). A second factor on the web form alone would leave that door
open.

## Decision
**Factor.** Time-based one-time passwords (RFC 6238): HMAC-SHA1, six digits,
30-second steps, one step of clock drift either way. Every authenticator app
supports these parameters. Hangar implements the check itself (about forty
lines with `crypto/hmac`); no new module.

**Who.** Local and LDAP users, the accounts that sign in with a password.
OIDC, SAML and Kerberos sign-ins are not asked for a code. Service accounts
and access tokens are not affected.

**Enrolment** (`/me/mfa`, the signed-in user only):

- `POST /me/mfa/totp` creates a pending secret (20 random bytes) and answers
  with the secret in base32, the `otpauth://` URI and the URI as a QR code in
  SVG, drawn by the server with `rsc.io/qr` (BSD-3-Clause, no dependencies of
  its own), so the web UI needs no QR library.
- `POST /me/mfa/totp/confirm` with a code from the app turns it on and answers
  with ten recovery codes, shown once. Other sessions of the user are
  revoked, as after a password change.
- `POST /me/mfa/recovery-codes` with a current code replaces the recovery
  codes. `DELETE /me/mfa` with the password and a current code turns the
  factor off, unless the policy below requires it.

**Sign-in.** `LoginRequest` gains `otp`. A user with the factor on who sends
no `otp` gets 401 with code `mfa_required` and no session; the client asks for
the code and sends the password again with it. A wrong code is 401
`mfa_invalid` and counts as a failed sign-in for the lockout, like a wrong
password. `otp` also takes an unused recovery code, which is then spent. The
CLI's `hangar login` asks for the code when the server answers
`mfa_required`.

**Passwords elsewhere.** For a user with the factor on, a password in HTTP
Basic is refused (401, "use an access token"), on the API, on package
requests and on the registry token endpoint. Access tokens keep working.

**Replay.** The last accepted time step is stored per user and a code is
accepted only for a later step (`UPDATE … WHERE mfa_last_step < $step`), so
one code cannot be used twice, also across nodes.

**Storage.** `users.mfa_secret` sealed with the server's secret key, bound to
the row and field (ADR 0010); `users.mfa_enabled_at`, `users.mfa_last_step`;
table `mfa_recovery_codes (user_id, hash, used_at)` with the SHA-256 of each
code (ten random characters from the password alphabet without look-alikes,
about 50 bits each, so a plain hash is enough).

**Policy.** `auth.mfa.require`: `none` (default), `admins` (accounts that hold
`system:*:*` or `system:users:admin`) or `all` (every local and LDAP user).
A required user without the factor gets a session restricted like a forced
password change: only the session, the enrolment endpoints and sign-out
answer, and the web UI opens the set-up page.

**Lost device.** A users administrator can turn off another user's factor
(`DELETE /users/{id}/mfa`), which also revokes that user's sessions. When the
only administrator is locked out, `hangar admin mfa reset --username <name>`
on the server does the same with database access, as `hangar admin bootstrap`
does today.

**Audit.** `mfa.enable`, `mfa.disable`, `mfa.reset` (with the administrator),
`mfa.recovery_codes`, `mfa.recovery_used`, and `login.failed` with method
`mfa`.

**Web UI.** My account gets a two-factor section: set-up with the QR code and
the key to type, confirmation, the recovery codes with copy and download, turn
off and new recovery codes. The sign-in page asks for the code as a second
step. The users list shows who has the factor on, and a users administrator
can turn it off for someone.

## Implementation notes
Decided while implementing, within the record above:

- **Sessions remember single sign-on.** `sessions.single_sign_on` marks a
  session started by OIDC, SAML or Kerberos. Sessions did not record how
  they began, and a Kerberos session of an LDAP user must not be limited by
  the policy.
- **One device at a time.** `POST /me/mfa/totp` answers 409 while the factor
  is on; a new phone means turning it off and setting it up again. A user
  the policy covers cannot turn it off, so a phone change needs a recovery
  code to sign in and an administrator's reset, or the old phone.
- **Recovery codes** use the lower-case letters and digits of the password
  alphabet (30 characters, about 49 bits per code), spelt `xxxxx-xxxxx`; case,
  spaces and dashes are ignored when typed. `DELETE /me/mfa` takes a current
  code or a recovery code; `POST /me/mfa/recovery-codes` only a current code.
- **Error codes.** Sign-in: 401 `mfa_required`, 401 `mfa_invalid` (with
  `attempts_left` like a wrong password). A password as Basic credentials of
  an account with the factor on: 401 `token_required`. A wrong code to the
  set-up, new recovery codes or turning off: 400 `mfa_invalid` (a 401 there
  would read as "signed out"). The limited session: 403 `mfa_setup_required`.
- **Registry token renewal.** A registry token that began with a password is
  not renewed once the factor is on, and not for a user the policy limits.
- **Admins** for the policy are users whose roles grant `admin` on
  `system:users` (`system:users:admin`, `system:users:*`, `system:*:*`).
- **Key rotation.** The secrets sweep and `hangar admin rotate-secrets`
  re-wrap `users.mfa_secret` with the other sealed values.
- **`hangar login`** took only tokens. It gained `--username` (with
  `--password-stdin`, `--otp`, `--realm`): it signs in, asks for the code
  when the server answers `mfa_required`, creates a personal access token
  with the session's privileges and signs the session out.

## Consequences
- The break-glass account can meet an audit's second-factor rule without an
  external service.
- Scripts that used a password for HTTP Basic stop working for users who turn
  the factor on; they need an access token. The release notes say so.
- Losing both the device and the recovery codes needs an administrator, or
  shell access to a node for the last administrator.
- When `auth.mfa.require` starts to cover a user who has no factor yet,
  whoever signs in with that user's password first sets it up (trust on
  first use). Turn the policy on soon after creating accounts, or have the
  users set it up before.
- WebAuthn and passkeys are not part of this record; they can be added as a
  second factor type later with the same sign-in step.

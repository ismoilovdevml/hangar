# Single sign-on: OIDC, SAML 2.0 and LDAP / Active Directory

Hangar can sign people in with an OpenID Connect provider (the **Continue
with SSO** button), with a SAML 2.0 identity provider (its own button), and
with an LDAP directory or Active Directory (the directory toggle on the login
form, and HTTP Basic from package clients). Local accounts keep working next
to all of them.

Examples use `https://hangar.example.com` for `server.base_url`,
`https://sso.example.com` for the identity provider and `dc=example,dc=com`
for the directory. Replace them with your own.

## Configure from the web UI or the API

Administrators (`system:settings:admin`, e.g. the built-in `Admin` role)
configure both providers in **Settings → Sign-in** (`/settings/authentication`) without editing
files or restarting. Users with only `system:settings:read` see the same
page read-only.

### Walkthrough: pick a preset

1. **What do you use?** The page opens with eight cards: *Active Directory*,
   *OpenLDAP*, *FreeIPA* (LDAP), *Keycloak*, *Microsoft Entra ID*, *Google
   Workspace*, *Okta* (OIDC) and *Other* (any OIDC provider such as GitLab,
   Authentik or Dex, or any LDAP directory; a switch picks the protocol). The
   card of the provider in use is selected and marked *in use*; the status
   chips next to the title show every sign-in method that is on, and a
   failing one is spelled out under the title.
2. **Fill in three things.** OIDC: the issuer URL (the field shows the
   provider's template, e.g. `https://<host>/realms/<realm>` or
   `https://login.microsoftonline.com/<tenant-id>/v2.0`; Google's issuer is
   filled in), the client ID and the client secret. LDAP: the server, the
   service account (`user@domain` or a DN) and its password.
3. **Check what the preset sets.** *We'll use* lists the scopes, claims or
   attributes the preset chose. **Customize** opens every other field
   (button label, client authentication, scopes, claims, CA bundle; LDAP
   base DNs, filters, attributes, group search, nested groups, StartTLS).
   An error in one of those fields opens them by itself.
4. **Register Hangar at the provider.** The page shows the redirect URI to
   copy (`<server.base_url>/api/v1/auth/oidc/callback`) and, under *How to
   set up …*, where the client and the groups claim are created at that
   provider.
5. **Groups and roles** opens the group → role mapping table, the default
   roles, the allowed groups and auto-create. The footer says what a new
   user gets (*New users get Reader*).
6. **Test**, then **Add Keycloak** (or *Save* for the provider in use). The
   settings apply on every node at once.

What each preset fills in:

| Preset | Fills in |
|---|---|
| Keycloak | scopes `openid profile email`, `preferred_username`, groups from the `groups` claim (Group Membership mapper) |
| Microsoft Entra ID | as Keycloak; Entra sends group **object IDs**, so map those IDs |
| Google Workspace | issuer `https://accounts.google.com`, username from `email`; Google sends no groups (make the OAuth app *Internal* to keep other accounts out) |
| Okta | scopes `openid profile email groups`, groups from the `groups` claim (groups claim filter on the app) |
| Active Directory | `sAMAccountName`, `mail`, `displayName`; nested groups through `LDAP_MATCHING_RULE_IN_CHAIN`; user and group search from the domain root of the service account |
| OpenLDAP | `(&(objectClass=inetOrgPerson)(uid={username}))`, `uid`, `mail`, `cn`; groups from `memberOf` (memberof overlay) |
| FreeIPA | `uid`, `mail`, `displayName`; users under `cn=users,cn=accounts,<root>`; groups from `memberOf` |
| Other | the server defaults; every field is open |

Switching cards keeps what you typed in the credential fields (client ID
and secret, server, service account and password) and the mapping table;
only the preset's own fields change. A search base derived from the
service account follows it until you type your own. The chosen preset is
stored with the settings (`preset`, informational only) so the page reopens
on it; providers saved earlier or set in the configuration file are
recognised by their issuer or filter.

Hangar signs in with one OIDC provider and one directory. Picking another
OIDC card while one is in use offers **Switch to …** and asks for that
provider's own client secret, so the stored secret of the old provider is
never sent to the new one by mistake.

- **Test** checks the values in the form before you save them. OIDC: the
  discovery document, that its `issuer` matches exactly, the signing keys,
  and a `client_credentials` request that verifies the client secret. Many
  providers do not allow that grant for a sign-in client; the test then
  reports *Discovery ok, credentials are verified at first sign-in*. LDAP:
  connect (with StartTLS), service bind and, with a username, a lookup of
  that user, their groups and the roles the mapping grants. No user
  password is needed.
- **Save** validates every field (unknown roles, bad URLs, `<…>` template
  parts left in the issuer, filters without `{username}`, …), stores the
  settings in the database and applies them on every node within seconds:
  the node you saved on at once, the others through the event bus, with a
  30-second poll as a safety net. The login page shows or hides the SSO
  button and the directory toggle accordingly. The switch next to the
  provider's name turns a saved provider off and on.

Secrets (client secret, bind password) are sealed with
`HANGAR_SECRET_KEY` and are write-only: the UI and the API only say whether
one is stored. Leave the field empty to keep it; **Remove** clears it.
Storing a secret needs `HANGAR_SECRET_KEY`; `hangar admin rotate-secrets`
re-wraps these values too. Every change is audited
(`settings.oidc.update`, `settings.ldap.update`) with the names of the
changed fields, never the secret values; tests are audited as
`settings.oidc.test` and `settings.ldap.test`.

**The configuration file wins.** A provider enabled in `hangar.yaml` or the
`HANGAR_AUTH_OIDC_*` / `HANGAR_AUTH_LDAP_*` environment is shown read-only,
labelled *set in configuration file*, and cannot be saved from the UI;
change it in the file and restart. **Test** still works and checks the
file's settings. Other cards of the same protocol show their setup steps
and the redirect URI, with a note that the file has to change. The other provider can still be managed
in the UI. To move a provider from the file to the UI, set
`enabled: false` there (or remove it), restart, and enter it in the UI.

The REST API behind the page (`api/openapi.yaml`):

| Method and path | Purpose |
|---|---|
| `GET /api/v1/identity-providers` | Status of both providers |
| `GET`, `PUT /api/v1/identity-providers/oidc` | Read or replace the OIDC settings |
| `POST /api/v1/identity-providers/oidc:test` | Test (body `{"settings": {...}}` optional) |
| `GET`, `PUT /api/v1/identity-providers/ldap` | Read or replace the LDAP settings |
| `POST /api/v1/identity-providers/ldap:test` | Test (`{"settings": {...}, "username": "jdoe"}`) |

```sh
curl -u admin -X PUT https://hangar.example.com/api/v1/identity-providers/oidc \
  -H 'Content-Type: application/json' -d '{
    "enabled": true, "issuer_url": "https://sso.example.com/realms/acme",
    "client_id": "hangar", "client_secret": "…", "client_auth": "basic",
    "display_name": "Company SSO", "scopes": ["openid", "profile", "email"],
    "username_claim": "preferred_username", "email_claim": "email",
    "name_claim": "name", "groups_claim": "groups", "ca_pem": "", "preset": "keycloak",
    "group_roles": [{"group": "/devops", "roles": ["Publisher"]}],
    "default_roles": ["Reader"], "allowed_groups": [], "auto_create": true}'
```

A `400` answer lists problems by field in `details.fields`
(`"group_roles[0].roles": "role \"Nope\" does not exist"`).

## How external users work

- **Created at first sign-in** (`auto_create: true`, the default) with source
  `oidc` or `ldap`. They have no local password: local sign-in and password
  changes are refused, and the profile (email, display name) is refreshed
  from the provider on every sign-in.
- **Linked by identity, not by name.** An OIDC user is linked to the
  provider's issuer and subject (`iss` + `sub`), so a rename at the provider
  renames the Hangar user. LDAP users are linked by username.
- **Never takes over an account.** If the username already belongs to a
  local member, a service account or another external identity, sign-in
  fails with `account_conflict` and the existing account is untouched.
  Rename one of the two to resolve it.
- **Roles from groups.** `group_roles` maps group names to roles and
  `default_roles` applies to everyone from the provider. Mapped roles are
  re-synced on every sign-in: leaving a group removes its roles at the next
  sign-in. Roles an administrator binds by hand are kept; binding a mapped
  role by hand turns it into a manual one. Roles in *Access → Roles*
  can also map groups with provider `oidc` or `ldap`. Every role named in
  the configuration file must exist, or Hangar refuses to start; the UI
  refuses to save a mapping with unknown roles.
- **Admission.** `allowed_groups` (optional) admits only members of those
  groups. With `auto_create: false` only users who signed in before are
  admitted.
- **Sessions** are ordinary Hangar sessions (same lifetime, CSRF protection,
  *Signed-in devices*). Disabling a user in Hangar blocks their sign-in.
- **Audit**: `auth.login` with `method: oidc` or `ldap`, the roles added and
  removed; `user.create` with `provisioned: true`; failures as
  `auth.login.failed` with a reason.

Group names match case-insensitively. A leading `/` is ignored, so the
Keycloak full path `/devops` matches `devops` (and `/it/devops` matches
`it/devops` or `/it/devops`). For LDAP a group matches by its DN or by its
name (the first RDN value: `CN=Hangar Admins,OU=Groups,...` → `Hangar Admins`).

## OIDC

Hangar uses the authorization code flow with PKCE (S256), checks the
`state`, and verifies the ID token signature, issuer, audience, expiry and
`nonce`. When the ID token lacks the username or groups claim, the userinfo
endpoint fills them in (its `sub` must match).

| Setting | Value |
|---|---|
| Redirect URI | `<server.base_url>/api/v1/auth/oidc/callback` |
| Sign-in start | `GET /api/v1/auth/oidc/start?redirect=/some/page` |
| Scopes | `openid profile email` (do not add `groups`; see below) |

The state, nonce and PKCE verifier travel in a 10-minute, HttpOnly, `Secure`,
`SameSite=Lax` cookie encrypted with a key derived from
`security.secret_key`. Set `HANGAR_SECRET_KEY` on every node (you need it for
stored credentials anyway); without it the key is random per process and a
sign-in has to finish on the node that started it.

If the provider is unreachable when Hangar starts, Hangar starts anyway and
retries discovery on the next sign-in. `GET /api/v1/identity-providers`
shows the provider state.

### Sign-out

Signing out of Hangar ends the Hangar session. With `auth.oidc.logout:
provider` (the default; *Sign out* in *Settings → Authentication*) a single
sign-on session also ends at the provider, through OpenID Connect
RP-Initiated Logout: the browser is sent to the provider's
`end_session_endpoint` (from its discovery document) with

| Parameter | Value |
|---|---|
| `id_token_hint` | the ID token the session started with |
| `client_id` | the client ID |
| `post_logout_redirect_uri` | `<server.base_url>/login` |

so the provider signs the user out without asking and returns to the Hangar
login page. Register `<server.base_url>/login` as a post-logout redirect URI
at the provider. With `auth.oidc.logout: local`, or when the provider has no
`end_session_endpoint` (or cannot be reached at sign-out), only the Hangar
session ends and the next *Continue with SSO* may sign in again without a
password. The *Test* button reports which applies.

The ID token is kept with the session, sealed (AES-256-GCM) with a key
derived from the session cookie's secret, which Hangar never stores: the
database alone does not reveal it. `POST /api/v1/auth/logout` answers `200`
with `{"logout_url": "..."}` for a provider sign-out, `204` otherwise.

Back-channel and front-channel logout are not supported: ending the session
at the provider (or in its admin console) does not end the Hangar session,
which runs until it expires (`auth.session.ttl`) or the user signs out of
Hangar. Disable or remove the user in Hangar to cut access at once.

### Keycloak

1. *Clients → Create client*: type **OpenID Connect**, client ID `hangar`.
2. *Capability config*: **Client authentication: On** (confidential client),
   **Standard flow** only; turn off Direct access grants, Implicit flow,
   Service accounts and Device authorization.
3. *Login settings*:
   - Valid redirect URIs: `https://hangar.example.com/api/v1/auth/oidc/callback`
   - Valid post logout redirect URIs: `https://hangar.example.com/login`
   - Web origins: `https://hangar.example.com`
4. *Advanced → Advanced settings*: **Proof Key for Code Exchange Code
   Challenge Method: S256**.
5. *Credentials*: copy the client secret (authenticator **Client Id and
   Secret**, which accepts `client_secret_basic` and `client_secret_post`).
6. *Client scopes → hangar-dedicated → Add mapper → By configuration →
   Group Membership*: name `groups`, token claim name `groups`, **Full group
   path: Off**, Add to ID token and Add to userinfo: On. With full path on,
   groups arrive as `/it/devops`; that works too, map the path then.

```yaml
auth:
  oidc:
    enabled: true
    issuer_url: https://sso.example.com/realms/acme
    client_id: hangar
    # client_secret from HANGAR_AUTH_OIDC_CLIENT_SECRET
    client_auth: basic          # or post
    logout: provider            # or local: sign out of Hangar only
    display_name: Acme SSO
    group_roles:
      hangar-admins: [Admin]
      devops: [Publisher]
    default_roles: [Reader]
    allowed_groups: [staff, devops, hangar-admins]
```

```sh
export HANGAR_AUTH_OIDC_CLIENT_SECRET='...'
export HANGAR_SECRET_KEY="$(openssl rand -base64 32)"   # once; same on every node
```

Keep `scopes` at `openid profile email`. Some realms reject a `groups` scope
with `invalid_scope`; the Group Membership mapper above puts the groups into
the token without one.

Other providers work the same way: register the redirect URI, give Hangar
the issuer URL, client ID and secret, and make the groups reach a claim
(`groups_claim`, a dotted path such as `realm_access.roles` is allowed). If
the username is not in `preferred_username`, set `username_claim` (for
example `email` or `upn`); it must be a valid Hangar username.

## SAML 2.0

For identity providers that federate with SAML: Microsoft Entra ID (an
enterprise application), ADFS (a relying party trust), Okta, Keycloak (a
SAML client), Google Workspace (a custom SAML app), PingFederate and others.
Hangar is the service provider; sign-in is SP-initiated (the button on the
login page) with the HTTP-POST binding for the response.

1. In **Settings → Sign-in**, the **SAML 2.0** panel shows the values to
   register at the provider:

   | Provider field | Value |
   |---|---|
   | Entity ID / Identifier / Audience | `https://hangar.example.com/api/v1/auth/saml/metadata` |
   | Reply URL / ACS URL | `https://hangar.example.com/api/v1/auth/saml/acs` |
   | Metadata (to import) | `https://hangar.example.com/api/v1/auth/saml/metadata` |

2. At the provider, release the user's email, display name and groups as
   attributes. Hangar reads by default the claim names Entra ID and ADFS
   send (`http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress`,
   `.../claims/name`, `http://schemas.microsoft.com/ws/2008/06/identity/claims/groups`);
   change them under *Attributes and entity ID* for Okta, Keycloak or
   Google (for example `email`, `displayName`, `groups`). The username is the
   NameID unless a username attribute is set: send a NameID that is a valid
   Hangar username (the user name, user principal name or email; Keycloak:
   *Name ID format* `username`). Hangar asks for no particular format, so
   the provider sends the one its application is set to; a transient NameID
   (a new random value at every sign-in) is refused.
3. Give Hangar the provider's metadata URL (Entra ID:
   `https://login.microsoftonline.com/<tenant>/federationmetadata/2007-06/federationmetadata.xml?appid=<app>`;
   ADFS: `https://adfs.example.com/FederationMetadata/2007-06/FederationMetadata.xml`;
   Keycloak: `https://<host>/realms/<realm>/protocol/saml/descriptor`), or
   paste the metadata XML. Map groups to roles as for OIDC, switch it on and
   save.

```bash
curl -X PUT https://hangar.example.com/api/v1/identity-providers/saml \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' -d '{
    "enabled": true, "display_name": "Entra ID",
    "idp_metadata_url": "https://login.microsoftonline.com/<tenant>/federationmetadata/2007-06/federationmetadata.xml?appid=<app>",
    "idp_metadata_xml": "", "entity_id": "", "username_attribute": "",
    "email_attribute": "", "name_attribute": "", "groups_attribute": "",
    "group_roles": [{"group": "<object id of hangar-admins>", "roles": ["Admin"]}],
    "default_roles": ["Reader"], "allowed_groups": [], "auto_create": true}'
```

What Hangar checks on every response: it answers the request this browser
started (the request ID travels in an encrypted cookie; unsolicited,
IdP-initiated responses are refused), it is signed by a certificate of the
provider's metadata, it is addressed to Hangar's ACS and entity ID, it
is within its validity window, and its request was not answered before (on
any node: a captured response and cookie work once). Responses come by the
HTTP-POST binding; an artifact (`SAMLart`) is refused. Checked end to end against Keycloak 26.4
(a signed response, the email and group attributes, roles from the group
mapping). The metadata is read when the settings are
saved and again once a day; while the provider is unreachable the last copy
is used.

The provider posts the response from its own site, so the state cookie is
`SameSite=None; Secure`: **SAML sign-in needs Hangar on https.** Entra ID
sends group object IDs, not names: map those IDs. Signed AuthnRequests,
encrypted assertions and single logout are not supported; configure the
provider not to require them (they are off by default at the providers
above).

## SCIM 2.0 provisioning

With SCIM, the identity provider creates the Hangar accounts of the people
assigned to the Hangar application, keeps their name, email and groups up to
date, and deactivates or deletes them when they leave: access ends at once,
not at the next sign-in attempt.

1. **Settings → Sign-in → SCIM provisioning**: switch it on and choose the
   sign-in the provisioned users use (SAML, OIDC or LDAP; they sign in only
   that way). Save. The panel shows the tenant URL,
   `https://hangar.example.com/api/v1/scim/v2`.
2. Create a service account and a token for it. It needs
   `system:users:admin`, and it must hold every role the groups it
   provisions map to: a group change grants or takes away only roles its
   token could bind directly. With a group mapped to `Admin`, give it the
   `Admin` role.
3. At the provider, turn on automatic provisioning with that tenant URL and
   the token as the secret token. Entra ID: the enterprise application →
   Provisioning → Automatic; Okta: the app → Provisioning → SCIM 2.0 with
   HTTP Header authentication.

What happens:

- **Users** are created with the provider's `userName`, display name and
  primary email, without a password. Their first sign-in through the chosen
  sign-in links them by username, so `userName` must be what the sign-in
  reports (the UPN or email with SAML's NameID, `preferred_username` with
  OIDC).
- **Groups** are kept in Hangar with their members. Their names go through
  the group → role mapping of the chosen sign-in (and the database group
  mappings): members get the mapped roles at once, and again at every sign-in
  together with the groups the sign-in itself carries. Leaving a group, or
  the group's deletion, takes its roles away. Members are users of the
  chosen sign-in: SCIM does not reach local accounts or other sources.
- **Deactivation** (`active: false`) disables the account, ends its
  sessions and revokes its tokens (they do not come back if the account is
  activated again); **deletion** deletes it.

Filters (`userName`, `externalId`, `displayName`, `id` with `eq`), paging
and the PATCH forms of Entra ID and Okta are supported; bulk operations,
sorting and ETags are not.

## LDAP and Active Directory

A sign-in binds as the service account, searches `user_base_dn` for exactly
one entry matching `user_filter` (the login name is escaped), binds as that
entry with the password, then reads the groups. Empty passwords are refused
before anything is sent (an empty bind password is an anonymous bind on many
directories). Each sign-in uses its own connection with `timeout`.

The same lockout as for local accounts applies to directory users who signed
in before (`auth.lockout`), and the login rate limit applies per address.
Package clients (Docker, Maven, npm, pip, NuGet) can use the directory
password with HTTP Basic; verified credentials are cached for
`auth.basic_cache_ttl`. Tokens remain the better choice for CI.

### Active Directory

```yaml
auth:
  ldap:
    enabled: true
    url: ldaps://dc1.example.com:636
    bind_dn: CN=svc-hangar,OU=Service Accounts,DC=example,DC=com
    # bind_password from HANGAR_AUTH_LDAP_BIND_PASSWORD
    user_base_dn: OU=People,DC=example,DC=com
    # defaults: (&(objectClass=user)(sAMAccountName={username})),
    # sAMAccountName / mail / displayName, groups from memberOf
    group_roles:
      Hangar Admins: [Admin]
      CN=Hangar Publishers,OU=Groups,DC=example,DC=com: [Publisher]
    default_roles: [Reader]
```

To include nested groups, search them with `LDAP_MATCHING_RULE_IN_CHAIN`:

```yaml
    group_base_dn: OU=Groups,DC=example,DC=com
    nested_groups: true
```

To skip disabled AD accounts in the search itself, use
`(&(objectClass=user)(sAMAccountName={username})(!(userAccountControl:1.2.840.113556.1.4.803:=2)))`.

### OpenLDAP

```yaml
auth:
  ldap:
    enabled: true
    url: ldap://ldap.example.com:389
    start_tls: true
    ca_file: /etc/hangar/ldap-ca.pem
    bind_dn: cn=hangar,ou=services,dc=example,dc=com
    user_base_dn: ou=people,dc=example,dc=com
    user_filter: (&(objectClass=inetOrgPerson)(uid={username}))
    username_attribute: uid
    name_attribute: cn
    group_base_dn: ou=groups,dc=example,dc=com
    group_filter: (&(objectClass=groupOfNames)(member={dn}))
```

## Kerberos (SPNEGO, Windows sign-in)

On an Active Directory or MIT Kerberos domain, Kerberos signs users in
without a password: a browser on a domain-joined machine uses the user's
ticket (**Windows sign-in (Kerberos)** on the sign-in page), and clients send
`Authorization: Negotiate` (`curl --negotiate -u : https://hangar.corp.example/api/v1/me`).

It signs in **existing** users only, by the name of the ticket's client
principal without its realm (`jdoe@CORP.EXAMPLE` is `jdoe`): users that
LDAP sign-in or SCIM created, so their roles still come from the group
mapping. Accounts of other sources (a local `admin`) are never signed in
by a ticket of the same name.

1. Create the service principal and keytab for Hangar's host name, as
   browsers ask for it (`HTTP/<host>`):

   ```sh
   # Active Directory, on a domain controller (svc-hangar is a service account):
   setspn -S HTTP/hangar.corp.example CORP\svc-hangar
   ktpass -princ HTTP/hangar.corp.example@CORP.EXAMPLE -mapuser CORP\svc-hangar \
     -crypto AES256-SHA1 -ptype KRB5_NT_PRINCIPAL -pass * -out hangar.keytab
   # MIT Kerberos:
   kadmin -q "addprinc -randkey HTTP/hangar.corp.example" -q "ktadd -k hangar.keytab HTTP/hangar.corp.example"
   ```

2. Give Hangar the keytab (readable by Hangar only) and turn it on:

   ```yaml
   auth:
     kerberos:
       enabled: true
       keytab: /etc/hangar/hangar.keytab
       service_principal: HTTP/hangar.corp.example
       realms: [CORP.EXAMPLE]      # empty: any realm the key is trusted by
       sources: [ldap]             # the default; add oidc, saml or local deliberately
   ```

3. Let browsers send tickets to Hangar: add `https://hangar.corp.example` to
   the Local intranet zone (Windows group policy, "Site to Zone Assignment
   List"), or for Chrome and Edge the `AuthServerAllowlist` policy, and for
   Firefox `network.negotiate-auth.trusted-uris`.

Hangar's clock must be within five minutes of the domain controllers'
(`max_clock_skew`). Each token is accepted once, on every node (recorded in the database); a replayed one is refused.
A refused ticket sends the browser back to the sign-in page with the
reason, and the audit log records `login.failed` with method `kerberos`.

## Troubleshooting

After a failed single sign-on the browser lands on `/login?error=<code>`.
The audit log (`auth.login.failed`) and the server log carry the detail.

| Code / symptom | Meaning and fix |
|---|---|
| `sso_unavailable` | Discovery failed: check `issuer_url` (it must equal the `issuer` in `<issuer_url>/.well-known/openid-configuration`, including any trailing slash), DNS, the proxy environment and TLS (`ca_file`). |
| `sso_state` | The state cookie was missing, expired (10 minutes) or for another sign-in. Start again; on several nodes, set the same `HANGAR_SECRET_KEY` everywhere; behind plain HTTP the `Secure` cookie is dropped (use HTTPS, or `auth.session.insecure` for development only). |
| `sso_failed` | Code exchange or token check failed. Reasons in the log: `code_exchange` (wrong client secret or `client_auth`, redirect URI mismatch), `id_token_invalid` (audience is not `client_id`, issuer mismatch, unknown signing key), `id_token_expired` (clock skew), `nonce_mismatch`. |
| `access_denied` | The provider refused or the user cancelled. |
| `group_denied` | The user is in none of `allowed_groups`. Check that the groups claim reaches Hangar (mapper on the ID token or userinfo). |
| `account_conflict` | The username belongs to another Hangar account. |
| `not_provisioned` | `auto_create` is off and the user never signed in. |
| `invalid_profile` | The username claim is missing or not a valid username; set `username_claim`. |
| `account_disabled` | An administrator disabled the user in Hangar. |
| LDAP: "Wrong username or password" for everyone | Check `user_base_dn` and `user_filter` with `ldapsearch -H ldaps://dc1.example.com -D "$BIND_DN" -W -b "OU=People,DC=example,DC=com" "(sAMAccountName=jdoe)"`. A filter matching more than one entry is refused. |
| LDAP: 503 "directory cannot be reached" | Network, TLS or service account problem; `GET /api/v1/identity-providers` shows the last error. |
| LDAP: 409 conflict | A local member has that username; LDAP never signs in as a local account. |
| Roles do not change | Mapped roles change at the next sign-in. Package clients using a cached Basic login pick changes up after `auth.basic_cache_ttl`. |

### Testing against real directories

`test/e2e/ldap/run.sh` checks LDAP sign-in end to end against an OpenLDAP
server and a Samba Active Directory domain controller in Docker (Linux host):
the settings *Test* endpoint, sign-in with `realm: ldap`, group to role
mapping including AD nested groups (`LDAP_MATCHING_RULE_IN_CHAIN`, and that
`memberOf` alone does not see them), StartTLS and ldaps with certificate
verification, `401` for a wrong password, the lockout, and HTTP Basic from a
package client. It starts the directories, seeds users and groups, starts a
Hangar server unless `HANGAR_E2E_URL` is set, and runs `TestLDAP`:

```sh
test/e2e/ldap/run.sh                         # everything, on a fresh server
LDAP_E2E_DIRECTORIES=ad test/e2e/ldap/run.sh # Active Directory only
```

A unit-level integration test also runs against any directory when
`HANGAR_TEST_LDAP_URL` is set (see `internal/auth/ldap/ldap_test.go`).

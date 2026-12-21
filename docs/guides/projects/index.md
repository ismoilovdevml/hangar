# Projects: one place per team

A project gives a team its repositories, its people and its storage
budget. A users administrator creates the project and names its first
admin; from then on the team runs it: its admins add and remove members
and create the team's repositories, and nobody outside sees them.

- **Repositories** are named by patterns such as `payments-*`: the
  repositories that exist now and those created later with a matching name.
- **Members** have one of three roles on those repositories:

  | Role | May |
  |---|---|
  | Viewer | read and download |
  | Developer | also publish and delete versions |
  | Admin | also create, change and delete the repositories, and add, change and remove members |

- **A quota** caps what the repositories store together. A publish that
  would take the project over it is refused with `507`, naming the project,
  as a repository quota is; both apply, the smaller first.

## Create a project

**Projects → New project**, or:

```sh
curl -X POST https://hangar.example.com/api/v1/projects \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "payments", "description": "Payments team",
       "repositories": ["payments-*", "ledger"], "quota_bytes": 536870912000}'
```

It needs `system:users:write`, and you must hold what the project's admin
role grants (`repo:payments-*:admin`, `repo:ledger:admin`): nobody hands out
rights they do not have. `*` alone is refused: a project of every
repository is the Admin role.

Then add the first admin. Adding or removing members outside your own
project follows the same rule: you must hold what the role grants.

```sh
curl -X PUT https://hangar.example.com/api/v1/projects/payments/members/j.karimov \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"role": "admin"}'
```

## What the team's admin does

- **Members**: **Projects → Members** (or `PUT` and `DELETE
  /api/v1/projects/<name>/members/<username>`). A member has one role;
  setting another replaces it. Access changes at once, on every node.
- **Repositories**: **Repositories → New repository** with a name the
  patterns match (`payments-npm`, `payments-docker`); its settings and
  deletion are theirs too. Names outside the patterns are refused.

Changing the patterns or the quota, and deleting the project, stay with
users administrators. Deleting a project takes its members' access away;
the repositories and their packages stay.

## Single sign-on groups

A project's roles are ordinary roles named `project-<name>-viewer`,
`-developer` and `-admin`: map identity provider groups to them in
**Settings → Authentication** (OIDC, LDAP, SAML) or provision them with
[SCIM](sso.md#scim-20-provisioning) so that membership follows your directory.
They are changed with the project, not on the Roles tab.

## Members of several projects

Rights add up: a developer of `payments` and a viewer of `ledger-tools`
publishes to the first and reads the second. Tokens made by a member carry
the member's rights, narrowed by the token's scopes; a scoped token does
not manage a project.

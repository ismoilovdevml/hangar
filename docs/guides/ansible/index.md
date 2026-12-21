# Ansible: collections

Hangar serves Ansible collections over the
[Galaxy v3 API](https://docs.ansible.com/projects/galaxy-ng/en/latest/) that
`ansible-galaxy collection install`, `download` and `publish` use, so a
repository can stand in for galaxy.ansible.com or a private Automation Hub.
Tested with ansible-core 2.22.

Roles are not served: `ansible-galaxy role install` uses the older v1 API
and downloads role sources from GitHub. Package roles as collections, or
fetch them through a [raw](raw.md) proxy of GitHub.

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<token>`: a personal access token (`hgr_...`).
- `$HANGAR_TOKEN`: the token in an environment variable.

URLs of a repository `<repo>`:

| Purpose | URL |
|---|---|
| Galaxy server (`url` in `ansible.cfg`) | `https://hangar.example.com/repository/<repo>/` |
| API root (what the client discovers) | `https://hangar.example.com/repository/<repo>/v3/` |
| Collection archives | `https://hangar.example.com/repository/<repo>/download/<namespace>-<name>-<version>.tar.gz` |

`ansible-galaxy` sends the token as `Authorization: Token <token>`. Hangar
accepts that, `Bearer <token>` and HTTP Basic (a token or password as the
password), so `token`, `username`/`password` and `auth_url` setups all work.

## Repositories

### Hosted

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{
        "name": "ansible-hosted",
        "format": "ansible",
        "type": "hosted",
        "blob_store": "default",
        "config": { "hosted": { "write_policy": "allow_once" } }
      }'
```

- Versions are immutable: publishing a version that exists answers `409`,
  whatever the write policy. Publish a new version instead. `write_policy:
  deny` makes the repository read-only.
- Namespaces and names follow galaxy.ansible.com: lowercase letters, digits
  and `_`, starting with a letter, no `__`, at most 64 characters. Versions
  must be SemVer 2.0.0.
- The archive must be what `ansible-galaxy collection build` produces:
  `<namespace>-<name>-<version>.tar.gz` with `MANIFEST.json` and
  `FILES.json` at its root, naming the same collection and version as the
  file name. `requires_ansible` is read from `meta/runtime.yml`; ansible-core
  2.22 uses it to skip versions that do not support the running version.
- The import finishes during the upload: `ansible-galaxy collection publish`
  sees the task `completed` on its first poll.
- Version lists are generated from the stored versions on every request, so
  deleting a version (UI, REST API, cleanup policy) or quarantining it takes
  effect at once.

### Proxy (galaxy.ansible.com)

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{
        "name": "galaxy",
        "format": "ansible",
        "type": "proxy",
        "blob_store": "default",
        "config": { "proxy": { "remote_url": "https://galaxy.ansible.com/api/", "metadata_ttl": "30m" } }
      }'
```

- `remote_url` is the remote Galaxy server (its API root, or the URL that
  answers with `available_versions`). Another Hangar, galaxy_ng or a private
  Automation Hub work the same way.
- Version lists and version details are cached for `metadata_ttl` (default
  `30m`); while the remote is down the cached copy is served.
- Archives are downloaded on first use from the remote's `download_url`,
  following its redirects (galaxy.ansible.com redirects to its object store),
  verified against the remote's sha256 and cached forever. The remote's
  credentials are only sent to the remote's own host.
- The remote's signatures and `requires_ansible` are passed through.
- A private galaxy_ng or Automation Hub expects `Authorization: Token <token>`:
  use `{"kind": "header", "header_name": "Authorization", "token": "Token <token>"}`
  as the repository's upstream `auth`.
- [Routing rules](routing-rules.md) match `namespace.name`, for example
  `"block": ["acme.*"]` keeps a proxy from serving a public collection that
  shadows an internal namespace.

### Group

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{
        "name": "ansible-group",
        "format": "ansible",
        "type": "group",
        "config": { "group": { "members": ["ansible-hosted", "galaxy"], "write_member": "ansible-hosted" } }
      }'
```

- Version lists merge the members; for a version several members have, the
  first member in the list wins.
- `ansible-galaxy collection publish` to the group stores into
  `write_member`; without one it answers `405`.

## Client

### ansible.cfg

```ini
[galaxy]
server_list = hangar

[galaxy_server.hangar]
url = https://hangar.example.com/repository/ansible-group/
token = <token>
```

Or, without a file (CI):

```bash
export ANSIBLE_GALAXY_SERVER_LIST=hangar
export ANSIBLE_GALAXY_SERVER_HANGAR_URL=https://hangar.example.com/repository/ansible-group/
export ANSIBLE_GALAXY_SERVER_HANGAR_TOKEN="$HANGAR_TOKEN"
```

With only Hangar in `server_list`, every collection, its dependencies
included, comes through the group.

### Install

```bash
ansible-galaxy collection install community.general
ansible-galaxy collection install -r requirements.yml
```

`requirements.yml` needs no `source:`; the configured server is used:

```yaml
collections:
  - name: community.general
    version: ">=9.0.0"
  - name: acme.platform
```

### Publish

```bash
ansible-galaxy collection build
ansible-galaxy collection publish acme-platform-1.4.0.tar.gz --server hangar
```

Publishing needs `repo:<repo>:write`. With a group as the server, the
collection goes to the group's `write_member`.

### Execution environments and CI images

`ansible-builder` and `pip`-based images read the same `ansible.cfg`; pass
the token as a build secret, not a build argument, so it does not end up in
the image history.

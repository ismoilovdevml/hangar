# `ansible` format

Implements **Ansible collections** over the Galaxy v3 API: what
`ansible-galaxy collection install`, `download` and `publish` read and
write. Roles (Galaxy API v1, sources on GitHub) are not served: discovery
lists only `v3`, so `ansible-galaxy role install` reports that the server
lacks API v1.

Client source of truth: ansible-core `lib/ansible/galaxy/api.py`
(`GalaxyAPI`), checked against stable-2.20 and 2.22.

## Routes (relative to `/repository/{repo}/`)

The v3 tree is served twice, under `v3/` and under `api/v3/`, so a client
configured with the repository URL or with the repository URL plus `api/`
works; links in an answer stay under the mount the client used.

| Method | Path | |
|---|---|---|
| GET | `` (repository root) and `api/` | discovery: `{"available_versions":{"v3":"v3/"}}` |
| GET | `v3/` | `{"published": <now>}` |
| GET | `v3/collections/{ns}/{name}/` | collection summary: `href`, `versions_url`, `highest_version`, `created_at`, `updated_at`; `404` without a visible version |
| GET | `v3/collections/{ns}/{name}/versions/?limit=&offset=` | version list, newest SemVer first, `limit` default and maximum 100; `links.first/previous/next/last` are absolute paths; items carry `requires_ansible` |
| GET | `v3/collections/{ns}/{name}/versions/{version}/` | version document: `download_url` (absolute URL), `artifact.sha256`, `metadata.dependencies`, `requires_ansible`, `signatures` |
| POST | `v3/artifacts/collections/` | publish: multipart `file` (`{ns}-{name}-{version}.tar.gz`) and optional `sha256`; `202 {"task": ...}` |
| GET | `v3/imports/collections/{id}/` | the publish's import task, always `completed` (imports are synchronous) |
| GET, HEAD | `download/{ns}-{name}-{version}.tar.gz` | the tarball (`application/gzip`); quarantined `403` |

Errors are the v3 error body
`{"errors":[{"status":"404","code":"not_found","title":"Not Found","detail":"..."}]}`,
which ansible-galaxy prints. `Authorization` may be `Token <token>` (a
server's `token` in `ansible.cfg`), `Bearer <token>` (`auth_url` setups) or
Basic (`username`/`password`, or a token as the password); wrong
credentials answer `401` with that body on every route.

`href`, `versions_url`, `links.*` and `task` are absolute paths and
`download_url` an absolute URL, all built from `server.base_url` (its path
included), because ansible-galaxy joins them to the server URL with
`urljoin` and refuses relative links.

## Storage

- **Hosted**: one component per version (namespace and name of the
  collection, attributes `description`, `authors`, `license`,
  `license_file`, `tags`, `dependencies`, `repository`, `documentation`,
  `homepage`, `issues`, `readme` from `MANIFEST.json` `collection_info`,
  and `requires_ansible` from `meta/runtime.yml` when it states one) and
  one content asset at
  `collections/{ns}/{name}/{ns}-{name}-{version}.tar.gz`. The upload
  streams to the blob store; a declared `sha256` must match it. The tarball
  must be gzip-compressed tar with `MANIFEST.json` and `FILES.json` at its
  root, whose `collection_info` names the namespace, name and version of
  the file name (names `^[a-z][a-z0-9_]{0,63}$` without `__`, versions
  SemVer 2.0). Entries may not be absolute, contain `..`, link outside the
  collection or be device files; reads are bounded (1 GiB uncompressed,
  100000 entries, 4 MiB `MANIFEST.json`, 1 MiB `meta/runtime.yml`), so a
  decompression bomb is refused. Versions are write-once regardless of
  write policy (`409`, build metadata ignored). Every answer is rendered
  from the components, so deletes, cleanup policies and quarantine apply at
  once; quarantined versions are left out of lists and their documents and
  downloads answer `403`.
- **Proxy**: `remote_url` is a Galaxy server or its API root (default
  `https://galaxy.ansible.com/api/`). The v3 path is discovered like
  ansible-galaxy does (`available_versions` of `remote_url`, else of
  `remote_url` + `api/`) and cached at `metadata/api-root.json`. A
  collection's version list is read page by page (Galaxy answers the v3
  path with a redirect to its plugin path; `next` links are followed on the
  remote's own origin only) and cached merged at
  `metadata/{ns}/{name}/versions.json`; version documents at
  `metadata/{ns}/{name}/versions/{version}.json`. Both are refetched after
  `proxy.metadata_ttl` (default 30m) and served stale while the remote
  fails. Version documents keep the remote's `artifact`, `metadata`,
  `requires_ansible`, `signatures` and dates; `href`, `collection.href` and
  `download_url` point at Hangar. Tarballs are fetched from the remote's
  `download_url` (redirects followed; a download host other than the
  remote's is trusted for that request and never gets the remote's
  credentials), verified against `artifact.sha256` (a mismatch is a `502`
  and nothing is cached), cached under the hosted layout forever and
  published with their component as the reading principal.
- **Group**: version lists merge the members in order, the first member
  that has a version winning it with its `requires_ansible` (build metadata
  ignored); version documents and downloads come from the first member, in
  order, that has the version, with links rewritten to the group; publish
  goes to `group.write_member` (hosted ansible), else `405`.

Routing rules match the collection's `namespace.name`, case-insensitive
(`acme.*`, `community.general`).

## Format config

None: any `config.format` key is rejected.

## Tests

- Unit tests (`go test ./internal/formats/ansible/`) use the `coretest`
  fakes and an `httptest` fake Galaxy that redirects like
  galaxy.ansible.com (v3 path to the plugin path, artifact to the content
  app and on to another host).
- Acceptance with the real `ansible-galaxy` against a running server:
  `test/e2e`.

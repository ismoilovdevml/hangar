# MCP registry

Hangar serves MCP registries: catalogs of Model Context Protocol servers
that MCP clients browse and install from. A hosted repository is your own
catalog of internal servers; a proxy caches the official registry
(registry.modelcontextprotocol.io) and, with routing rules, lists only the
servers you approved; a group serves both at one URL. Hangar speaks the
registry API v0.1 of [modelcontextprotocol/registry](https://github.com/modelcontextprotocol/registry),
which `mcp-publisher` publishes to and GitHub Copilot and VS Code read a
private registry with.

A catalog entry is a `server.json`: the server's name, description,
version and the packages (npm, PyPI, OCI images, ...) or remote URLs to
run it from. Hangar stores and serves the catalog; the packages
themselves come from wherever `server.json` points, which can be other
Hangar repositories.

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<token>`: a personal access token (`hgr_...`); publishing needs write
  access.

URLs of a repository `<repo>`:

| Purpose | URL |
|---|---|
| Registry URL for MCP clients | `https://hangar.example.com/repository/<repo>` |
| List servers | `GET .../v0.1/servers?cursor=&limit=&search=&version=latest&updated_since=` |
| Versions of a server | `GET .../v0.1/servers/{namespace}%2F{name}/versions` |
| One version (`latest` allowed) | `GET .../v0.1/servers/{namespace}%2F{name}/versions/{version}` |
| Publish (hosted, or a group with a write member) | `POST .../v0.1/publish` (also `v0/publish`, where `mcp-publisher` posts) |
| Check a `server.json` without publishing | `POST .../v0.1/validate` (`mcp-publisher validate`; no token needed, nothing stored) |

`v0/...` paths are answered as `v0.1/...`. Server names may be URL-encoded
(`io.github.acme%2Fweather`) or not.

## Repositories

```bash
H=https://hangar.example.com
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "mcp-internal", "format": "mcp", "type": "hosted"}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "mcp-official", "format": "mcp", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://registry.modelcontextprotocol.io"},
                  "routing": {"allow": ["io.github.modelcontextprotocol/*", "io.github.github/*"]}}}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "mcp", "format": "mcp", "type": "group",
       "config": {"group": {"members": ["mcp-internal", "mcp-official"], "write_member": "mcp-internal"}}}'
```

- **Hosted** holds your catalog. A published version is not replaced by
  another document (write policy `allow_once`, the default); publishing
  the same document again is accepted. `isLatest` marks the highest
  semantic version of each server.
- **Proxy** lists the official registry page by page and leaves out what
  its [routing rules](routing-rules.md) do not allow: with
  `allow` patterns it is a list of the servers you approved. Each version a client
  reads is cached as a component (the web UI shows what was used) and
  served while the registry is unreachable; lists fall back to the cached
  versions then. A version is trusted for the repository's `metadata_ttl`
  (10 minutes by default), so a deprecation upstream shows within it.
- **Group** lists its members in order: your servers first, then the
  approved public ones. Its cursor names the member, so a client pages
  through all of them. Publishing to the group stores in its write member.

With allow patterns that each start with a fixed prefix
(`io.github.acme/*`), the proxy asks the registry for each prefix with its
search, so a page fills even when the approved servers are a few among
thousands. A pattern that starts with a wildcard makes the proxy read the
registry in order, up to 20 pages per request; the client then gets a
short page and a cursor to go on from.

## Clients

Point an MCP client's registry setting at the repository URL
(`https://hangar.example.com/repository/mcp`): it reads
`v0.1/servers` under it. GitHub Copilot and VS Code read a private
registry from a browser context: Hangar answers the read routes with CORS
headers for any origin and answers their preflight. A client that sends no
token needs the repository's anonymous read
(`config.anonymous_read: true`); the catalog lists servers, not their
packages, which keep their own access control.

```bash
curl -H "Authorization: Bearer <token>" "$H/repository/mcp/v0.1/servers?version=latest"
curl -H "Authorization: Bearer <token>" "$H/repository/mcp/v0.1/servers/io.github.acme%2Fweather/versions/latest"
```

## Publishing

`mcp-publisher` posts `server.json` to `<registry>/v0/publish` with the
token from its token file. Hangar takes a Hangar token there, so write the
file yourself instead of `mcp-publisher login`:

```bash
mkdir -p ~/.config/mcp-publisher
printf '{"token":"%s","method":"none","registry":"%s"}' "<token>" "https://hangar.example.com/repository/mcp" \
  > ~/.config/mcp-publisher/token.json
mcp-publisher publish        # reads ./server.json
```

Or with curl:

```bash
curl -X POST -H "Authorization: Bearer <token>" -H 'Content-Type: application/json' \
  --data-binary @server.json "$H/repository/mcp/v0.1/publish"
```

```json
{
  "$schema": "https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json",
  "name": "uz.acme/weather",
  "title": "Weather",
  "description": "Weather forecasts for our regions",
  "version": "1.2.0",
  "repository": { "url": "https://git.acme.uz/ai/weather-mcp", "source": "gitlab" },
  "packages": [
    { "registryType": "npm", "registryBaseUrl": "https://hangar.example.com/repository/npm/",
      "identifier": "@acme/weather-mcp", "version": "1.2.0", "transport": { "type": "stdio" } }
  ]
}
```

Hangar checks what the registry API requires and answers 422 otherwise:
the name is `namespace/name` in reverse-DNS form, the description has 1 to
100 characters, the version is a version (not a range nor `latest`), and
each package names its `registryType`, `identifier` and `transport`.
Unlike the official registry, Hangar does not verify that you own the
namespace: who may publish is decided by write access to the repository.
`server.json` is stored and served as given, at most 256 KiB.

## Limits

- Status changes (`PATCH .../status`) and deleting through the registry
  API are not offered; delete a version in the web UI or with
  `DELETE /api/v1/components/{id}`. A proxy passes on the registry's own
  status (`deprecated`, `deleted`) in each version's `_meta`.
- A hosted repository lists at most 10,000 versions.
- Hangar does not rewrite the packages a `server.json` names: point
  `registryBaseUrl` at your Hangar repositories yourself to install them
  through Hangar.

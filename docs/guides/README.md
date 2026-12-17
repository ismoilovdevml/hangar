# Hangar user guides

Practical, copy-paste guides for running Hangar and connecting package clients to it.

| Guide | What it covers |
|---|---|
| [Getting started](getting-started.md) | Run the server, create the first administrator and token, create a repository, upload and download a file |
| [Move to Hangar](migrate.md) | Import packages from another registry, pre-warm proxies from lockfiles, switch clients, verify |
| [Hangar for AI agents](ai-agents.md) | Install, token, repositories as code and client settings in five copy-paste steps, for coding agents and assistants |
| [Compared with Nexus, Artifactory and Harbor](../compare/README.md) | Feature tables, when to choose which, and how to move |
| [Self-hosted AI model registry](../use-cases/ai-model-registry.md) | Hugging Face, MLflow and Ollama models with pickle scanning and lineage |
| [Air-gapped registry](../use-cases/air-gapped.md) | Every package a closed network needs, with offline vulnerability scanning |
| [Docker / OCI](docker.md) | `docker login/push/pull`, buildx multi-arch, Helm charts over OCI, cosign |
| [npm](npm.md) | npm, pnpm and yarn: `.npmrc`, `.yarnrc.yml`, publish, dist-tags, deprecate, unpublish |
| [Maven](maven.md) | Maven `settings.xml`, Gradle Kotlin and Groovy DSL, `maven-publish` |
| [PyPI](pypi.md) | pip, uv, poetry and twine |
| [Go modules](go.md) | `GOPROXY`, private modules with `GOPRIVATE` and `.netrc`, publishing module zips, checksum database |
| [NuGet](nuget.md) | `dotnet nuget`, `nuget.config`, push, restore through a group |
| [Helm](helm.md) | `helm repo add`, `helm install`, `helm cm-push` and curl uploads, chart provenance |
| [Cargo](cargo.md) | Sparse registry: `.cargo/config.toml`, `cargo login`, publish, yank, crates.io proxy |
| [Composer](composer.md) | PHP: Packagist proxy, hosted packages uploaded with curl, one group URL in composer.json, auth.json |
| [RubyGems](rubygems.md) | Ruby: rubygems.org proxy, gem push and yank, Bundler and gem install through one group URL |
| [Conda](conda.md) | conda, mamba, micromamba and pixi: hosted channels, conda-forge proxy, rattler-build and curl uploads |
| [Alpine packages (apk)](apk.md) | apk-tools 2 and 3: proxy of Alpine's CDN, hosted repositories with signed indexes, curl uploads |
| [MLflow](mlflow.md) | MLflow artifact store: runs, logged models and registered model versions kept in Hangar |
| [R packages (CRAN)](cran.md) | install.packages, pak, renv and remotes: hosted R repositories, CRAN proxy, curl uploads |
| [Ansible](ansible.md) | Collections: `ansible.cfg` Galaxy servers, `ansible-galaxy collection install` and `publish`, galaxy.ansible.com proxy |
| [Terraform](terraform.md) | Terraform and OpenTofu: providers through the network mirror, modules with version constraints, registry.terraform.io and registry.opentofu.org proxies, signed checksums |
| [MCP registry](mcp.md) | Catalogs of MCP servers: your own, the official registry filtered to approved servers, one URL for GitHub Copilot and VS Code, publishing with mcp-publisher |
| [AI models](ai-models.md) | Hugging Face Hub proxy and hosted repositories (`hf download`, `hf upload`, `transformers`), Ollama models through a registry.ollama.ai proxy, Docker Model Runner and ModelPack artifacts, model facts and license policies |
| [APT](apt.md) | Debian and Ubuntu: signed `InRelease`, deb822 `.sources` with `Signed-By`, `auth.conf.d`, `.deb` upload, Debian/Ubuntu mirror proxy |
| [RPM](rpm.md) | RHEL, Rocky, AlmaLinux, Fedora: `.repo` files with `repo_gpgcheck`, `.rpm` upload, per-directory repodata, Rocky/EPEL mirror proxy |
| [Raw](raw.md) | Arbitrary files with curl and wget, directory listings |
| [Signature policies](signature-policy.md) | Serve Docker images to deployments only when your pipeline signed them with cosign: keys per repository, multi-platform indexes, proxies |
| [Moving between blob stores](move-blob-store.md) | Move repositories to another blob store (disk to S3, bucket to bucket) while clients keep using them |
| [Offline bundles](offline-bundles.md) | Carry packages and images to an air-gapped Hangar: export from a proxy or hosted repository, import with sha256 checks |
| [License policies](license-policy.md) | Keep copyleft or unlicensed packages out: deny and allow lists of SPDX licenses per repository, for uploads and proxied packages |
| [Artifact promotion](promotion.md) | Promote a tested version from dev or staging to prod without rebuilding: zero-copy, Docker signatures included, vulnerability gate, REST API and UI |
| [CI integration](ci.md) | GitLab CI, GitHub Actions, Jenkins and Gitea Actions with tokens |
| [CI OIDC token exchange](ci-oidc.md) | Trusted publishing: GitHub Actions and GitLab CI ID tokens traded for short-lived tokens, trust policies |
| [Command line](cli.md) | `hangar login`, `search`, `promote`, `upload` and `doctor` against a running server |
| [REST API](api.md) | Authentication, common calls, pagination, errors |
| [Configuration as code](config-as-code.md) | `hangar apply` / `diff` / `export`: repositories, blob stores, cleanup policies, roles and proxies from YAML in Git, secrets by reference, `--prune` ownership |
| [Access management](access.md) | Members, service accounts, roles, privileges and token scopes |
| [Routing rules](routing-rules.md) | Dependency confusion: block internal names on public proxies, reserve them for hosted group members |
| [Vulnerability scanning](vulnerabilities.md) | OSV scanning of npm, Maven, PyPI, NuGet, Go and Cargo packages, waivers, quarantine, mirrors |
| [Webhooks](webhooks.md) | Generic JSON, Slack and Teams notifications for publishes, deletes, quarantine, scan findings and repositories; payload, signature verification, retries |
| [Projects](projects.md) | One place per team: repositories by name pattern, viewer, developer and admin members, a storage quota, team admins who add people and create repositories |
| [Single sign-on](sso.md) | OIDC (Keycloak example) and LDAP / Active Directory sign-in, group to role mapping, troubleshooting |

Operators also need [docs/security.md](../security.md) (secret key, hardening,
rate limits) and [docs/operations/monitoring.md](../operations/monitoring.md)
(metrics, logs, tracing).

Formats compiled into the server today: `ansible`, `apk`, `apt`, `cargo`, `composer`, `conda`, `cran`, `docker`, `go`, `helm`, `huggingface`, `maven`, `mcp`, `mlflow`, `npm`, `nuget`, `pypi`, `raw`, `rpm`, `rubygems` and `terraform`
(`GET /api/v1/formats` lists them). Other formats are not supported yet.

## Concepts in one minute

- **Repository**: a named container of one format and one type. Names match
  `^[a-z0-9][a-z0-9-]{1,62}$`.
- **Types**:
  - `hosted`: clients publish into it.
  - `proxy`: fetches from a remote registry on demand and caches what it fetched.
  - `group`: an ordered list of repositories of the same format behind one URL.
    Reads try the members in order. Docker, npm, Maven, PyPI, NuGet, Go, Cargo, Helm, Composer,
    RubyGems, Ansible, MCP, APT and RPM groups can forward writes to one hosted member
    (`write_member`); raw, Conda, Terraform and Hugging Face groups are read-only.
- **URLs**: every format except Docker is served at
  `<base_url>/repository/<repo>/...`. Docker/OCI is served at `<base_url>/v2/`,
  and the first path segment of the image name selects the repository; a Docker
  repository can also get its own host name or port (a connector, see
  [docker.md](docker.md#connectors-own-host-or-port)).
- **Credentials**: every client authenticates with HTTP Basic (any username plus a
  personal access token as the password) or `Authorization: Bearer <token>`.
  Tokens start with `hgr_`.
- **Quotas**: a hosted repository can cap its stored size
  (`config.hosted.quota_bytes`, **Storage quota** in the settings). An upload
  that would take it over is refused with `507` and code `quota_exceeded`
  (Docker clients see `DENIED`); replacing a file with a smaller one and
  deleting always work. Proxies and groups have no quota.
- **`server.base_url`** (`HANGAR_SERVER_BASE_URL`) must be the URL clients use.
  Every absolute link Hangar generates is built from it: npm tarball URLs, PyPI
  file links, the Docker token realm, NuGet resource URLs.

## Things that apply to every proxy repository

- Proxy repositories cannot reach loopback, private, link-local or cloud metadata
  addresses by default. To proxy an internal server, list it in
  `http.allow_private_networks` (`HANGAR_HTTP_ALLOW_PRIVATE_NETWORKS`, comma-separated
  CIDRs, IPs, host names or `.domain` suffixes).
- A corporate outbound proxy is configured once in `http.proxy` (`HANGAR_HTTP_PROXY`)
  and inherited by every proxy repository; see `hangar.example.yaml`.
- Common proxy settings in `config.proxy`:

  | Key | Meaning |
  |---|---|
  | `remote_url` | upstream base URL (required) |
  | `metadata_ttl`, `content_ttl`, `negative_cache_ttl` | cache lifetimes, Go durations such as `30m`, `24h` |
  | `auth` | upstream credentials: `{"kind": "basic", "username": "...", "password": "..."}`, `{"kind": "bearer", "token": "..."}` or `{"kind": "header", "header_name": "...", "token": "..."}` |
  | `related_hosts` | other hosts the remote links to (file CDNs, API hosts) that may be fetched on its behalf: host names, `host:port` or `.domain` suffixes; the remote's credentials are never sent there |
  | `offline` | `true`: never contact the remote, serve only cached content (stale included), answer 404 for the rest |
  | `max_concurrent_requests` | cap on requests in flight to the remote (`0` = unlimited) |
  | `http` | per-remote outbound settings: `proxy`, `ca_bundle`, timeouts, connection limits |

- Upstream credentials (`auth`, or a password inside `remote_url`) are encrypted
  with the server's secret key and never returned by the API. Set
  `HANGAR_SECRET_KEY` (`openssl rand -base64 32`, same value on every node) before
  adding them: without it, saving a repository that carries a credential answers
  `501`. See [docs/security.md](../security.md).
- When a remote answers `429`, Hangar passes it on (with `Retry-After`) for content
  it has not cached and keeps serving what it has.
- `POST /api/v1/repositories/<name>/cache:invalidate` makes a proxy forget
  remembered 404s and rate limits so the next request asks the remote again;
  cached content is kept.
- Group members are merged. If a proxy member serves a public package with the
  same name as one of your internal packages, clients may resolve the public one
  (for example a higher version). Add [routing rules](routing-rules.md): block
  internal names on the public proxy and reserve them for the hosted member.

## Browsing

**Packages** in the web UI is a tree of every repository you can read. Expand a
repository to see what clients consume: folders (npm scopes, Maven groupId
segments, image paths, module paths) lead down to packages, and a package opens
to its versions, newest first. apt and rpm list their packages by name. A raw
repository's files are its content, so its tree shows directories and files.

The files a repository stores (tarballs, manifests, Docker `manifests` and
`blobs`, index documents) are on the repository's **Files** view, folder by
folder in client paths:

| Format | Files |
|---|---|
| npm | scope, package, then the package's files (tarballs, manifests) |
| Maven | groupId segments, artifactId, version, files |
| NuGet | package id, version, `.nupkg` / `.nuspec` |
| PyPI | project, files |
| Go | module path segments, module, `@v`, version, `.info` / `.mod` / `.zip` |
| Cargo | crate, version, `.crate` |
| Composer | `dists`, vendor, package, version, archive |
| RubyGems | `gems`, the gem files |
| Conda | subdir (`noarch`, `linux-64`...), the package files |
| CRAN | `src/contrib` and `bin/.../contrib/<R x.y>`, the package files |
| Ansible | `collections`, namespace, collection, `.tar.gz` |
| Terraform | `providers`, hostname, namespace, type, version, `.zip`; `v1/modules`, namespace, name, system, `.tar.gz` |
| Docker | image path, then `manifests` (tags and digests) and `blobs` |
| Hugging Face | `models` or `datasets`, org, name, commit, files |
| MCP | `servers`, namespace, server, version, `server.json` |
| Helm | chart, version, `.tgz` / `.prov` |
| raw | directories and files |

A group shows the merged content of the members you can read; each entry names
the member that holds it. The tree is keyboard navigable (arrow keys, Home, End,
Enter), loads folders on demand, and the selection is part of the URL, so a link
opens the same node.

Selecting a package or version shows its README (rendered from the package's own
files; links and images are restricted), licences, downloads, vulnerability
status, its versions and files, the repositories that hold it, and the client
commands to install it. Selecting a file shows its path, size, checksums, dates,
and, in a proxy, that it is a cached copy. A Docker version's size and its
**Layers** tab come from the image manifest (a multi-platform index is sized by
its linux/amd64 image). **Delete version**, **Delete package** (every version,
on the Versions tab) and **Delete file** need `repo:<name>:delete`; all are
audited and release the files' blobs for compaction. Docker layers and
manifests are shared by tags, so they are deleted with their version, never one
file at a time.

The same data is in the REST API: `GET /api/v1/repositories/<name>/browse?path=<folder>`
(direct children, cursor-paged; `view=packages` gives the tree, the default
`view=files` the stored files), `GET|DELETE /api/v1/assets/<id>` and
`GET /api/v1/components/<id>/info` (README, licences, keywords).

## Plain HTTP

Hangar's listener speaks plain HTTP; terminate TLS in a reverse proxy or load
balancer and set `server.base_url` to the `https://` URL. List the proxy in
`server.trusted_proxies` so `X-Forwarded-*` headers are honoured (HSTS is then
sent on HTTPS requests). Every guide notes the extra client flag needed when you
test against an `http://` URL.

See also: [docs/FORMATS.md](../FORMATS.md) (protocol details per format) and
[api/openapi.yaml](../../api/openapi.yaml) (full REST reference).

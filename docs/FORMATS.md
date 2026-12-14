# Formats — protocols and acceptance tests

Each format lives in `internal/formats/<name>/` and has an e2e test in
`test/e2e/<name>_test.go` that drives the **real client** in a container against a
running Hangar. A format is done only when its whole checklist passes for hosted,
proxy and group repositories.

## Docker / OCI (`docker`) — milestone M1
- Spec: OCI Distribution Spec — https://github.com/opencontainers/distribution-spec/blob/main/spec.md
- Token auth flow: https://distribution.github.io/distribution/spec/auth/token/
- Image/index manifests: https://github.com/opencontainers/image-spec
- Must support: `/v2/` ping + `WWW-Authenticate`, blob HEAD/GET, chunked & monolithic uploads,
  cross-repo mount, manifests by tag and digest (image manifest, index, Docker v2 schema 2),
  tag list with pagination, delete by digest, referrers API (cosign signatures, SBOM attestations),
  `_catalog` (filtered by RBAC). Proxy: Docker Hub token dance, `library/` prefix, rate-limit headers.
- Acceptance: `docker login/push/pull`, multi-arch `docker buildx --push`, `crane copy`,
  `cosign sign/verify`, `helm push oci://` (OCI charts), pull through `dockerhub-proxy`.
- AI models as OCI artifacts (Ollama, Docker Model Runner, CNCF ModelPack): a tagged model gets a
  `model` attribute from its manifest and config; byte ranges of uncached proxy blobs come from the
  remote while the blob is cached once in the background; Ollama gets a `Location` on blob GETs.
  `docker.challenge: basic` for Docker Model Runner on private networks.
  Acceptance: `ollama pull` through a registry.ollama.ai proxy on a connector port ([guide](guides/ai-models.md)).

## npm (`npm`) — M1
- Registry API: https://github.com/npm/registry/blob/main/docs/REGISTRY-API.md
- Package metadata (packuments): https://github.com/npm/registry/blob/main/docs/responses/package-metadata.md
- Must support: packument (full + abbreviated `application/vnd.npm.install-v1+json`), tarball GET,
  `npm publish` (PUT), dist-tags, scoped packages, `npm login` / `npm whoami`, deprecate, unpublish
  (policy), audit endpoint passthrough/answer from own findings.
- Proxy: rewrite tarball URLs in packuments to Hangar; metadata TTL.
- Acceptance: `npm publish`, `npm install`, `pnpm install`, `yarn install` (berry) through group.

## Maven (`maven`) — M1
- Layout: https://maven.apache.org/repository/layout.html
- Metadata: https://maven.apache.org/ref/3.9.6/maven-repository-metadata/repository-metadata.html
- Must support: GAV paths, `maven-metadata.xml` generation (release & snapshot), checksums
  (.md5 .sha1 .sha256 .sha512), signatures (.asc), version policy release/snapshot/mixed,
  timestamped snapshots, redeploy policy.
- Acceptance: `mvn deploy`, `mvn install` via group, `gradle publish`, `gradle build` resolving through proxy.

## PyPI (`pypi`) — M2
- Simple API: https://packaging.python.org/en/latest/specifications/simple-repository-api/ (PEP 503 + JSON PEP 691)
- Upload API (legacy): https://warehouse.pypa.io/api-reference/legacy.html
- Must support: name normalisation, `data-requires-python`, hashes in links, yanked, `twine upload`.
- Acceptance: `twine upload`, `pip install`, `uv pip install`, `poetry` resolving via group.

## Go (`go`) — M2
- GOPROXY protocol: https://go.dev/ref/mod#goproxy-protocol
- Must support: `/@v/list`, `.info`, `.mod`, `.zip`, `/@latest`; proxy to proxy.golang.org; sumdb passthrough.
- Acceptance: `GOPROXY=… go mod download`, private module publish via upload API.

## Helm (`helm`) — M2
- Chart repo: https://helm.sh/docs/topics/chart_repository/ — `index.yaml` generation, `.tgz` upload.
- OCI charts are covered by the docker format.
- Acceptance: `helm repo add`, `helm install`, `helm cm-push` compatible upload.
- Supports: hosted upload (`POST api/charts`, `PUT <name>-<version>.tgz`), provenance (`.prov`), delete, ChartMuseum read API, generated and cached `index.yaml` with relative URLs.
- Proxy: upstream `index.yaml` cached for `metadata_ttl`, chart URLs rewritten through Hangar, archives cached forever and checked against the index digest.
- Group: merged `index.yaml`, first member wins per name and version; uploads go to `write_member`.

## NuGet (`nuget`) — M3
- V3 protocol: https://learn.microsoft.com/en-us/nuget/api/overview — service index, package content, registration, push.
- Acceptance: `dotnet nuget push`, `dotnet restore`.

## Cargo (`cargo`) — M3
- Sparse registry: https://doc.rust-lang.org/cargo/reference/registry-index.html#sparse-protocol
- Web API: https://doc.rust-lang.org/cargo/reference/registry-web-api.html
- Must support: `config.json` (`dl`, `api`, `auth-required`), index files at `1/`, `2/`, `3/{c}/`,
  `{ab}/{cd}/` with ETag / Last-Modified, publish framing (u32 JSON + u32 `.crate`), yank/unyank,
  download, search, owners list; raw-token and Bearer `Authorization`.
  Proxy: crates.io index (TTL) and `.crate` (forever, cksum-verified), `dl` rewritten to Hangar.
- Acceptance: `cargo publish`, `cargo build` with sparse index.

## Composer (`composer`)
- Composer repository, version 2: https://getcomposer.org/doc/05-repositories.md#composer
  (`packages.json` with `metadata-url`, `p2/{vendor}/{package}.json` and `~dev.json`, minified metadata
  `composer/2.0` read from remotes, served expanded).
- Auth: HTTP Basic from auth.json `http-basic`, or Bearer.
- Hosted: zip upload at `PUT packages/upload/{vendor}/{package}/{version}` (the Nexus path), composer.json
  at the root or in the only top directory; sha1 as `shasum` and dist reference; one archive path per
  version, so `allow_once` refuses other bytes. A repository of hosted packages lists
  `available-packages`.
- Proxy: repo.packagist.org; metadata for `metadata_ttl`, stale while the remote fails; archives from the
  metadata's dist URLs (GitHub API zipballs from codeload.github.com), cached forever.
- Group: versions merged, first member wins; uploads to the write member.
- Acceptance: `composer install` of a package uploaded through a group and of psr/log and symfony/console
  (with dependencies) from Packagist through the group's proxy member; a second install with empty caches.


## RubyGems (`rubygems`)
- Compact index: https://guides.rubygems.org/rubygems-org-compact-index-api/ (`versions` with each gem's
  info MD5, `info/{gem}` with dependencies, sha256 checksums and required Ruby and RubyGems, `names`);
  generated files served in full with an ETag (a Range request of `versions` gets all of it).
- Auth: `gem push`/`gem yank` send the API key as is (`GEM_HOST_API_KEY`: a token, or `user:token`);
  Bundler and gem install use HTTP Basic from the source URL or Bundler's config.
- Hosted: `POST api/v1/gems` (the .gem body; name, version, platform and dependencies from its
  `metadata.gz`), `DELETE api/v1/gems/yank`; one file per version and platform, `allow_once` refuses other bytes.
- Proxy: rubygems.org; index files for `metadata_ttl`, stale while the remote fails; gems checked against the
  info file's sha256, cached forever; quick gemspecs and `specs.4.8.gz` passed through.
- Quick gemspecs (`quick/Marshal.4.8/{gem}.gemspec.rz`, which gem install reads): hosted repositories write them
  from the gem's metadata (Ruby Marshal of a Gem::Specification, zlib), groups answer from their first member.
- Group: info files merged (first member wins for a version), `versions` built from the proxy's and the
  hosted gems; pushes and yanks to the write member.
- Acceptance: `gem push` through a group, `bundle install` of the pushed gem and of rack from rubygems.org
  through the group, `gem install` from the group, `gem yank`.

## Conda (`conda`)
- Channels as conda, mamba, micromamba and pixi read them (https://docs.conda.io/projects/conda-build/en/stable/concepts/generating-index.html):
  `{subdir}/repodata.json` (`packages` for `.tar.bz2`, `packages.conda` for `.conda`, records from each package's
  `info/index.json` with md5, sha256 and size), `{subdir}/{name}-{version}-{build}.conda|.tar.bz2`.
- Auth: HTTP Basic from the channel URL (conda, mamba) or the client's auth store (`pixi auth login`), or a bearer token.
- Hosted: `PUT {subdir}/{file}` (rattler-build upload artifactory, curl -T); `info/index.json` read from the package
  (`.conda`: zip with `info-*.tar.zst`; `.tar.bz2`) must match the file name and subdir. One component per name and
  version, one file per build; `allow_once` refuses other bytes. `repodata.json` generated per subdir, quarantined
  versions left out; an empty document for a subdir without packages.
- Proxy: conda.anaconda.org/conda-forge (any channel URL); `repodata.json`, `.zst`, `.bz2`, `current_repodata.json`
  and `channeldata.json` for `metadata_ttl`, stale while the remote fails; packages checked against their own
  `info/index.json` and cached forever. Sharded repodata and JLAP answer 404 (clients fall back).
- Groups: not offered; clients combine channels in order.
- Acceptance: a `.conda` uploaded with `rattler-build upload artifactory`, installed with its dependency from
  conda-forge through a proxy by `micromamba create` and by `pixi install`.

## MCP registry (`mcp`)
- Registry API v0.1 of github.com/modelcontextprotocol/registry (`docs/reference/api/openapi.yaml`):
  `GET v0.1/servers` (cursor, limit up to 100, search, version=latest, updated_since), `GET
  v0.1/servers/{name}/versions[/{version}]` (`latest` allowed, the name URL-encoded or not), `POST
  v0.1/publish`; `v0/...` answered the same (mcp-publisher posts to `v0/publish`). Answers `{"error": ...}`.
- Hosted: a `server.json` per version, checked as the API's ServerDetail (name pattern, description length,
  no version ranges, packages with registryType, identifier and transport; 422 otherwise); `_meta` with
  `status`, `publishedAt`, `updatedAt`, `isLatest` (highest semantic version).
- Proxy: registry.modelcontextprotocol.io; lists filtered by routing rules, read per allow-pattern prefix
  through the registry's search, or in order up to 20 pages; each version read cached as a component for
  `metadata_ttl`, stale while the remote fails; lists fall back to cached versions.
- Group: members listed in order behind one cursor; publishing to the write member.
- CORS on reads (any origin) and preflight, as GitHub Copilot and VS Code need of a private registry.
- Acceptance: publishing what mcp-publisher sends, and the proxy against the real official registry with
  allow rules (8 approved servers listed out of thousands, search, versions, a disallowed server 404),
  then the group listing the hosted server before them.

## Ansible (`ansible`)
- Galaxy v3 API as ansible-core's `ansible-galaxy` uses it (`lib/ansible/galaxy/api.py`): discovery
  (`available_versions` at the server URL or `<url>/api/`), collection summary, paginated version list
  (`links.next` as absolute paths), version document (`download_url`, `artifact.sha256`,
  `metadata.dependencies`, `signatures`, `requires_ansible`), multipart publish
  (`POST v3/artifacts/collections/`) and the import task it returns. Collections only; roles (API v1) are
  not served.
- `Authorization: Token <token>` (what `ansible-galaxy` sends), `Bearer` and Basic.
- Supports: hosted publish of `ansible-galaxy collection build` archives (`MANIFEST.json`, `FILES.json`,
  name and version checked against the file name, write-once versions), version lists generated from the
  stored versions, quarantine.
- Proxy: remote API root discovered, version lists and documents cached for `metadata_ttl`, archives
  downloaded through the remote's redirects, sha256-verified and cached forever; `download_url` rewritten to
  Hangar; signatures and `requires_ansible` passed through.
- Group: version lists merged, first member wins per version; publish goes to `write_member`.
- Acceptance: `ansible-galaxy collection publish`, `ansible-galaxy collection install` (with a dependency
  only the galaxy.ansible.com proxy has) through a group, refusal without a token.

## Terraform (`terraform`)
- Provider network mirror protocol: https://developer.hashicorp.com/terraform/internals/provider-network-mirror-protocol
  (`<hostname>/<namespace>/<type>/index.json`, `<version>.json` with `zh:` hashes, archive URLs).
- Module registry protocol: https://developer.hashicorp.com/terraform/internals/module-registry-protocol
  (`versions`, `download` answering 204 with `X-Terraform-Get`), service discovery at
  `/.well-known/terraform.json` (`modules.v1`), addresses `<host>/<repo>__<namespace>/<name>/<system>`.
- `Authorization: Bearer <token>` (what the CLI configuration's `credentials` block sends) and Basic.
  Archive URLs of a repository without anonymous read are signed for the caller (15 minutes, HMAC),
  because Terraform downloads archives without credentials.
- Supports: hosted uploads (provider zips per platform by PUT, module `.tar.gz` checked to stay inside
  the module directory and to hold `.tf` files), quarantine.
- Proxy (providers): registry.terraform.io or registry.opentofu.org through the provider registry
  protocol; versions cached for `metadata_ttl`; each version's archives checked against `SHA256SUMS`,
  whose GPG signature is verified with the registry's keys (fail closed); archives cached forever.
  Modules are not proxied.
- Group: versions merged, first member wins per version and archive.
- Acceptance: `terraform init` and `tofu init` installing a hosted module and providers from a hosted
  repository and from both public registries through a group.

## Hugging Face (`huggingface`)
- Hub API as huggingface_hub uses it: `api/{models,datasets}/{id}[/revision/{rev}]` (with
  `?blobs=true`), `api/{models,datasets}/{id}/tree/{rev}[/{path}]`, and HEAD/GET
  `[datasets/]{id}/resolve/{rev}/{file}` with `X-Repo-Commit`, `ETag`, `X-Linked-Etag`, `X-Linked-Size`.
- Hosted: the upload flow of huggingface_hub (`api/repos/create`, `api/whoami-v2`,
  `api/{kind}/{id}/preupload/{rev}`, the LFS batch API with signed upload URLs, NDJSON
  `api/{kind}/{id}/commit/{rev}` with `file`, `lfsFile`, `deletedFile`, `deletedFolder`); a commit is a
  version holding all its files, refused on a stale parent; content must be uploaded to the repository
  or be in the parent. Xet uploads (hf_xet, the default): `xet-write-token` gives a repository-scoped
  CAS endpoint (`_xet/v1/xorbs`, `_xet/v1/shards`; upload grants, `/v2/shards` and global dedup answer
  404); each file of a shard is rebuilt from its chunks (none, LZ4, byte grouping + LZ4) and checked
  against its sha256. Downloads stay HTTP. No groups.
- Proxy: revisions resolved to commits (branch or tag for `metadata_ttl`, commits forever, stale
  served when the Hub is down); files cached per commit, checked against the listed size and the LFS
  sha256; downloads from the Hub's CDN hosts. Xet is not offered, so clients download over HTTP.
  The Hub's pipeline tag, library, gating, tags and license are kept on the version.
- Acceptance: `hf download` and `huggingface_hub.snapshot_download` through the proxy, a second client
  served from the cache; `hf upload`, `upload_folder` with a deletion, and downloads by branch and by
  commit from a hosted repository.

## APT (`apt`) — M3
- Debian repository format: https://wiki.debian.org/DebianRepository/Format — Release/InRelease (GPG-signed), Packages(.gz).
- Must support: `.deb` upload (control from `control.tar.{gz,xz,zst}`), pool layout, Packages/.gz/.xz per
  distribution, component and architecture (`Architecture: all` in every architecture), Release with
  MD5Sum/SHA1/SHA256/SHA512, InRelease and Release.gpg signed with the repository key (`public.key`,
  `public.gpg`). Proxy: Release files passed through unchanged, metadata TTL, by-hash and pool cached forever.
  Groups merge hosted and proxy members (a proxy only with `remote_keys`, after verifying the remote's
  signature) and are re-signed with the group key.
- Acceptance: `apt-get update && apt-get install` from hosted + proxy of deb.debian.org.

## RPM (`rpm`) — M3
- createrepo repodata: `repomd.xml`, `primary.xml.gz`, `filelists.xml.gz`, `other.xml.gz` (sha256).
- Must support: `.rpm` upload with the header parsed (dependencies, files, changelog, `rpm:header-range`),
  regenerated repodata, `repomd.xml.asc` for `repo_gpgcheck=1`, optional per-directory layout
  (`repodata_depth`). Proxy: `repomd.xml` (and signature) with a TTL, content-hashed repodata and packages
  forever. Groups merge hosted and proxy members (a proxy only with `remote_keys`, after verifying the
  remote's `repomd.xml.asc`); repomd.xml is re-signed with the group key.
- Acceptance: `dnf install` from hosted + proxy of a Rocky Linux mirror.

## Raw (`raw`) — M1
- Plain PUT/GET/DELETE of arbitrary paths, directory listing HTML/JSON.
- Acceptance: `curl --upload-file`, `curl -O`, `wget`.

# Move to Hangar

Moving a team from another package registry takes four steps:

1. **Import** the packages you published yourself into hosted repositories.
2. **Pre-warm** the proxy repositories with what your builds download, so the
   first day's builds do not all go to the internet at once.
3. **Switch** the clients to Hangar.
4. **Verify** that builds resolve everything from Hangar.

Steps 1 and 2 are two task types of the task runtime (**Scheduled tasks**):
`repository_import` and `proxy_prewarm`. They read the source with the
format's own client protocol, so they work with any registry that speaks it:
another self-hosted registry, the package registries of GitLab or GitHub, or
a public registry. They write through Hangar's own client protocols, so every
imported version goes through the same checks, write policy, metadata,
scanning, audit and events as a client upload.

Runs show progress and a log on the task page, can be stopped, and resume
from a checkpoint after a restart or a node failure (another node takes the
run over). Running a task again copies only what is missing.

## From Nexus Repository: plan the repositories

`hangar plan-migration` reads a Nexus Repository 3 server's repositories and
writes the Hangar repositories that replace them, and one import task per
hosted repository:

```sh
echo "$NEXUS_PASSWORD" | hangar plan-migration --from nexus \
  --url https://nexus.example.com --username mover --password-stdin -o nexus-move
hangar apply -f nexus-move/repositories.yaml      # review it first
```

- `repositories.yaml` holds a `Repository` document per Nexus repository of a
  format Hangar has (maven2, npm, pypi, nuget, docker, helm, go, cargo, apt,
  yum → rpm, raw, composer, rubygems, conda, r → cran, terraform,
  huggingface, ansible): hosted with its write policy, proxy with its remote URL
  and metadata age, group with the members that move; Maven version and
  layout policies carry over. Names are made valid for Hangar
  (`NPM_Internal` → `npm-internal`); every document is labelled
  `migrated-from: nexus`.
- Repositories of other formats, proxies whose remote the API does not show
  (Nexus before 3.27), and groups none of whose members move are listed as
  skipped.
- Proxy credentials, connectors (Docker ports) and cleanup policies are not
  read: set them on the Hangar side.
- `import-tasks.json` lists a `repository_import` task per hosted repository
  with the Nexus repository URL as the source; fill in the credentials and
  create them as in step 1.

The user needs read access to the repository settings
(`nx-repository-admin-*-*-read`).

## From JFrog Artifactory

```sh
echo "$ARTIFACTORY_TOKEN" | hangar plan-migration --from artifactory \
  --url https://acme.jfrog.io/artifactory --username mover --password-stdin -o artifactory-move
```

- Local and federated repositories become hosted ones, remote repositories
  proxies with their URL, virtual repositories groups with their members and
  default deployment repository as the write member.
- Package types: Maven, Gradle, Ivy and sbt (Maven repositories; Ivy and sbt
  with `layout_policy: permissive`), npm, PyPI, NuGet, Docker, Helm, Go,
  Cargo, Debian (apt), RPM, generic (raw), Composer, Gems (rubygems), Conda,
  CRAN, Terraform, Hugging Face, Ansible and OCI (also Helm OCI: Docker
  repositories); others are listed as skipped, and so
  are Conda, CRAN and Hugging Face virtual repositories (Hangar has no groups for
  them).
- A remote's URL and a virtual's members come from
  `/api/repositories/<key>`, which needs an administrator or a user who may
  manage the repository; the repositories it cannot read, and remotes whose
  URL it does not show, are skipped with the reason (never proxied to
  Artifactory itself).
- The free editions (Artifactory OSS, JFrog Container Registry) answer that
  API only in Pro: remotes are planned from the repository list, which shows
  their remote URL there, and virtual repositories are skipped (create those
  groups by hand).
- Local Maven repositories are imported whole, artifact by artifact, from
  Artifactory's directory listings.
- The import tasks read each local repository at the URL its clients use
  (`/api/npm/<key>`, `/api/docker/<key>`, ...). The password may be an
  access token; without `--username` it is sent as a bearer token.

## From Harbor

```sh
echo "$HARBOR_PASSWORD" | hangar plan-migration --from harbor \
  --url https://harbor.example.com --username 'robot$mover' --password-stdin -o harbor-move
```

Every project becomes a Docker repository of the same name: a proxy-cache
project a Docker proxy of its registry endpoint (Docker Hub's becomes
`https://registry-1.docker.io`), the others hosted (public projects with
anonymous read). Each hosted project's import task reads the registry with
the filter `<project>/*` and `strip_prefix: <project>/`, so
`harbor.example.com/team-a/app:1.4` becomes
`hangar.example.com/team-a/app:1.4` (the repository `team-a`, the image
`app`). The filter needs the registry's catalog (`/v2/_catalog`), which
Harbor serves to administrators: run the import as one, or list the images
instead of the pattern.

## From GitLab

```sh
echo "$GITLAB_TOKEN" | hangar plan-migration --from gitlab \
  --url https://gitlab.example.com --username mover --password-stdin -o gitlab-move
```

GitLab keeps packages and images per project. The plan reads the projects
the token may see (every project for an administrator, otherwise the
projects its user is a member of) and makes, per project:

- one hosted repository per package format it holds, named after the
  project: `acme/backend`'s npm packages go to `acme-backend-npm`, its Maven
  packages to `acme-backend-maven`. Formats: Maven, npm, PyPI, NuGet, Helm
  (the `stable` channel), generic (raw), Go, Composer, RubyGems, Terraform
  modules, Debian and RPM; Conan and ML model packages are listed as skipped.
- one hosted Docker repository for its container images
  (`acme-backend-docker`), with the namespace removed from image names:
  `registry.gitlab.example.com/acme/backend/worker:5` becomes
  `hangar.example.com/acme-backend-docker/backend/worker:5`.

GitLab's registries cannot list their packages, so each import task names
them exactly, as the API lists them (generic packages by file). Maven, npm,
PyPI, NuGet, Helm, generic, Go and container images are imported;
Composer, RubyGems, Terraform, Debian and RPM repositories are created
without an import task. Packages GitLab is still processing are left out.

The token needs `read_api` (and `read_registry` for images). The import
tasks take it as the password with any user name, except npm's, which take
it as `token`: GitLab's npm registry accepts a bearer token only. Maven
packages are found by their `maven-metadata.xml`, which `mvn deploy` and
Gradle upload.

## Before you start

- Create the hosted, proxy and group repositories first (see the format
  guides). An import goes into a **hosted** repository; pre-warming fills a
  **proxy** or a **group** (whose proxy members fill their caches).
- Creating or running these tasks needs `system:tasks:write` **and**
  `repo:<repository>:write` on the target repository.
- Source credentials are sealed with `security.secret_key` like proxy
  credentials; without a key, tasks with credentials are refused (`501`).
  Responses never return them; leave them empty when you edit a task to keep
  the stored ones.
- The source URL must pass the same outbound address policy as proxy remotes.
  A registry on a private network needs `http.allow_private_networks`
  (see [docs/security.md](../security.md)). The server-wide outbound proxy and
  CA settings apply.

## Zero downtime: the old registry behind Hangar while it moves

A registry of several terabytes does not move in a night. Put the old
registry behind Hangar first, switch the clients on day one, and let the
content move while everything keeps working:

1. **A proxy of the old registry.** For each hosted repository of the old
   registry, a Hangar proxy whose remote is that repository's URL, with a
   service account's credentials (**Upstream credentials and connection**)
   and content cached for ever (content TTL `0`).
2. **One group per format** with, in order: the new hosted repository, the
   proxy of the old one, and the public proxies (Maven Central, npmjs...).
   Give the group a write member, the new hosted repository, where the format
   publishes through groups (Maven, npm, Docker, Cargo...): from now on CI
   publishes to Hangar.
3. **Switch the clients** to the group (below). Every version a build fetches
   from the old registry is cached in Hangar as it is used: the hot set moves
   first, by itself.
4. **Copy what is used** into the new hosted repository with a scheduled
   *Proxy copy* task (**Tasks → New task → Maintenance → Proxy copy**): each
   run promotes every version the proxy has cached that the hosted repository
   does not hold yet. Within one blob store nothing is copied but rows; the
   hosted repository then answers before the proxy in the group.

   ```json
   {
     "name": "copy-nexus-npm", "type": "proxy_copy", "schedule": "*/30 * * * *",
     "config": { "source": "npm-nexus", "target": "npm-hosted", "limit": 5000 }
   }
   ```

   `limit` bounds the versions copied per run; `max_severity` and
   `require_scan` hold back versions with open findings, as for a promotion.
   Quarantined versions and versions the target's license policy refuses are
   skipped and listed in the run's log.
5. **Import the rest** with the import task into the new hosted repository
   (next section), in the background; schedule it to pick up anything still
   published to the old registry.
6. When the import and the copy have nothing left to do, remove the old
   registry's proxy from the group and retire the old registry.

## 1. Import hosted packages

**Scheduled tasks → New task → Import packages** (or **Import** on a hosted
repository's page). Give a name, the hosted repository, the source URL,
optional credentials and filters, then **Create and run**.

| Format | Source URL | Lists packages with | Notes |
|---|---|---|---|
| npm | registry URL (`https://old.example.com/repository/npm/`) | `/-/all`, else `/-/v1/search` | full packument per package; dist-tags, deprecations and publish times carried over |
| NuGet | V3 service index (`.../index.json`) or a V2 feed | V3 search service | registration pages give dates, hashes and listing state; unlisted versions stay unlisted; V2 `FindPackagesById()` when there is no V3 index |
| Maven | repository root | HTML directory listings (crawled from the groups your patterns name) | names are `groupId:artifactId`; without listings, name artifacts exactly and files come from the POM (`.pom`, main artifact, `-sources`, `-javadoc`, `.module`, `.asc`); timestamped snapshots from the version metadata |
| PyPI | simple index (`.../simple/`) | the simple index root (PEP 503 or 691) | every file of a version with its sha256; core metadata from the wheel or sdist; yanked releases stay yanked |
| Go | a GOPROXY | — (the protocol has no listing) | name modules exactly; `.info` keeps the source's `Time` |
| Cargo | sparse index (`sparse+https://...`) | the index's web API search, when `config.json` names one | publish metadata from the index entry and the crate's `Cargo.toml`; yanked versions stay yanked |
| Helm | chart repository URL | `index.yaml` | provenance files copied when the source has them |
| Docker | registry root (`https://registry.example.com`) | `/v2/_catalog` | every platform of a multi-arch image, blobs first; token authentication answered with the source credentials |
| raw | base URL | HTML directory listings | list paths (and directories ending in `/`) under **More options → Files** |
| APT | archive root (with `dists/` and `pool/`) | `Packages` of the suite, components and architectures | suite, components and architectures under **More options** |
| RPM | repository directory (holding `repodata/`) | primary metadata | packages keep their location |

Filters:

- **Packages**: exact names, or patterns with `*` and `?` (`@acme/*`,
  `com.acme.*:*`, `team/*`). An empty list means everything the source lists.
- **Versions**: a range (`>=1.2 <2`, `^1.4`, `~1.2`, `~=2.1`, joined with
  `||`) or glob patterns (`1.*`, `v2.*`, handy for Docker tags).
- **Newest per package**: keep only the newest N versions.
- **Pre-releases**: off by default.
- **More options**: exclusions, requests per second to the source (default
  10) and how many packages are copied at once (default 4).

What happens with each version:

- not in the repository: copied (`imported`), with the source's publish date
  where the source has one;
- present with identical content: `skipped`;
- present with other content: a `conflict`, reported on the run and left as
  it is.

A run that had failures ends as failed with the list of what failed; run it
again to retry them.

Through the API:

```bash
curl -X POST https://hangar.example.com/api/v1/tasks \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' -d '{
    "name": "import-npm",
    "type": "repository_import",
    "config": {
      "repository": "npm-hosted",
      "source": { "url": "https://old.example.com/repository/npm-hosted/", "username": "mover", "password": "..." },
      "packages": ["@acme/*"],
      "latest": 20
    }
  }'
curl -X POST -H "Authorization: Bearer $HANGAR_TOKEN" https://hangar.example.com/api/v1/tasks/import-npm/run
```

The result of a run (`GET /api/v1/tasks/import-npm/runs/{run_id}`, field
`result`) counts `imported`, `skipped`, `conflicts`, `failed` and `bytes`,
and lists the first 100 conflicts and failures.

## 2. Pre-warm proxies

**Scheduled tasks → New task → Pre-warm a proxy** (or **Pre-warm** on a proxy
or group page). Each coordinate is fetched through the repository exactly as
a client would fetch it, so it lands in the cache.

Give the coordinates in any of these ways:

- **Paste** them, one per line: `name@version` (npm, NuGet, Cargo, Helm, Go),
  `name==version` (PyPI), `groupId:artifactId[:extension[:classifier]]:version`
  (Maven), `image:tag` or `image@sha256:...` (Docker, every platform), a path
  (raw, APT, RPM).
- **Add from lockfile**: `package-lock.json`, `npm-shrinkwrap.json`,
  `pnpm-lock.yaml`, `yarn.lock` (classic and berry), `packages.lock.json`,
  `requirements.txt` (pinned `==` lines), `uv.lock`, `poetry.lock`, `go.sum`,
  `Cargo.lock`, `gradle.lockfile`, `Chart.lock`, or any plain list. The file is
  read when you add it (`POST /api/v1/lockfiles`, sent gzip-compressed) and only
  the coordinates are stored. Workspace, path, git and link dependencies are
  counted as skipped.
- **Also fetch everything a source registry holds**: give the old registry's
  proxy (or any registry) and the same filters as an import; the task lists
  what it holds and fetches all of it. This is how to cache everything the old
  registry had cached.

The run counts `cached`, `failed` and `skipped`. Names a
[routing rule](routing-rules.md) of the repository keeps from its remote are
not requested and count as skipped, with the rule, rather than failed.

## 3. Switch the clients

Point each client at the Hangar group of its format (see the format guides):
`.npmrc` `registry=`, `nuget.config`, Maven `settings.xml` mirror,
`pip.conf` `index-url`, `GOPROXY`, `.cargo/config.toml`, `helm repo add`,
`ansible.cfg` Galaxy servers, Docker image names, APT `.sources` and RPM `.repo` files. CI systems take the
same settings with a service account token ([CI integration](ci.md)).

## 4. Verify

- Clean builds (empty local caches) succeed against Hangar.
- **Repositories**: the hosted repositories list the imported versions; the
  proxies' cache sizes grew.
- The import and pre-warm runs ended with no failures and no unexpected
  conflicts.
- **Overview** shows cache hits rising on the proxies.
- Keep the old registry read-only for a while; an import task can run again
  (or on a schedule) to pick up anything published there late.

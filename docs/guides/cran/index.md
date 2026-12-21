# R packages (CRAN)

Hangar serves CRAN-style R repositories for `install.packages`, pak, renv
and remotes: your own packages in a hosted repository, and CRAN (or Posit
Package Manager, Bioconductor, another CRAN-like repository) through a
proxy that caches every package it serves. Data scientists install R
packages from the same place as the Python, Spark and Docker parts of the
platform, including on networks without internet access.

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<user>`, `<token>`: your user name and a personal access token
  (`hgr_...`); uploads need write access.

The repository URL of a repository `<repo>`, the one R's `repos` option
takes, is `https://hangar.example.com/repository/<repo>`. Under it are the
contrib directories R reads:

| Directory | Packages |
|---|---|
| `src/contrib/` | source packages, `<name>_<version>.tar.gz` |
| `bin/windows/contrib/<R x.y>/` | Windows binaries, `.zip` |
| `bin/macosx/<flavour>/contrib/<R x.y>/` | macOS binaries, `.tgz` (`big-sur-arm64`, `big-sur-x86_64`, ...) |

each with its `PACKAGES` and `PACKAGES.gz` index.

## Repositories

```bash
H=https://hangar.example.com
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "r-local", "format": "cran", "type": "hosted"}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "cran", "format": "cran", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://cloud.r-project.org/"}}}'
```

- **Hosted** holds your packages. Its `PACKAGES` index is generated from
  each package's `DESCRIPTION` (the fields `tools::write_PACKAGES` writes,
  with `MD5sum`) and lists every version: R's duplicates filter installs
  the newest, and an older version stays downloadable at its own path and
  under `src/contrib/Archive/<name>/`. `PACKAGES.rds` is not generated; R
  reads `PACKAGES.gz` instead. An uploaded file is not replaced by other
  bytes (write policy `allow_once`, the default).
- **Proxy** stands in for a repository root, such as
  `https://cloud.r-project.org/`, `https://packagemanager.posit.co/cran/latest/`
  or a Bioconductor repository. Indexes (`PACKAGES`, `.gz`, `.rds` and
  `src/contrib/Meta/*.rds`, which remotes reads) are fetched when a client
  asks and trusted for the repository's `metadata_ttl` (30 minutes by
  default); while the remote cannot be reached the last copy is served. A
  package is downloaded once, checked against its own `DESCRIPTION`
  (package name and version must match the file name), and kept. An
  archived version requested under `src/contrib/Archive/` is fetched from
  there and stored with the current ones, so both paths serve one copy.
- **No groups.** R combines repositories itself, in the order of the
  `repos` option, so list the hosted repository first and the proxy after
  it.

## R, pak and renv

Put the repositories in `~/.Rprofile` (or the project's `.Rprofile`).
Credentials go in the URL:

```r
options(repos = c(
  local = "https://<user>:<token>@hangar.example.com/repository/r-local",
  cran  = "https://<user>:<token>@hangar.example.com/repository/cran"
))
install.packages(c("data.table", "churnR"))
```

A repository with anonymous read needs no credentials in the URL. pak and
renv read the same option; `renv::snapshot()` records the repository URLs
in `renv.lock`, so keep the credentials out of it with anonymous read or a
`.netrc` entry for the host.

A version that is no longer current:

```r
remotes::install_version("data.table", version = "1.15.4",
  repos = "https://<user>:<token>@hangar.example.com/repository/cran")
```

or straight from its archive URL:

```r
install.packages("https://<user>:<token>@hangar.example.com/repository/cran/src/contrib/Archive/R6/R6_2.5.0.tar.gz",
  repos = NULL, type = "source")
```

## Publish a package

Build the package and upload the file to its contrib directory:

```bash
R CMD build churnR
curl -u <user>:<token> -T churnR_1.0.0.tar.gz \
  https://hangar.example.com/repository/r-local/src/contrib/
```

Binaries go to their own directories:

```bash
curl -u <user>:<token> -T churnR_1.0.0.zip \
  https://hangar.example.com/repository/r-local/bin/windows/contrib/4.4/
curl -u <user>:<token> -T churnR_1.0.0.tgz \
  https://hangar.example.com/repository/r-local/bin/macosx/big-sur-arm64/contrib/4.4/
```

An upload is refused when its `DESCRIPTION` names another package or
version than the file name, or when a file in a binary directory is a
source package (its `DESCRIPTION` has no `Built` field).

## What Hangar does with them

- **Search and browse.** One component per package name and version,
  holding the source package and its binaries; the package view lists the
  names.
- **License policies** read the `License` field.
- **Vulnerability scanning** checks every stored version against the OSV
  `CRAN` advisories; the fix plan names the `remotes::install_version` call
  that moves a project to the fixed version.
- **Quarantine** takes a version out of `PACKAGES` and refuses its
  downloads.
- **Migration.** `hangar plan-migration` plans Nexus `r` and Artifactory
  `cran` repositories as `cran` repositories; their content is not copied
  by import tasks yet.

## Limits

- Linux binaries from Posit Package Manager (its `__linux__/<distro>` URLs)
  are chosen by the R version in the client's User-Agent. A proxy fetches
  them with its own, so it serves those URLs' source packages: proxy
  `https://packagemanager.posit.co/cran/latest/` for source packages.
- `PACKAGES.rds` and `src/contrib/Meta/` are not generated for hosted
  repositories. R falls back to `PACKAGES.gz`; `remotes::install_version`
  needs `Meta/archive.rds` only for versions that are not in the index, and
  every hosted version is.

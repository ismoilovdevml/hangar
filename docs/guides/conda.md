# Conda

Hangar serves conda channels for conda, mamba, micromamba and pixi: your
own packages in a hosted channel, and conda-forge (or bioconda, pytorch,
nvidia, a private channel) through a proxy that caches every package it
serves. PySpark, Arrow, DuckDB and CUDA builds come from the same place
as the rest of the data platform.

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<user>`, `<token>`: your user name and a personal access token
  (`hgr_...`); uploads need write access.

The channel URL of a repository `<repo>` is
`https://hangar.example.com/repository/<repo>/`. Under it are the subdirs
(`noarch`, `linux-64`, `osx-arm64`, `win-64`...), each with its
`repodata.json` and its packages.

## Repositories

```bash
H=https://hangar.example.com
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "conda-local", "format": "conda", "type": "hosted"}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "conda-forge", "format": "conda", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://conda.anaconda.org/conda-forge/"}}}'
```

- **Hosted** holds your packages, `.conda` and `.tar.bz2`. Its
  `repodata.json` is generated from the packages' `info/index.json` for
  each subdir, with their md5, sha256 and size. An uploaded file is not
  replaced by other bytes (write policy `allow_once`, the default).
- **Proxy** stands in for a channel. `repodata.json` (and the
  `repodata.json.zst` and `.bz2` that newer clients prefer) is fetched
  when a client asks and trusted for the repository's `metadata_ttl`
  (30 minutes by default); while the remote cannot be reached the last
  copy is served. A package is downloaded once, checked against its own
  `info/index.json` (name, version, build and subdir must match the file
  it was asked for), and kept.
- **No groups.** Conda clients combine channels themselves, in the order
  they are listed, so list the hosted channel first and the proxy after
  it.

## conda, mamba, micromamba

Credentials go in the channel URL; conda masks them in its output.

```bash
conda config --add channels https://<user>:<token>@hangar.example.com/repository/conda-forge/
conda config --add channels https://<user>:<token>@hangar.example.com/repository/conda-local/
conda config --remove channels defaults
conda install pyspark=3.5 dwh-utils
```

`conda config --add` puts the channel first, so the commands above search
`conda-local` before `conda-forge`. With `channel_priority: strict` in
`.condarc` a package found in `conda-local` is never taken from
`conda-forge`.

micromamba takes the same URLs:

```bash
micromamba create -n etl --override-channels \
  -c https://<user>:<token>@hangar.example.com/repository/conda-local/ \
  -c https://<user>:<token>@hangar.example.com/repository/conda-forge/ \
  python=3.12 pyarrow dwh-utils
```

A repository with anonymous read needs no credentials in the URL.

## pixi

`pixi.toml` lists the channels without credentials:

```toml
[workspace]
name = "etl"
channels = [
  "https://hangar.example.com/repository/conda-local/",
  "https://hangar.example.com/repository/conda-forge/",
]
platforms = ["linux-64", "osx-arm64"]

[dependencies]
python = "3.12.*"
pyarrow = "*"
dwh-utils = "*"
```

and pixi keeps the credentials for the host name (without a port, even
when the URL has one):

```bash
pixi auth login hangar.example.com --username <user> --password <token>
pixi install
```

In CI, point `RATTLER_AUTH_FILE` at a JSON file with
`{"hangar.example.com": {"BasicHTTP": {"username": "<user>", "password": "<token>"}}}`.

## Publish a package

Upload a built package to `{subdir}/{file}`. rattler-build does it with
its Artifactory command (the URL ends with a slash: the channel name is
appended to it):

```bash
rattler-build build --recipe recipe.yaml
rattler-build upload artifactory --url https://hangar.example.com/repository/ \
  --channel conda-local --username <user> --password <token> \
  output/noarch/dwh-utils-1.4.0-py_0.conda
```

or curl, for packages from conda-build:

```bash
curl -u <user>:<token> -T dwh-utils-1.4.0-py312_0.conda \
  https://hangar.example.com/repository/conda-local/linux-64/
```

The package's `info/index.json` must name the file's name, version and
build and the subdir it is uploaded to; anything else is refused with
400. The name and version become the component in the UI and API; each
build (`py311_0`, `py312_0`, `linux-64`, `osx-arm64`) is a file of it.
Delete a version or a single file in the UI or with the
[REST API](api.md).

## Governance

- [License policies](license-policy.md) read the license of
  `info/index.json`, for uploaded and for proxied packages.
- [Routing rules](routing-rules.md) keep your package names off the
  conda-forge proxy: a rule `dwh-*` on the proxy stops dependency
  confusion. The proxied `repodata.json` is passed through as conda-forge
  serves it, so a blocked package is still listed there, but its file is
  refused.
- Quarantined versions are left out of a hosted `repodata.json` and their
  files are refused.

## Limits

- No vulnerability scanning: OSV has no conda ecosystem. PyPI and Maven
  packages are scanned as usual.
- Hosted channels serve `repodata.json` uncompressed and no
  `channeldata.json`, sharded repodata or JLAP; clients fall back to
  `repodata.json`. A proxy passes `channeldata.json` through.
- `anaconda upload`, which talks to anaconda.org's own API, is not
  supported: use rattler-build or curl.

<!-- description: Alpine package repositories for apk-tools 2 and 3: a caching proxy of Alpine's CDN and hosted repositories for your own packages, with signed indexes. -->
# Alpine packages (apk)

Hangar serves Alpine Linux package repositories for apk-tools 2 and 3: a
proxy of Alpine's CDN that caches every package it serves, so container
builds `FROM alpine` and Alpine hosts install from it on networks without
internet access, and hosted repositories for your own packages, with
indexes Hangar signs.

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<user>`, `<token>`: your user name and a personal access token
  (`hgr_...`); uploads need write access.

A line of `/etc/apk/repositories` is the repository URL followed by a
directory, for example `https://hangar.example.com/repository/alpine/v3.25/main`;
apk appends `/<arch>/APKINDEX.tar.gz` and reads the packages next to it.

## Repositories

```bash
H=https://hangar.example.com
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "alpine", "format": "apk", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://cdn.alpinelinux.org/"}}}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "alpine-local", "format": "apk", "type": "hosted"}'
```

- **Proxy** stands in for a mirror root: `https://cdn.alpinelinux.org/`
  (`https://dl-cdn.alpinelinux.org/alpine/` for the older layout) or an
  internal mirror. Clients name the branch and repository (`v3.25/main`,
  `v3.25/community`, `edge/testing`), so one proxy serves every Alpine
  release. `APKINDEX.tar.gz` (and apk-tools 3's `Packages.adb`) is fetched
  when a client asks and trusted for the repository's `metadata_ttl` (30
  minutes by default); while the remote cannot be reached the last copy is
  served. The indexes stay signed by Alpine, so clients keep verifying them
  with the keys their image ships. A package is downloaded once and kept;
  it is refused when its `.PKGINFO` does not match its file name and
  architecture, or when its control checksum differs from the one the
  cached index lists.
- **Hosted** holds your packages. Each architecture directory's
  `APKINDEX.tar.gz` is generated from the packages' `.PKGINFO` and control
  checksums and signed with the repository's own RSA key; quarantined
  packages are left out. An uploaded file is not replaced by other bytes
  (write policy `allow_once`, the default).
- **No groups.** apk reads every line of `/etc/apk/repositories`, so list
  the hosted repository and the proxy one after the other.

## Clients

Replace the image's repositories with the proxy (credentials in the URL;
a repository with anonymous read needs none):

```sh
cat > /etc/apk/repositories <<EOF
https://<user>:<token>@hangar.example.com/repository/alpine/v3.25/main
https://<user>:<token>@hangar.example.com/repository/alpine/v3.25/community
EOF
apk update
apk add curl
```

In a Dockerfile:

```dockerfile
FROM alpine:3.25
RUN sed -i 's#https://cdn.alpinelinux.org#https://hangar.example.com/repository/alpine#' /etc/apk/repositories \
 && apk add --no-cache curl
```

A hosted repository's indexes are signed with Hangar's key. Install the
key once, under the name its signatures use
(`hangar-<host>-<repository>.rsa.pub`):

```sh
wget -O /etc/apk/keys/hangar-hangar.example.com-alpine-local.rsa.pub \
  https://<user>:<token>@hangar.example.com/repository/alpine-local/keys/hangar-hangar.example.com-alpine-local.rsa.pub
echo "https://<user>:<token>@hangar.example.com/repository/alpine-local/v3.25/main" >> /etc/apk/repositories
apk update
apk add acme-agent
```

The key is RSA whatever `signing.algorithm` says, because apk verifies
RSA signatures only; it is managed like the apt and rpm keys
(`GET /api/v1/repositories/<name>/signing-key`, rotate, import). After a
rotation, clients fetch the key again.

## Publish a package

Build with abuild and upload the `.apk` to its directory:

```sh
abuild -r
curl -u <user>:<token> -T ~/packages/main/x86_64/acme-agent-1.4.0-r0.apk \
  https://hangar.example.com/repository/alpine-local/v3.25/main/x86_64/
```

The package's own signature is not needed: apk trusts a package through
the signed index, which lists its checksum. A `noarch` package can be
uploaded into every architecture directory it should be installed from.
An upload is refused when its `.PKGINFO` names another package or version
than the file name, or another architecture than the directory.

## What Hangar does with them

- **Search and browse**: one component per package name and version, with
  a file per architecture; the package view lists the names.
- **License policies** read `license`.
- **Quarantine** takes a version out of the hosted indexes and refuses its
  downloads.

## Limits

- Hosted repositories serve `APKINDEX.tar.gz` (apk-tools 2 and 3 read it);
  apk-tools 3's own `Packages.adb` is passed through by proxies but not
  generated.
- Vulnerability scanning of Alpine packages (OSV `Alpine:v3.x`
  advisories) is not wired yet.

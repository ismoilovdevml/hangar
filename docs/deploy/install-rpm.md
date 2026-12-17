# Install the RPM package

For RHEL 9 and its rebuilds (Rocky Linux, AlmaLinux, Oracle Linux) and other
systemd distributions that install RPMs. Every release attaches
`hangar-<version>-1.x86_64.rpm` and `hangar-<version>-1.aarch64.rpm`; the
package holds the same static binary as `hangar-linux-<arch>`, the hardened
systemd unit of [install-binary.md](install-binary.md#the-unit) and a
starting configuration. It needs no other packages.

PostgreSQL 16 or newer runs elsewhere or on the same host
([requirements](requirements.md)).

## Install

```bash
version=0.14.0
curl -fsSLO "https://github.com/ismoilovdevml/hangar/releases/download/v$version/hangar-$version-1.x86_64.rpm"
curl -fsSLO "https://github.com/ismoilovdevml/hangar/releases/download/v$version/SHA256SUMS"
sha256sum -c --ignore-missing SHA256SUMS
sudo dnf install ./hangar-$version-1.x86_64.rpm
```

The package is not GPG-signed: check it with `SHA256SUMS` as above, and
its cosign signature as described in [verify-release.md](verify-release.md)
(`hangar-<version>-1.x86_64.rpm.sigstore.json`). On a host without internet
access, copy the file over and run the same `dnf install`.

| Path | What it is |
|---|---|
| `/usr/bin/hangar` | the server and the command-line client |
| `/usr/lib/systemd/system/hangar.service` | the unit, running `hangar serve` as the `hangar` user |
| `/etc/hangar/hangar.yaml` | settings (`root:hangar`, 0640), kept on upgrade |
| `/etc/hangar/hangar.env` | secrets (`root:hangar`, 0640), kept on upgrade |
| `/var/lib/hangar` | the service's only writable directory; blobs in `blobs/` with the default filesystem store |

The first install creates the `hangar` system user and writes a new
`HANGAR_SECRET_KEY` and `HANGAR_DOCKER_TOKEN_KEY` into `hangar.env`. Keep
both: the secret key encrypts stored credentials, and every node of a
cluster needs the same pair (copy `hangar.env` to the other nodes before
starting them).

## Configure and start

In `/etc/hangar/hangar.env`, set the database and the first administrator:

```bash
HANGAR_DATABASE_URL=postgres://hangar:PASSWORD@db.example.com:5432/hangar?sslmode=require
HANGAR_BOOTSTRAP_ADMIN_USER=admin
HANGAR_BOOTSTRAP_ADMIN_PASSWORD=<at least 12 characters>
```

In `/etc/hangar/hangar.yaml`, set `server.base_url` to the address clients
use and, for an S3 blob store, `storage.kind: s3` with `storage.s3.*`
([S3-compatible servers](requirements.md#s3-compatible-servers)). Then:

```bash
sudo systemctl enable --now hangar
curl -fsS http://127.0.0.1:8080/readyz
journalctl -u hangar -f
```

Put a reverse proxy with TLS in front ([reverse-proxy.md](reverse-proxy.md)),
sign in, and remove the two bootstrap lines ([first-admin.md](first-admin.md)).
Hangar listens on `127.0.0.1:8080`; for a load balancer on another host, set
`server.addr` to `0.0.0.0:8080` and open the port with
`firewall-cmd --add-port=8080/tcp --permanent && firewall-cmd --reload`.

Blobs on a mount outside `/var/lib/hangar` (NFS) need
`ReadWritePaths=` in a drop-in (`sudo systemctl edit hangar`), as in
[install-binary.md](install-binary.md#the-unit).

## Upgrade

```bash
sudo dnf install ./hangar-<new version>-1.x86_64.rpm
```

`dnf` replaces the binary and the unit, keeps both files in `/etc/hangar`
and restarts a running service, which applies the database migrations
(`database.migrate_on_start: true`). With several nodes, see
[upgrade.md](upgrade.md).

## Remove

```bash
sudo dnf remove hangar
```

stops and disables the service and removes the binary and the unit. Your
configuration stays as `/etc/hangar/*.rpmsave` when you changed it, and the
`hangar` user, `/var/lib/hangar` and the database are left in place.

## Tested

Install, start, upgrade from a pre-release and removal were tested on Red
Hat Universal Base Image 9 (`ubi9/ubi-init`) under systemd, with the unit's
full hardening, against PostgreSQL 16.

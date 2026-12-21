# Deploying Hangar

How to run Hangar in production: what it needs, three ways to install it, and
how to operate it afterwards.

| Page | Read it for |
|---|---|
| [Requirements and sizing](requirements.md) | PostgreSQL, blob storage, CPU, memory, disk, network |
| [Install with Docker Compose](install-compose.md) | One host: Hangar, PostgreSQL, MinIO and Caddy with automatic TLS |
| [Install with Helm](install-helm.md) | Kubernetes, two or more replicas, external PostgreSQL and S3 |
| [Install the binary with systemd](install-binary.md) | VMs and bare metal without containers |
| [Install the RPM package](install-rpm.md) | RHEL, Rocky and AlmaLinux 9: `dnf install`, systemd unit, `/etc/hangar` |
| [TLS and reverse proxies](reverse-proxy.md) | Caddy, Traefik, Kubernetes ingress; large uploads; a separate registry host |
| [Corporate HTTP proxy](corporate-proxy.md) | Reaching Maven Central, npmjs, Docker Hub through a proxy, private CAs |
| [First administrator](first-admin.md) | Creating the first account and the first token |
| [Backup and restore](backup-restore.md) | `deploy/scripts/backup.sh` and `restore.sh`, what must be kept |
| [Upgrades](upgrade.md) | Migrations and the upgrade procedure for each install method |
| [Verify a release](verify-release.md) | cosign signatures, SBOMs and build provenance of the images, the chart and the release files |
| [High availability](high-availability.md) | Several nodes: what is shared, what fails over, known limits |
| [Disaster recovery](disaster-recovery.md) | What must survive, recovery point and time per approach, recovering at another site |
| [Troubleshooting](troubleshooting.md) | Symptoms, causes and fixes |

Related: [security](../security.md) (secret key, rate limits, hardening),
[monitoring](../operations/monitoring.md) (metrics, logs, traces, dashboards,
alerts), [runbooks](../operations/runbooks.md), [performance](../operations/performance.md),
and the user guides in [docs/guides](../guides/README.md).

## Which install method?

| | Compose | Helm | Binary + systemd |
|---|---|---|---|
| Nodes | 1 | 1 to many | 1 to many |
| PostgreSQL | bundled or external | external | external |
| Blob storage | bundled MinIO, external S3 or a volume | S3, or a ReadWriteMany volume | local disk, NFS or S3 |
| TLS | Caddy (automatic) | your ingress controller / Gateway | your reverse proxy |
| Events and job queue | PostgreSQL (nothing to run) | PostgreSQL (nothing to run; session pooling if PgBouncer) | PostgreSQL (nothing to run; session pooling if PgBouncer) |
| Upgrades | `docker compose pull && up -d` | `helm upgrade` (migration hook) | replace binary, `hangar migrate up`, restart |

## Container image

Releases publish `ghcr.io/ismoilovdevml/hangar:<version>` and
`ghcr.io/ismoilovdevml/hangar-scanner:<version>` (linux/amd64 and
linux/arm64) and, from v0.2.0, the Helm chart
`oci://ghcr.io/ismoilovdevml/charts/hangar`, all signed by the release
workflow ([verify a release](verify-release.md)). To mirror them into a
registry your hosts can reach, `cosign copy` keeps the signatures. To build
the image yourself from a release tag, push it to such a registry and set
`HANGAR_IMAGE` (compose) or `image.repository`/`image.tag` (Helm):

```bash
git checkout <version>
make docker IMAGE=registry.internal.example/hangar:<version>
docker push registry.internal.example/hangar:<version>
```

The build is reproducible: the same commit, `VERSION`, `COMMIT` and
`SOURCE_DATE_EPOCH` (all set by `make docker`) produce identical binaries.
Multi-architecture images: `docker buildx build --platform
linux/amd64,linux/arm64 --build-arg VERSION=... --push -t <image> .`.

## Configuration in one paragraph

Hangar reads `hangar.yaml` (`--config` or `HANGAR_CONFIG`) and `HANGAR_*`
environment variables, which win over the file. Every key, its default and
its environment variable is documented in
[`hangar.example.yaml`](../../hangar.example.yaml). Unknown keys stop the
server at start. Secrets belong in the environment or in files in
`secrets_dir` (one file per setting, named after its path:
`security.secret_key`; the compose installer uses this, and it works with
Kubernetes secret volumes), never in the file: `HANGAR_DATABASE_URL`,
`HANGAR_SECRET_KEY`, `HANGAR_DOCKER_TOKEN_KEY`,
`HANGAR_STORAGE_S3_SECRET_ACCESS_KEY`, `HANGAR_HTTP_PROXY_PASSWORD`,
`HANGAR_BOOTSTRAP_ADMIN_PASSWORD`. Or keep them in
[HashiCorp Vault](#secrets-from-hashicorp-vault).

The settings every production install sets:

| Setting | Why |
|---|---|
| `server.base_url` | The public URL. Every link Hangar generates (npm tarballs, the Docker token realm) uses it. |
| `server.trusted_proxies` | The reverse proxy's address. Without it every client appears to come from the proxy, and all of them share one rate-limit bucket. |
| `HANGAR_SECRET_KEY` | Encrypts credentials stored in the database. Back it up with the database. |
| `HANGAR_DOCKER_TOKEN_KEY` | Signs registry tokens. Must be identical on every node and stable across restarts. |
| `database.url` | PostgreSQL 16 or newer. |
| `storage.*` | Where blobs live: S3 or a filesystem path. |

## Secrets from HashiCorp Vault

Hangar can read any setting from Vault (or OpenBao) when it starts, so the
database password, `security.secret_key`, S3 keys, the SMTP password and
LDAP or OIDC secrets live only there. `vault.secrets` maps settings to
`<path>#<field>`; a KV v2 secret is read at `<mount>/data/<path>`:

```yaml
vault:
  address: https://vault.example.com:8200
  # namespace: platform         # Vault Enterprise / HCP
  # ca_file: /etc/hangar/vault-ca.pem
  auth_method: approle          # token (default), approle or kubernetes
  role_id: 5c7f0b8e-...
  secret_id_file: /etc/hangar/vault-secret-id
  secrets:
    database.url: secret/data/hangar#database_url
    security.secret_key: secret/data/hangar#secret_key
    docker.token_key: secret/data/hangar#docker_token_key
    storage.s3.secret_access_key: secret/data/hangar#s3_secret
    smtp.password: secret/data/hangar#smtp_password
```

- `token`: `vault.token` (`HANGAR_VAULT_TOKEN`) or `vault.token_file`
  (written by Vault Agent, for example).
- `approle`: `vault.role_id` and `vault.secret_id` or `secret_id_file`
  (`auth_mount` when AppRole is not at `approle/`).
- `kubernetes`: `vault.role`; Hangar signs in with the pod's service
  account token (`jwt_file`, `auth_mount` when not at `kubernetes/`).

The token needs only `read` on those paths:
`path "secret/data/hangar" { capabilities = ["read"] }`. Precedence is
file, then `secrets_dir`, then Vault, then `HANGAR_*` variables. Values are
read once at start: after rotating a secret in Vault, restart Hangar (or
roll the pods). A missing field, a path without access or a failed sign-in
stops the server with the reason, so it never starts with a half-read
configuration. Tested against Vault 2.2 with AppRole and KV v2.

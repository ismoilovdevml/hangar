# Air-gapped and offline package registry

**Hangar gives a network without internet access every package it needs —
container images, npm, Maven, PyPI, Conda, R, Go, Helm and the Alpine,
Debian, Ubuntu and RHEL repositories — and scans them for vulnerabilities
offline, from an OSV database imported into Hangar.** It installs from an
RPM on RHEL 9, a Helm chart or Docker Compose without reaching the
internet, and moves packages across the air gap as signed offline bundles.

## How a closed network is filled

1. **On a connected machine**, a Hangar proxy caches what the builds
   need (warmed from your lockfiles with the `proxy_prewarm` task), and
   `hangar bundle export` writes a repository or chosen versions to a file
   ([offline bundles](../guides/offline-bundles.md)).
2. **Across the gap**, the bundle is checked against its digests and
   imported; proxies run with `offline: true` and serve only what they have.
3. **Scanning stays current**: `hangar osv download` on the connected side,
   `hangar osv import` inside; `scanning.osv.source: offline` makes the
   scanner use it ([offline OSV database](../guides/vulnerabilities.md#offline-osv-database)).

## What runs inside

| | |
|---|---|
| Install | RPM for RHEL, Rocky and AlmaLinux 9 ([guide](../deploy/install-rpm.md)), Helm chart, Compose with `--files-from` |
| Storage | A filesystem, MinIO, Apache Ozone or any S3 ([tested servers](../deploy/requirements.md#s3-compatible-servers)) |
| OS packages | Alpine (apk), APT and RPM mirrors with the distributions' own signatures |
| Secrets | HashiCorp Vault or a secrets directory ([deployment](../deploy/README.md#secrets-from-hashicorp-vault)) |
| Audit | Every change in the audit log, forwarded to your SIEM over syslog ([security](../security.md#audit-events-to-a-siem)) |
| Edge sites | Replication with bandwidth limits and pause windows ([high availability](../deploy/high-availability.md#replication-to-an-edge-site-or-a-disaster-recovery-copy)) |

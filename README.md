# Hangar Registry

**An open-source alternative to Sonatype Nexus, JFrog Artifactory and Harbor, for packages, container images and AI models.** One Go binary and PostgreSQL, with high availability, SSO, vulnerability scanning and supply-chain policies included, and no seat, component or request limits.

[![Release](https://img.shields.io/github/v/release/ismoilovdevml/hangar)](https://github.com/ismoilovdevml/hangar/releases/latest)
[![License](https://img.shields.io/github/license/ismoilovdevml/hangar)](LICENSE)
[![Artifact Hub](https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/hangar-registry)](https://artifacthub.io/packages/helm/hangar-registry/hangar)
[![Live demo](https://img.shields.io/badge/demo-live-2E9E5B)](https://hangarregistry.com/demo/)
[![Go version](https://img.shields.io/github/go-mod/go-version/ismoilovdevml/hangar)](go.mod)

**[Website](https://hangarregistry.com/)** · **[Live demo](https://hangarregistry.com/demo/)** (runs in your browser, nothing to install) · **[Documentation](https://hangarregistry.com/docs/)** · **[Support and migration help](https://hangarregistry.com/pricing/)** · [Releases](https://github.com/ismoilovdevml/hangar/releases)

```bash
# Linux with Docker: Hangar and PostgreSQL, secrets generated, an admin printed at the end
curl -fsSL https://hangarregistry.com/install.sh | sudo bash

# Kubernetes (signed chart; see the Helm guide for the values it needs)
helm install hangar oci://ghcr.io/ismoilovdevml/charts/hangar -n hangar --create-namespace -f values.yaml
```

There is also an [RPM for RHEL 9](docs/deploy/install-rpm.md) and a [single binary](docs/deploy/install-binary.md).

Moving from Nexus 3, Artifactory, Harbor or GitLab: `hangar plan-migration` reads the old server and writes its repositories as YAML you review and apply ([Move to Hangar](docs/guides/migrate.md)).

![Hangar overview](docs/screenshots/overview.jpg)

## What it does

Hangar Registry is Hangar for short; the binary and its commands are `hangar`.

- **Formats (21):** Docker/OCI (including OCI Helm charts, stored cosign signatures and AI model artifacts for Ollama, Docker Model Runner and ModelPack), npm, Maven/Gradle, PyPI, NuGet, Go modules, Helm chart repositories, Cargo, Composer (PHP), RubyGems, Conda (conda, mamba, pixi), CRAN (R: install.packages, pak, renv), MLflow artifact stores (runs, logged models and registered versions), Ansible collections, Terraform/OpenTofu providers and modules, Hugging Face Hub (proxy and hosted), MCP registries (your MCP servers and the official registry filtered to approved ones), APT (Debian/Ubuntu), RPM (dnf/yum), Alpine apk (proxy of Alpine's CDN, hosted with signed indexes) and raw files. Each is tested with its real clients ([FORMATS.md](docs/FORMATS.md)).
- **Repository types:** hosted (your own packages), proxy (a cache of a public registry) and group (several repositories behind one URL), with [routing rules](docs/guides/routing-rules.md) against dependency confusion and storage quotas.
- **Supply chain:** [promotion](docs/guides/promotion.md) from staging to prod without copying bytes, gated on open vulnerabilities; [signature policies](docs/guides/signature-policy.md) that serve only cosign-signed images, by key or keyless (Fulcio and Rekor) identity; [license policies](docs/guides/license-policy.md) that quarantine what your legal team refuses; CycloneDX and SPDX SBOMs of images, and "Used by": which images contain a vulnerable package and who pulled it.
- **AI models:** Hugging Face Hub (proxy and hosted, `hf download` and `hf upload`, Xet included), Ollama, Docker Model Runner and ModelPack; [pickle policies](docs/guides/ai-models.md#pickle-files) refuse PyTorch checkpoints that run code when loaded, or accept only safetensors and GGUF; model lineage (fine-tunes, quantizations) and dataset previews.
- **Access:** users, roles and scoped access tokens for people and CI, [projects](docs/guides/projects.md) that give each team its repositories, members and quota, OIDC, SAML 2.0, LDAP / Active Directory and Kerberos sign-in, SCIM provisioning, [keyless CI sign-in](docs/guides/ci-oidc.md) from GitHub Actions and GitLab CI (OIDC trust policies), and an audit log of every change and failed sign-in.
- **Security:** every request needs sign-in unless a repository allows anonymous read; upstream credentials and S3 keys are encrypted in the database; vulnerability scanning against OSV advisories (online, or an [offline copy](docs/guides/vulnerabilities.md#offline-osv-database) for closed networks) and, for images, Trivy; secrets from [HashiCorp Vault](docs/deploy/README.md#secrets-from-hashicorp-vault) and [audit events to a SIEM](docs/security.md#audit-events-to-a-siem).
- **Automation:** [config as code](docs/guides/config-as-code.md) (`hangar apply`, `diff`, `export`), a [Terraform provider](https://github.com/ismoilovdevml/terraform-provider-hangar), [webhooks](docs/guides/webhooks.md) for Slack, Teams, Discord, Mattermost, Telegram, PagerDuty and e-mail, a [CLI](docs/guides/cli.md) (`hangar login`, `search`, `promote`, `upload`, `doctor`) and a REST API.
- **Moving and air gaps:** [`hangar plan-migration`](docs/guides/migrate.md) turns a Nexus 3, Artifactory, Harbor or GitLab server into Hangar repositories, and a proxy copy task moves what clients pull while they keep working; [offline bundles](docs/guides/offline-bundles.md) carry versions into networks without internet.
- **Data platforms:** a [lakehouse preset](deploy/presets/lakehouse) with Maven, PyPI, Conda, CRAN, Hugging Face and MLflow repositories for Spark and notebook teams.
- **Cleanup policies:** delete old or unused versions on a schedule, with a preview before anything is removed.
- **Observability:** Prometheus metrics, JSON logs, OpenTelemetry traces, Grafana dashboards and alert rules in [`deploy/observability`](deploy/observability).
- **Simple to run:** a single Go binary with the web UI built in, PostgreSQL for metadata, blobs on a filesystem, S3 or [Apache Ozone](docs/deploy/requirements.md#s3-compatible-servers) (with a per-node disk cache), several nodes for high availability, [replication](docs/deploy/high-availability.md#replication-to-an-edge-site-or-a-disaster-recovery-copy) to edge and disaster recovery sites.

## Why Hangar

One server for every package format a team typically uses, light enough to run
next to the CI it serves, with high availability and vulnerability scanning
included rather than sold separately. Hangar is young (it has not reached 1.0;
see the [roadmap](docs/ROADMAP.md)); the products below are mature and some
cover more formats.

| | Hangar | Sonatype Nexus Repository¹ | JFrog Artifactory¹ | Harbor¹ |
|---|---|---|---|---|
| Formats | 21: Docker/OCI (with AI models), npm, Maven, PyPI, NuGet, Go, Cargo, Composer, RubyGems, Conda, CRAN (R), MLflow, Ansible, Terraform, Helm, Hugging Face, MCP registry, APT, RPM, Alpine (apk), raw | More than Hangar (adds e.g. Conan, CocoaPods) | 30+ package types in the commercial editions; the open-source edition covers Maven/Gradle/Ivy/SBT and generic files | OCI artifacts only: container images, Helm charts and other OCI artifacts |
| Runtime | One Go binary with the web UI built in, PostgreSQL, a filesystem or S3 | Java (JVM) | Java (JVM) | Several Go services (core, job service, registry, portal) with PostgreSQL and Redis |
| High availability | Included: stateless nodes behind a load balancer sharing PostgreSQL and the blob store ([high availability](docs/deploy/high-availability.md)) | Paid Pro edition | Paid Enterprise editions | Several instances sharing external PostgreSQL, Redis and storage |
| Vulnerability scanning | Included: OSV for packages, Trivy for images ([guide](docs/guides/vulnerabilities.md)) | Separate paid Sonatype products | JFrog Xray, a separate paid product | Trivy for images, included |
| Supply-chain policies | Included: promotion with a vulnerability gate, signature, license and pickle policies, image SBOMs ([promotion](docs/guides/promotion.md)) | Sonatype Repository Firewall and Lifecycle, separate paid products | JFrog Xray and Curation, separate paid products | Cosign signature enforcement and immutable tags, included |
| Licence and cost | Free to self-host, Apache-2.0 | Free Community Edition with usage limits, paid Pro | Open-source edition under AGPL-3.0 with few formats; paid subscriptions | Apache-2.0, a CNCF graduated project |

¹ From the vendors' public documentation as we understand it in November
2026; not tested by this project. Editions, limits and licences change:
check with the vendor before you decide.

**Measured speed** on v0.1, before PostgreSQL replaced NATS for events and
jobs (one node on a laptop, Apple M4 Pro, with PostgreSQL and the load
generator on the same machine; 32 virtual users; no failed request), from
[performance.md](docs/operations/performance.md):

| Traffic | Requests/s | p95 |
|---|---:|---:|
| Maven metadata, checksums, POMs, jars | 28 302 | 1.7 ms |
| Docker blob downloads (4 KiB to 1 MiB) | 22 279 | 2.5 ms |
| Raw downloads (1 KiB to 1 MiB) | 19 112 | 2.5 ms |
| npm metadata and tarballs | 14 144 | 3.0 ms |
| Mixed: 90 % reads, 10 % publishes | 1 135 | reads 6.1 ms, writes 474 ms |

Writes are bound by disk flushes; the page explains the limits and how to
reproduce every number. The other products were not measured here.

## Screenshots

| | |
|---|---|
| ![Package page](docs/screenshots/package.jpg) | ![Search](docs/screenshots/search.jpg) |
| Package page with its versions, scan state and README, next to the repository tree | Search across all repositories with filters |
| ![Repositories](docs/screenshots/repositories.jpg) | ![New proxy repository](docs/screenshots/new-proxy-repository.jpg) |
| Hosted, proxy and group repositories | Creating an npm proxy, with the same settings as YAML |
| ![Access tokens](docs/screenshots/access-tokens.jpg) | ![Cleanup policies](docs/screenshots/cleanup-policies.jpg) |
| Creating an access token with a preset and expiry | Cleanup policy editor |
| ![Blob stores](docs/screenshots/blob-stores.jpg) | ![Vulnerabilities](docs/screenshots/vulnerabilities.jpg) |
| Blob stores with usage and deduplication | Vulnerabilities with severity, trend and the fix plan |

## Quick start

On a Linux host with Docker and the Compose plugin:

```bash
curl -fsSL https://github.com/ismoilovdevml/hangar/releases/latest/download/install.sh | sudo bash
```

It asks for a data directory (default `/srv/hangar`) and an optional domain,
generates every secret, starts Hangar and PostgreSQL, and prints the URL, the
user `admin` and a one-time password. Re-run it to upgrade. Unattended
installs, TLS, moving an older `/opt/hangar` installation and uninstalling:
[install-compose.md](docs/deploy/install-compose.md). Other ways to install
(Helm, an RPM for RHEL 9 with [`dnf install`](docs/deploy/install-rpm.md), systemd),
backups and upgrades: [docs/deploy](docs/deploy/README.md).
To run from source (`go run ./cmd/hangar serve --migrate`) and for tokens and
a first upload, see the [getting started guide](docs/guides/getting-started.md).

To try it from a checkout with Docker Compose instead (an evaluation stack
with its dependencies, built from source; not for production):

```bash
git clone https://github.com/ismoilovdevml/hangar && cd hangar
docker compose -f deploy/docker-compose.yml up -d --build
curl -fsS http://localhost:8080/readyz
echo '<admin-password>' | docker compose -f deploy/docker-compose.yml exec -T hangar \
  hangar admin bootstrap --username admin --password-stdin
```

Then open <http://localhost:8080> and sign in as `admin`.

On Kubernetes, install the signed Helm chart
([install-helm.md](docs/deploy/install-helm.md); published from v0.2.0):

```bash
helm install hangar oci://ghcr.io/ismoilovdevml/charts/hangar \
  -n hangar --create-namespace -f values-prod.yaml
```

Without `--version` Helm installs the newest release; add `--version` to pin one.

From v0.2.0 every release is signed and comes with SBOMs and build provenance:
[verify a release](docs/deploy/verify-release.md).

## Use it from your tools

Replace `hangar.example.com` with your server and `<token>` with an access token.

Docker ([guide](docs/guides/docker.md)):

```bash
echo '<token>' | docker login hangar.example.com -u <user> --password-stdin
```

npm, `.npmrc` ([guide](docs/guides/npm.md)):

```ini
registry=https://hangar.example.com/repository/npm-group/
//hangar.example.com/repository/npm-group/:_authToken=${HANGAR_TOKEN}
```

pip ([guide](docs/guides/pypi.md)):

```bash
pip install --index-url https://__token__:<token>@hangar.example.com/repository/pypi-group/simple/ requests
```

NuGet ([guide](docs/guides/nuget.md)):

```bash
dotnet nuget add source https://hangar.example.com/repository/nuget-group/index.json \
  --name hangar --username token --password '<token>' --store-password-in-clear-text
```

Composer, `composer.json` ([guide](docs/guides/composer.md)), with the credentials in `auth.json`:

```json
{ "repositories": [{ "type": "composer", "url": "https://hangar.example.com/repository/php" }, { "packagist.org": false }] }
```

Bundler, `Gemfile` ([guide](docs/guides/rubygems.md)):

```ruby
source "https://hangar.example.com/repository/gems/"
```

Hugging Face ([guide](docs/guides/ai-models.md)):

```bash
HF_ENDPOINT=https://hangar.example.com/repository/huggingface HF_TOKEN=<token> hf download Qwen/Qwen3-0.6B
```

Maven/Gradle, Go, Helm, Cargo, Composer (PHP), RubyGems, Conda, R (CRAN), MLflow, Ansible, Terraform/OpenTofu, AI models (Hugging Face, Ollama), MCP registries, APT, RPM, Alpine (apk), raw files and CI systems (GitLab CI, GitHub Actions, Jenkins, Gitea) are covered in the [guides](docs/guides/README.md).
What is done, partial and planned: [roadmap](docs/ROADMAP.md).

## Documentation

- [User guides](docs/guides/README.md): clients, CI, access and the REST API
- [Move to Hangar](docs/guides/migrate.md): import packages from another registry and pre-warm proxy caches
- [Hangar vs Nexus, Artifactory and Harbor](docs/compare/README.md), [self-hosted AI model registry](docs/use-cases/ai-model-registry.md), [air-gapped registry](docs/use-cases/air-gapped.md)
- [Hangar for AI agents](docs/guides/ai-agents.md): install and configure in five copy-paste steps
- [Deployment](docs/deploy/README.md): Docker Compose with automatic TLS, Helm chart, RPM package for RHEL 9, binary with systemd, backups, upgrades and high availability
- [Verify a release](docs/deploy/verify-release.md): cosign signatures, SBOMs and build provenance
- [Security](docs/security.md): hardening checklist and how secrets are stored; report vulnerabilities as described in [SECURITY.md](SECURITY.md)
- Operations: [monitoring](docs/operations/monitoring.md), [runbooks](docs/operations/runbooks.md), [performance](docs/operations/performance.md)
- [REST API reference](api/openapi.yaml) (OpenAPI)
- [Configuration example](hangar.example.yaml): every key can also be set as a `HANGAR_*` environment variable
- [Architecture](docs/ARCHITECTURE.md) and [changelog](docs/changelog.md)

## Development

Requires Go (see `go.mod`) and PostgreSQL 16 or newer; Node 26 or newer for the web UI in `web/`.

```bash
make dev     # start dependencies, the server and the web dev server
make test    # Go and web unit tests (needs HANGAR_TEST_DATABASE_URL)
make lint    # golangci-lint, eslint, tsc
make help    # everything else
```

Tests, the real-client e2e suite and Playwright: [CONTRIBUTING.md](CONTRIBUTING.md).
Questions, bugs and feature requests: the
[issue forms](https://github.com/ismoilovdevml/hangar/issues/new/choose). Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).

## License

Hangar is licensed under the [Apache License 2.0](LICENSE).

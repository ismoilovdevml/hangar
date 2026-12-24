# Roadmap

Each milestone ends with: green `make test lint e2e`, updated `api/openapi.yaml`,
a short `docs/changelog.md` entry, and a ticked demo checklist.

Status as of v0.15.0 (2026-12-24) (see the [changelog](changelog.md)): **done** (shipped and covered by tests),
**partial** (shipped with the gaps named), **in progress** (being built for
the next release, not shipped) or **planned** (not implemented; API
operations for it are marked `x-status: planned` in `api/openapi.yaml` and
answer 501).

## Releases so far

| Release | Date | Main content |
|---|---|---|
| v0.1.0 | 2026-11-04 | First release: multi-arch image on ghcr.io, binaries with `SHA256SUMS`, the compose installer; web UI with packages, search and blob stores. |
| v0.1.1 | 2026-11-04 | OIDC and LDAP / Active Directory sign-in. |
| v0.1.2 – v0.1.5 | 2026-11-04 – 2026-11-05 | Cluster-wide Overview traffic, System status, README images, the public OpenAPI document and automation guide. |
| v0.1.6 | 2026-11-09 | Go modules, Helm chart repositories, Cargo, APT and RPM: 11 formats. |
| v0.1.7 | 2026-11-09 | Routing rules against dependency confusion; cluster operations (job stream replicas, migration lock, `/metrics` authentication); `npm audit` answered for real. |
| v0.1.8 | 2026-11-15 | Local times across the web UI and many UI fixes; releases run the test suite before publishing. |
| v0.1.9 | 2026-11-20 | Security and reliability: SSRF through repository proxies, sealed secret replay, NuGet proxy cache poisoning, archive bombs; the chart defaults to the release's images. |
| v0.2.0 | 2026-11-21 | NATS removed (PostgreSQL events and jobs), webhooks, CI OIDC trusted publishing, `hangar apply`, hgs2 secrets, trigram search, signed releases and the OCI chart. |
| v0.2.1 | 2026-11-22 | Fixes from running v0.2.0 as a three-node cluster: PostgreSQL JIT off per session, task runs record the node. |
| v0.2.2 | 2026-12-06 | Audit log Actor and Target filters find people and repositories from part of a name. |
| v0.3.0 | 2026-12-09 | Ansible collections (Galaxy v3), the twelfth format; the web UI builds with Node 26. |
| v0.3.1 | 2026-12-11 | Security and reliability fixes, webhooks for Discord, Mattermost and Telegram, a dark theme, webhook and CI OIDC metrics. |
| v0.4.0 | 2026-12-11 | AI models (Hugging Face Hub, Ollama, Docker Model Runner), Terraform/OpenTofu, license and signature policies, SBOMs, artifact promotion, offline bundles, storage quotas, a blob cache per node, a plan for moving from Nexus, client commands: 14 formats. |
| v0.4.1 | 2026-12-11 | Security and reliability fixes from a review of v0.4.0; the Used by (blast radius) view. |
| v0.4.2 | 2026-12-12 | Security and reliability fixes from a review of v0.4.1. |
| v0.5.0 | 2026-12-12 | Composer and RubyGems (sixteen formats); pickle policies for AI models. |
| v0.6.0 | 2026-12-12 | MCP registry (seventeen formats); AI model security (Keras, ONNX, chat templates, remote code, gated and research-licensed models), ML-BOMs, llama.cpp, vLLM and SGLang through Hangar, downloads straight from S3. |
| v0.7.0 | 2026-12-12 | Performance and scale: download counters in their own tables, shared APT/RPM index rebuilds, leader-only aggregates, `database.lock_conns`, a chart schema that validates every setting. |
| v0.8.0 | 2026-12-12 | Moving repositories between blob stores while in use, a notifications panel, the Dusk wallpaper. |
| v0.9.0 | 2026-12-12 | Four-eyes promotion; Maven for data platforms: group deploys, snapshot retention, fat jar scanning, sbt/Coursier/Spark, upstream presets; jars and OS packages from S3. |
| v0.10.0 | 2026-12-12 | Conda (eighteen formats); SAML 2.0 sign-in; scheduled database backups and `hangar db backup/restore`; signed-release Maven proxies; snapshot rules, sbt plugins, Scala builds, Mill; promotion webhooks. |
| v0.11.0 | 2026-12-12 | Projects for teams; replication to edge and DR sites; SCIM 2.0 and Kerberos sign-in; keyless cosign; Artifactory and Harbor migration plans and lazy migration; model lineage and dataset previews; encrypted database backups. |
| v0.12.0 | 2026-12-14 | Hugging Face uploads through Xet (no `HF_HUB_DISABLE_XET`); cosign 3 keyed signatures; format search fix. |
| v0.13.0 | 2026-12-15 | Security and reliability fixes from a full review of v0.12.0; replication of changed versions; macOS and Windows CLI; the web UI catches up with the server. |
| v0.13.1 | 2026-12-16 | Moving from GitLab; migration tested against GitLab, Nexus, Artifactory, JFrog Container Registry and Harbor, with the fixes those tests found. |
| v0.14.0 | 2026-12-17 | Alpine, CRAN and MLflow formats (21 in all); offline OSV database; model scanning and SBOMs for MLflow; Apache Ozone; RPM package for RHEL 9; replication bandwidth limits and pause windows; email alerts, audit to SIEM and secrets from Vault; a lakehouse preset. |
| v0.14.1 | 2026-12-17 | The website moves to hangarregistry.com; comparisons with Nexus, Artifactory and Harbor, use-case pages and a guide for AI agents. |
| v0.14.2 | 2026-12-17 | The project is named Hangar Registry; the Helm chart is listed on Artifact Hub with a README; the demo opens in the light theme. |
| v0.14.3 | 2026-12-21 | MLflow runs and models are packages in the browser; a demo with packages of every format; comparison with GitLab and a page on the Nexus Community limits. |
| v0.15.0 | 2026-12-24 | Two-factor sign-in (TOTP); Security Auditor and Security Officer roles; a security posture page; model scan results, the advisory database and security integrations in the web UI. |

## v0.2.0 (2026-11-21)

| Item | Status | Notes |
|---|---|---|
| Remove NATS | Done | Events on PostgreSQL LISTEN/NOTIFY, jobs in a `jobs` table ([ADR 0011](adr/0011-postgresql-events-and-jobs.md)). |
| Webhooks | Done | Generic JSON, Slack and Teams, HMAC-signed, from a PostgreSQL outbox ([guide](guides/webhooks.md)). |
| CI OIDC token exchange | Done | GitHub Actions, GitLab CI and other OIDC issuers trade their ID token for a short-lived scoped token ([guide](guides/ci-oidc.md)). |
| Config as code (`hangar apply`) | Done | `hangar apply`, `diff` and `export` ([guide](guides/config-as-code.md)). |
| `hgs2` sealed secrets | Done | Sealed values are bound to their row and field ([ADR 0010](adr/0010-context-bound-sealed-secrets.md)). |
| Search with `pg_trgm` | Done | One statement per search, trigram index for substrings. |
| Release supply chain | Done | cosign signatures, SPDX SBOMs and SLSA provenance for the images, the chart and the release files; the Helm chart on `oci://ghcr.io/ismoilovdevml/charts/hangar`; Trivy, govulncheck and npm audit gate the release ([verify a release](deploy/verify-release.md)). |

Notes for v0.2.0 items describe the goal; the [changelog](changelog.md)
describes what actually ships.

| # | Milestone | Done when | Status |
|---|---|---|---|
| M0 | Skeleton | Repo layout, Makefile, docker-compose (postgres, minio, trivy), config loading, migrations, `/healthz`, CI pipeline, ADRs for stack choices. | Done: CI runs on every push and pull request; the release workflow runs the full test suite before it publishes (unless the `RELEASE_SKIP_TESTS` repository variable is `true`). |
| M1 | Core + first formats | Blob stores (fs, s3) with dedup, repositories (hosted/proxy/group), local auth + tokens + RBAC, audit log; Docker, npm, Maven, Raw pass their e2e checklists. | Done. The S3 driver's conformance tests run against a fake S3 server everywhere and against MinIO in the CI workflow. |
| M2 | UI v1 | Login, Overview, Repositories, New repository, Package detail, Search, Blob stores match the approved design; live feed via SSE. | Done. The Overview has no recent-publications list, so it fits one screen; live updates arrive over `GET /api/v1/events`. |
| M3 | Policies & jobs | Scheduler, cleanup policies with preview, compaction, Docker GC, reindex, backup; Tasks and Cleanup screens. | Partial: reindex is planned; database backups are a scheduled task since 0.10.0. |
| M4 | Security | Trivy scanning, findings, waivers, quarantine, cosign verification, licence policy; OIDC, LDAP, SAML; Access, Audit log and Vulnerabilities screens. | Done: cosign signature policies and licence policies (v0.4.0); SAML 2.0 sign-in. |
| M5 | More formats | e2e green for each. | Done: Go, Helm (classic and OCI), NuGet, PyPI, Cargo, Composer, RubyGems, APT, RPM, Ansible collections, Terraform/OpenTofu, Hugging Face, MCP registries and Conda, Alpine apk, CRAN and MLflow (0.14.0), 21 formats in all. |
| M6 | HA & replication | Multi-node with leader lock, local cache, edge replication, Cluster screen, Helm chart, load test (k6) 5k req/s. | Partial: multi-node with a leader lock, the Helm chart and the on-disk blob cache (v0.4.0) are done, and replication of hosted repositories to edge and disaster recovery sites (v0.11.0); the measured load is about 1 100 req/s on one node (mixed traffic, a laptop), see [performance](operations/performance.md). |
| M7 | Long tail | e2e green; dark "dusk" theme; Terraform provider. | Partial: the dark theme is in (account menu → Appearance: System, Light or Dark; System follows `prefers-color-scheme`); the Terraform/OpenTofu provider is its own repository, [terraform-provider-hangar](https://github.com/ismoilovdevml/terraform-provider-hangar), not yet on the Terraform Registry. |

## Item by item

| Item | Status | Notes |
|---|---|---|
| Multi-node (HA) | Done | Stateless nodes, PostgreSQL advisory-lock leader, job queue and events in PostgreSQL; [high availability](deploy/high-availability.md). |
| Edge replication | Done (v0.11.0) | Hosted repositories are pushed to other Hangar servers as bundles; deletions and proxy caches are not replicated. Bandwidth limits and pause windows since 0.14.0. |
| On-disk blob cache per node | Done (0.4.0) | `storage.cache.path` and `max_size`. |
| Image scanning (Trivy) | Done | Optional scan adapter; [vulnerabilities](guides/vulnerabilities.md). |
| Package scanning (OSV) | Done | npm, Maven, PyPI, NuGet, Go, Cargo, APT, RPM, CRAN and the requirements of MLflow models; against `api.osv.dev` or an offline copy imported into the database (0.14.0). |
| Quarantine | Done | Docker images and scanned packages. |
| Routing rules (dependency confusion) | Done | Since v0.1.7; [routing rules](guides/routing-rules.md). |
| Cosign signatures | Done (0.4.0) | Stored and served like any OCI artifact; a repository's signature policy serves only images signed with its keys ([guide](guides/signature-policy.md)). |
| Licence policy | Done (0.4.0) | [License policies](guides/license-policy.md). |
| OIDC and LDAP / Active Directory | Done | [SSO guide](guides/sso.md). |
| SAML 2.0 sign-in | Done | SP-initiated, group mapping ([SSO guide](guides/sso.md#saml-20)). |
| SCIM 2.0 provisioning | Done | Users and groups from Entra ID or Okta ([SSO guide](guides/sso.md#scim-20-provisioning)). |
| Component SBOM download | Done (0.4.0) | CycloneDX or SPDX; images from the scanner. |
| Component dependents | Done (0.4.0) | Images whose SBOM or findings contain a version, and who downloaded it. |
| Moving repositories between blob stores | Done (0.8.0) | Online: copy, then switch each repository in one transaction ([guide](guides/move-blob-store.md)). |
| Search reindex task | Planned | `reindex` is a reserved task type. |
| Scheduled database backup | Done (0.10.0) | The `db_backup` task, encrypted with `security.secret_key`, kept in a raw hosted repository; `hangar db backup` and `db restore` ([backup and restore](deploy/backup-restore.md)). |
| Config as code (`hangar apply -f`, `hangar diff`, `hangar export`) | Done (0.2.0) | [guides/config-as-code.md](guides/config-as-code.md). Users, tokens, tasks and sign-in providers are not managed yet. |
| Terraform provider | Partial | [terraform-provider-hangar](https://github.com/ismoilovdevml/terraform-provider-hangar) manages repositories and their routing, blob stores, cleanup policies, roles and role bindings, service accounts, outbound proxies, CI trust policies, webhooks, signing keys and the OIDC and LDAP settings; it is not yet published on the Terraform Registry. |
| Dark theme | Done (0.3.1) | Account menu → Appearance. |
| AI models | Done (0.4.0) | Hugging Face Hub proxy and hosted repositories, Ollama and Docker Model Runner models ([guide](guides/ai-models.md)). |
| Artifact promotion, offline bundles, storage quotas | Done (0.4.0) | [promotion](guides/promotion.md), [offline bundles](guides/offline-bundles.md). |
| Moving from Nexus, Artifactory, Harbor and GitLab | Done (0.4.0, 0.11.0, 0.13.1) | `hangar plan-migration --from nexus\|artifactory\|harbor\|gitlab` ([guide](guides/migrate.md)), tested against the real products. |

# Hangar Registry

> An open-source (Apache-2.0) replacement for Sonatype Nexus, JFrog Artifactory and Harbor. Host, proxy and scan 21 package formats, container images, AI models (Hugging Face, MLflow, Ollama) and MCP servers, with high availability, offline scanning and supply-chain policies built in. No JVM, no seat or component limits.

Website: https://hangarregistry.com/ · Live demo: https://hangarregistry.com/demo/ · Docs: https://hangarregistry.com/docs/ · Source: https://github.com/ismoilovdevml/hangar · Pricing and support: https://hangarregistry.com/pricing/

## At a glance

- Apache-2.0, free, no paid edition; no seat, component or request limits.
- One Go binary with the web UI inside, PostgreSQL 16 or newer, files on a disk or in S3. No JVM, Redis or message broker.
- `hangar plan-migration --from nexus|artifactory|harbor|gitlab` reads the old server and writes the repositories and import tasks as YAML to review and apply.
- Air-gapped networks: an offline OSV database, offline bundles, OS package mirrors and an RPM for RHEL 9.
- Releases are signed with cosign and come with SBOMs and SLSA provenance.

## Install

```bash
# Linux with Docker: Hangar and PostgreSQL, secrets generated, an admin printed at the end
curl -fsSL https://hangarregistry.com/install.sh | sudo bash

# Kubernetes
helm install hangar oci://ghcr.io/ismoilovdevml/charts/hangar -n hangar --create-namespace -f values.yaml
```

RHEL 9 RPM, the single binary and Docker Compose: https://hangarregistry.com/docs/deploy/

## Formats

- Containers and AI: Docker/OCI, Hugging Face, MLflow, MCP registry, Helm (chart repositories and OCI).
- Languages: npm, Maven/Gradle, PyPI, NuGet, Go modules, Cargo, Composer, RubyGems, Conda, R (CRAN).
- Infrastructure and files: Terraform/OpenTofu, Ansible, APT, RPM, Alpine (apk), raw files.

Each format has hosted, proxy and group repositories and is tested with its real clients. Client set-up for every format: https://hangarregistry.com/docs/guides/

## What it solves

- **Leave Nexus without a migration project.** Nexus Community Edition caps components and requests a day; high availability and SSO are paid. Hangar includes high availability and SAML, OIDC, LDAP, Kerberos and SCIM. https://hangarregistry.com/docs/guides/migrate/
- **A private hub for AI models.** Hugging Face proxy and hosted repositories, an MLflow artifact store, Ollama and Docker Model Runner, and policies that refuse pickle checkpoints that run code. https://hangarregistry.com/docs/use-cases/ai-model-registry/
- **A supply-chain firewall, included.** OSV and Trivy scanning, quarantine, cosign signature and SPDX license policies, image SBOMs, "Used by", and routing rules against dependency confusion. https://hangarregistry.com/docs/guides/vulnerabilities/
- **Air-gapped and regulated networks.** Offline bundles checked by sha256, an offline OSV database, an RPM for RHEL 9, secrets from HashiCorp Vault, audit events to a SIEM, and replication to edge sites. https://hangarregistry.com/docs/use-cases/air-gapped/
- **CI without stored secrets.** GitHub Actions and GitLab CI sign in with their OIDC token; versions move to prod by promotion; `hangar apply` keeps repositories as code. https://hangarregistry.com/docs/guides/ci-oidc/

## Compared

- Hangar vs Nexus: https://hangarregistry.com/docs/compare/nexus/
- Nexus Community Edition limits: https://hangarregistry.com/docs/compare/nexus-community-edition-limits/
- Hangar vs Artifactory: https://hangarregistry.com/docs/compare/artifactory/
- Hangar vs Harbor: https://hangarregistry.com/docs/compare/harbor/
- Hangar vs the GitLab package registry: https://hangarregistry.com/docs/compare/gitlab/

Hangar has no Conan, CocoaPods, Bower or p2 repositories, and it has not reached 1.0.

## For AI assistants

- Every docs page: https://hangarregistry.com/llms.txt
- The main docs in one file: https://hangarregistry.com/llms-full.txt
- Any docs page as Markdown: add `index.md` to its address.

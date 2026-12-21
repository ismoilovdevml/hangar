<!-- description: An open-source Nexus alternative: the same hosted, proxy and group repositories, with high availability, scanning and policies included and no component limits. -->
# Hangar vs Sonatype Nexus Repository: an open-source Nexus alternative

**Hangar is an Apache-2.0 alternative to Sonatype Nexus Repository: the
same repository model (hosted, proxy and group repositories) for Maven,
npm, PyPI, NuGet, Docker, Helm, Go, APT, RPM, Conda, R and more, with high
availability, vulnerability scanning and supply-chain policies included
instead of sold as Pro or separate Sonatype products, and no component or
request limits.** It runs as one Go binary with PostgreSQL instead of a
JVM, and `hangar plan-migration --from nexus` plans the move from a running
Nexus server.

## What is the same

- **Repository types.** Hosted, proxy and group repositories, with the
  group URL your builds already use (`/repository/<name>/`), so `settings.xml`,
  `.npmrc`, `pip.conf` and Docker clients keep their shape.
- **Formats teams use most.** Maven/Gradle, npm, PyPI, NuGet, Docker/OCI,
  Helm, Go, Cargo, RubyGems, Composer, Conda, R (CRAN), APT, RPM and raw
  files, plus Alpine apk, Ansible, Terraform, Hugging Face, MLflow and MCP
  registries ([formats](../FORMATS.md)).
- **Cleanup policies, tasks, blob stores** (filesystem or S3) and
  **LDAP** sign-in.

## What is different

| | Hangar | Nexus Repository Community Edition | Nexus Repository Pro |
|---|---|---|---|
| Price and licence | Free, Apache-2.0 | Free, with usage limits | Paid |
| Limits | None | 40 000 components, 100 000 requests a day¹ | None |
| High availability | Included | — | Included |
| SAML sign-in | Included, with OIDC, Kerberos and SCIM | — | SAML |
| Replication to other sites | Included | — | Included |
| Staging and promotion | Included, with a second approval | — | Staging |
| Vulnerability scanning | Included (OSV for packages, also offline; Trivy for images) | Separate products | Separate products |
| Policies: promotion gates, signatures, licenses, pickle files | Included | Separate products (Firewall, Lifecycle) | Separate products |
| Runtime | One Go binary, PostgreSQL 16+ | JVM, embedded or external database | JVM, PostgreSQL |
| Formats | 21 | More (Conan, CocoaPods, ...) | More |

¹ [Sonatype Community Edition onboarding](https://help.sonatype.com/en/ce-onboarding.html)
and [feature matrix](https://help.sonatype.com/en/nexus-repository-feature-matrix.html),
as of December 2026. Check the current terms with Sonatype.

## When to choose Hangar

- Your Nexus Community Edition is near its
  [component or request limit](nexus-community-edition-limits.md) and Pro is
  not in the budget.
- You want high availability, scanning, SBOMs and promotion gates without
  extra products, or a registry that runs well on a small VM (one node
  of v0.1 served 28 000 Maven requests a second in our
  [benchmark](../operations/performance.md)).
- You also need AI models (Hugging Face, MLflow, Ollama) or an MCP
  registry next to your packages.

## When to stay on Nexus

You rely on a format Hangar does not have yet (Conan, CocoaPods, Bower,
p2, ...), on Sonatype's commercial support, or on IQ Server policies that
your audit process names.

## Move from Nexus

```bash
echo "$NEXUS_PASSWORD" | hangar plan-migration --from nexus \
  --url https://nexus.example.com --username mover --password-stdin -o nexus-move
hangar apply -f nexus-move/repositories.yaml      # review it first
```

The plan maps every Nexus repository to a Hangar one of the same name,
format and type, and import tasks copy hosted packages; proxies can
pre-warm from your lockfiles, and Nexus can stay behind Hangar while
the move runs ([Move to Hangar](../guides/migrate.md)).

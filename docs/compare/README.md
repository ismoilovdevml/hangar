<!-- description: Hangar Registry compared with Sonatype Nexus, JFrog Artifactory, Harbor and GitLab: formats, high availability, scanning, policies, limits and licences. -->
# Hangar compared with Nexus, Artifactory and Harbor

**Hangar is a free, Apache-2.0, self-hosted registry for packages, container
images and AI models that covers what teams usually buy Sonatype Nexus
Repository Pro or JFrog Artifactory for — many formats, high availability,
vulnerability scanning and supply-chain policies — in one Go binary with
PostgreSQL.** It is younger than those products (it has not reached 1.0),
so check that the formats and features you need are in the table before
you move.

| | Hangar | Sonatype Nexus Repository¹ | JFrog Artifactory¹ | Harbor¹ |
|---|---|---|---|---|
| Formats | 21: Docker/OCI (with AI models), npm, Maven, PyPI, NuGet, Go, Cargo, Composer, RubyGems, Conda, CRAN (R), MLflow, Ansible, Terraform, Helm, Hugging Face, MCP registry, APT, RPM, Alpine (apk), raw | More than Hangar (adds e.g. Conan, CocoaPods) | 30+ package types in the commercial editions; the open-source edition covers Maven/Gradle/Ivy/SBT and generic files | OCI artifacts only: container images, Helm charts and other OCI artifacts |
| AI models | Hugging Face Hub proxy and hosted, MLflow artifact store, Ollama and Docker Model Runner, pickle scanning, ML-BOMs | Hugging Face proxy | Hugging Face and ML models in paid editions | As OCI artifacts |
| Runtime | One Go binary with the web UI built in, PostgreSQL, a filesystem or S3 | Java (JVM) | Java (JVM) | Several Go services (core, job service, registry, portal) with PostgreSQL and Redis |
| High availability | Included: stateless nodes behind a load balancer | Paid Pro edition | Paid Enterprise editions | Several instances sharing external PostgreSQL, Redis and storage |
| Vulnerability scanning | Included: OSV for packages (online or an offline copy), Trivy for images | Separate paid Sonatype products | JFrog Xray, a separate paid product | Trivy for images, included |
| Supply-chain policies | Included: promotion with a vulnerability gate, signature, license and pickle policies, SBOMs | Sonatype Repository Firewall and Lifecycle, separate paid products | JFrog Xray and Curation, separate paid products | Cosign signature enforcement and immutable tags |
| Usage limits | None | Community Edition: 40 000 components and 100 000 requests a day | Open-source edition: few formats | None |
| Enterprise sign-in | Included: SAML 2.0, OIDC, LDAP, Kerberos, SCIM 2.0 | LDAP; SAML in Pro | SAML and SCIM in Enterprise X | OIDC and LDAP / Active Directory |
| Replication to other sites | Included, with bandwidth limits and quiet hours | Pro | Enterprise X | Included, between OCI registries |
| Licence | Apache-2.0, free | Community Edition free with limits, Pro paid | AGPL-3.0 open-source edition, paid subscriptions | Apache-2.0, CNCF graduated |

¹ From the vendors' public documentation as we understand it in December
2026; not tested by this project. Editions, limits and licences change:
check with the vendor ([Sonatype](https://help.sonatype.com/en/ce-onboarding.html),
[feature matrix](https://help.sonatype.com/en/nexus-repository-feature-matrix.html),
[JFrog](https://jfrog.com/open-source/), [pricing](https://jfrog.com/pricing/), [Harbor](https://goharbor.io/)).

## Detailed comparisons

- [Hangar vs Sonatype Nexus Repository](nexus.md): an open-source Nexus alternative
- [Nexus Community Edition limits](nexus-community-edition-limits.md): what counts, how to check, what to do
- [Hangar vs JFrog Artifactory](artifactory.md): an open-source Artifactory alternative
- [Hangar vs Harbor](harbor.md): when you need more than container images
- [Hangar vs the GitLab package registry](gitlab.md): one registry next to GitLab's code and CI

## Use cases

- [Self-hosted AI model registry](../use-cases/ai-model-registry.md): Hugging Face, MLflow and Ollama models behind one access policy
- [Air-gapped and offline registry](../use-cases/air-gapped.md): every package a closed network needs, with vulnerability scanning offline

## Moving

`hangar plan-migration --from nexus|artifactory|harbor|gitlab` reads the
old server's repositories, writes the matching Hangar repositories and the
import tasks that copy the packages, and can keep the old registry behind
Hangar while it moves ([Move to Hangar](../guides/migrate.md)).

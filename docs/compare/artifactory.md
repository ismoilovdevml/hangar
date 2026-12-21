<!-- description: An open-source Artifactory alternative: 21 formats in one Go binary, with high availability, vulnerability scanning, SBOMs and policies included. -->
# Hangar vs JFrog Artifactory: an open-source Artifactory alternative

**Hangar is an Apache-2.0, self-hosted alternative to JFrog Artifactory:
21 package, container and AI model formats in one Go binary with
PostgreSQL, with high availability, vulnerability scanning (OSV and Trivy),
SBOMs, signature, license and promotion policies included — features that
Artifactory spreads over paid editions, Xray and Curation.** The open-source
edition of Artifactory covers Maven, Gradle, Ivy, SBT and generic files;
Hangar's free edition is the whole product.

## Feature by feature

| | Hangar | Artifactory open-source edition¹ | Artifactory paid editions¹ |
|---|---|---|---|
| Licence | Apache-2.0 | AGPL-3.0 | Commercial |
| Formats | 21: Docker/OCI, npm, Maven, PyPI, NuGet, Go, Helm, Cargo, Composer, RubyGems, Conda, CRAN, Ansible, Terraform, Hugging Face, MLflow, MCP, APT, RPM, Alpine, raw | Maven, Gradle, Ivy, SBT, generic | 30+ |
| High availability | Included | — | Enterprise |
| Vulnerability scanning and SBOMs | Included | — | Xray (separate) |
| Blocking malicious or unwanted packages | Routing rules, license, signature and pickle policies, quarantine | — | Curation (separate) |
| Replication to edge and DR sites | Included, with bandwidth limits | — | Enterprise |
| Runtime | One Go binary, PostgreSQL | JVM | JVM, several services |

¹ [JFrog open-source downloads](https://jfrog.com/open-source/), as of
December 2026. Check the current editions with JFrog.

## When to choose Hangar

- You run the Artifactory open-source edition and need npm, PyPI, Docker,
  Helm or Go next to Maven without a subscription.
- You pay for Artifactory mainly for high availability, Xray scanning or
  replication, and want those self-hosted without per-server pricing.
- You want one place for packages and AI models: Hugging Face mirrors,
  MLflow model artifacts and Ollama models, with pickle scanning.

## When to stay on Artifactory

You depend on formats Hangar does not have (Conan, CocoaPods, Bazel, ...),
on JFrog Pipelines or Distribution, or on JFrog's commercial support.

## Move from Artifactory

```bash
echo "$ARTIFACTORY_TOKEN" | hangar plan-migration --from artifactory \
  --url https://northwind.jfrog.io/artifactory --username mover --password-stdin -o artifactory-move
hangar apply -f artifactory-move/repositories.yaml
```

Local, remote and virtual repositories become hosted, proxy and group
repositories of the same names; tested against Artifactory, Artifactory
OSS and the JFrog Container Registry ([Move to Hangar](../guides/migrate.md)).

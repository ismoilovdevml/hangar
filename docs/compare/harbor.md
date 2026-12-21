<!-- description: Hangar vs Harbor: container images with Trivy scanning and cosign policies, plus npm, Maven, PyPI, Hugging Face and 16 more formats in one registry. -->
# Hangar vs Harbor: container images and every other package

**Harbor is an excellent CNCF registry for container images and other OCI
artifacts; Hangar stores those too (with Trivy scanning, cosign signature
policies and replication) and adds 20 more formats — npm, Maven, PyPI,
NuGet, Go, Helm chart repositories, APT, RPM, Alpine, Hugging Face, MLflow
and others — in one Go binary with PostgreSQL, without Redis.** Choose
Hangar when one registry should serve your images and the packages they
are built from.

| | Hangar | Harbor¹ |
|---|---|---|
| Licence | Apache-2.0 | Apache-2.0, CNCF graduated |
| Formats | Docker/OCI and 20 package and model formats | OCI artifacts: images, Helm charts (OCI), other OCI artifacts |
| Proxy caches | Docker Hub, GHCR, Quay and every package registry (npm, PyPI, Maven, ...) | Container registries |
| Scanning | Trivy for images, OSV for packages | Trivy for images |
| Signatures | Cosign (keys and keyless), enforced per repository | Cosign and Notation |
| Services | One binary and PostgreSQL | Core, job service, registry, portal, PostgreSQL, Redis |
| High availability | Stateless nodes on PostgreSQL | Several instances sharing PostgreSQL, Redis and storage |

¹ [goharbor.io](https://goharbor.io/), as of December 2026.

## Move from Harbor

`hangar plan-migration --from harbor` plans projects as Docker
repositories and proxy-cache projects as proxies, and import tasks copy the
images ([Move to Hangar](../guides/migrate.md)).

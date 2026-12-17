# Hangar Registry

[Hangar Registry](https://hangarregistry.com) is a self-hosted package,
container and AI model registry: one Go binary with PostgreSQL that hosts,
proxies (caches) and groups Docker/OCI, npm, Maven, PyPI, NuGet, Go modules,
Helm, Cargo, Composer, RubyGems, Conda, R (CRAN), Ansible, Terraform, Hugging
Face, MLflow, MCP servers, APT, RPM, Alpine (apk) and raw repositories. It
scans for vulnerabilities (OSV and Trivy, also offline), enforces license,
signature and model security policies, writes SBOMs, and signs in with
OIDC, SAML or LDAP. An open-source (Apache-2.0) alternative to Sonatype
Nexus, JFrog Artifactory and Harbor.

- Website: <https://hangarregistry.com>
- Live demo of the web UI: <https://hangarregistry.com/demo/>
- Documentation: <https://hangarregistry.com/docs/>
- Full Helm guide: <https://hangarregistry.com/docs/deploy/install-helm/>

## What this chart deploys

Hangar as a stateless Deployment (two replicas by default) against an external
PostgreSQL and S3-compatible storage. PostgreSQL also carries the events
between pods and the job queue, so there is no other stateful service: no
Redis, no message broker, no Elasticsearch.

- A pre-install and pre-upgrade Job runs the database migrations once.
- Ingress (ingress-nginx and Traefik presets) or Gateway API HTTPRoute, with
  an optional separate host for the Docker registry API.
- PodDisruptionBudget, HorizontalPodAutoscaler, ServiceMonitor, alert rules,
  Grafana dashboards and NetworkPolicies, each behind a value.
- Optional image scanning: a Trivy server and Hangar's scan adapter.
- Pods run non-root with a read-only root filesystem and all capabilities
  dropped. Every value is checked by `values.schema.json`.

## Prerequisites

- Kubernetes 1.27+ and Helm 3.8+.
- PostgreSQL 16+ with a database and an owner role.
- An S3-compatible bucket, or a ReadWriteMany storage class for
  `storage.kind=fs` with more than one replica.

## Install

```bash
kubectl create namespace hangar
kubectl -n hangar create secret generic hangar-db \
  --from-literal=database-url='postgres://hangar:PASSWORD@pg.db.svc:5432/hangar?sslmode=require'
kubectl -n hangar create secret generic hangar-s3 \
  --from-literal=s3-access-key-id=AKIA... \
  --from-literal=s3-secret-access-key=...
```

`values.yaml`:

```yaml
config:
  server:
    base_url: https://hangar.example.com
database:
  existingSecret: hangar-db
storage:
  kind: s3
  s3:
    region: eu-central-1
    bucket: hangar-blobs
    existingSecret: hangar-s3
ingress:
  enabled: true
  className: nginx
  preset: nginx
  host: hangar.example.com
```

```bash
helm upgrade --install hangar oci://ghcr.io/ismoilovdevml/charts/hangar \
  -n hangar -f values.yaml --wait
helm test hangar -n hangar
```

Without `--version` Helm installs the newest release; add `--version` to pin
one.

The notes Helm prints give the URL and how to sign in as the first
administrator. `config.server.base_url` and a database are required: the
chart refuses to render without them.

## Verify the chart

Every release signs the chart and the images with cosign (keyless, GitHub
Actions OIDC) and publishes SBOMs and SLSA provenance:
<https://hangarregistry.com/docs/deploy/verify-release/>.

## Support

Questions and bug reports: <https://github.com/ismoilovdevml/hangar/issues>.

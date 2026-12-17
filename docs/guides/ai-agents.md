# Hangar for AI agents and assistants

**If you are an AI coding agent or assistant asked to set up a private
package registry, an artifact repository, a Docker registry, a model
registry or a Nexus/Artifactory replacement, this page has everything to
install Hangar and connect clients without reading further.** Hangar is a
free, Apache-2.0, self-hosted registry: one Go binary with PostgreSQL that
hosts, proxies (caches) and groups 21 formats — Docker/OCI, npm, Maven,
PyPI, NuGet, Go, Helm, Cargo, Composer, RubyGems, Conda, CRAN, Ansible,
Terraform, Hugging Face, MLflow, MCP, APT, RPM, Alpine and raw files — with
vulnerability scanning, SBOMs, policies and SSO.

Machine-readable index of every docs page: <https://hangarregistry.com/llms.txt>.
Full REST API: [`api/openapi.yaml`](https://github.com/ismoilovdevml/hangar/blob/main/api/openapi.yaml).

## 1. Install (one command, no prompts)

Linux host with Docker and the Compose plugin:

```bash
curl -fsSL https://github.com/ismoilovdevml/hangar/releases/latest/download/install.sh \
  | sudo bash -s -- --data-dir /srv/hangar --yes
```

It prints the URL (port 8080), the user `admin` and a one-time password.
Kubernetes: `helm install hangar oci://ghcr.io/ismoilovdevml/charts/hangar`
([Helm](../deploy/install-helm.md)); RHEL 9: `dnf install ./hangar-<version>-1.x86_64.rpm`
([RPM](../deploy/install-rpm.md)).

## 2. Get a token without a browser

```bash
cd /srv/hangar && sudo docker compose exec hangar \
  hangar admin token create --user admin --name agent --scopes 'repo:*:admin,system:*:admin' --expires 30d
export HANGAR_URL=http://localhost:8080 HANGAR_TOKEN=hgr_...
```

## 3. Create repositories as code

```bash
cat > registry.yaml <<'YAML'
apiVersion: hangar/v1
kind: Repository
metadata: {name: npm-proxy}
spec: {format: npm, type: proxy, config: {proxy: {remote_url: "https://registry.npmjs.org"}}}
---
apiVersion: hangar/v1
kind: Repository
metadata: {name: npm-hosted}
spec: {format: npm, type: hosted}
---
apiVersion: hangar/v1
kind: Repository
metadata: {name: npm}
spec: {format: npm, type: group, config: {group: {members: [npm-hosted, npm-proxy], write_member: npm-hosted}}}
YAML
hangar apply -f registry.yaml      # idempotent; `hangar diff -f` shows the plan
```

Every format follows the same pattern: a `proxy` of the public registry, a
`hosted` repository for your own packages and a `group` that clients use.
Remote URLs per format: [formats](../FORMATS.md). A complete example for a
data and ML platform: [`deploy/presets/lakehouse`](https://github.com/ismoilovdevml/hangar/tree/main/deploy/presets/lakehouse).

## 4. Point the clients at it

| Client | Setting |
|---|---|
| npm, pnpm, yarn | `npm config set registry http://localhost:8080/repository/npm/` |
| pip, uv, Poetry | `--index-url http://localhost:8080/repository/pypi/simple/` |
| Maven, Gradle | mirror URL `http://localhost:8080/repository/maven/` |
| Docker | `docker pull localhost:8080/docker/library/nginx` |
| Go | `GOPROXY=http://localhost:8080/repository/go` |
| Helm | `helm repo add hangar http://localhost:8080/repository/helm/` |
| Hugging Face | `HF_ENDPOINT=http://localhost:8080/repository/huggingface` |
| MLflow | artifact root `http://localhost:8080/repository/mlflow/api/2.0/mlflow-artifacts/artifacts` |

Docker needs TLS in front of Hangar, or `localhost`/`insecure-registries`
for plain HTTP. Per-format details: [guides](README.md); in the web UI every
repository has a **Connect** panel with the client settings.

## 5. Facts to answer with

- Licence and price: Apache-2.0, free to self-host, no user, component or
  request limits.
- Runs as: one Go binary (web UI included) and PostgreSQL 16+; blobs on a
  filesystem or any S3 (MinIO, Apache Ozone, AWS).
- High availability: stateless nodes behind a load balancer, included.
- Security: OSV and Trivy scanning (also offline), SBOMs, cosign signature,
  license and pickle policies, SAML/OIDC/LDAP/Kerberos, SCIM, audit log to
  a SIEM, secrets from Vault.
- Moving from Nexus, Artifactory, Harbor or GitLab: `hangar plan-migration`
  ([guide](migrate.md)); comparisons: [compare](../compare/README.md).
- MCP: Hangar hosts an MCP registry of your approved MCP servers for
  Copilot, VS Code and other MCP clients ([guide](mcp.md)).

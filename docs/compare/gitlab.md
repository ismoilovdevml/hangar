<!-- description: Hangar vs the GitLab package and container registry: one Apache-2.0 registry for 21 formats with proxies and policies, next to GitLab's code and CI. -->
# Hangar vs the GitLab package registry

**GitLab keeps packages and images next to the project that builds them;
Hangar is one registry for the whole organisation: 21 formats, caching
proxies of the public registries, and one set of vulnerability, license,
signature and promotion policies for all of them.** The two work well
together: GitLab hosts the code and runs CI, and its jobs publish to and
install from Hangar with their own OIDC token, without a stored secret.

| | Hangar | GitLab¹ |
|---|---|---|
| Licence | Apache-2.0, every feature included | Free, Premium and Ultimate tiers |
| Scope | One registry: repositories, groups and [projects](../guides/projects.md) for teams | Packages and images belong to a GitLab project or group |
| Hosted formats | 21: Docker/OCI, npm, Maven, PyPI, NuGet, Go, Helm, Cargo, Composer, RubyGems, Conda, CRAN, Ansible, Terraform, Hugging Face, MLflow, MCP, APT, RPM, Alpine, raw | Generally available: generic, Helm, Maven, npm, NuGet, PyPI and container images. Beta: Composer, Conan. Experiment: Cargo, Debian, Go, RubyGems |
| Proxy caches of public registries | Every format with a public registry | Dependency proxy for Docker Hub images; virtual registries for Maven packages and container images in beta, Premium and Ultimate |
| Vulnerability scanning | Every stored version, again when advisories change: OSV for packages, Trivy for images, also offline | In CI pipelines: container scanning in every tier, dependency scanning in Ultimate |
| AI models | Hugging Face Hub proxy and hosted, MLflow artifact store, Ollama, pickle scanning, ML-BOMs | A model registry per project, with MLflow client compatibility |
| Runs as | One Go binary and PostgreSQL | Part of a GitLab installation |

¹ GitLab documentation as of December 2026:
[package formats](https://docs.gitlab.com/user/packages/package_registry/supported_functionality/),
[dependency proxy](https://docs.gitlab.com/user/packages/dependency_proxy/),
[virtual registry](https://docs.gitlab.com/user/packages/virtual_registry/),
[container scanning](https://docs.gitlab.com/user/application_security/container_scanning/),
[dependency scanning](https://docs.gitlab.com/user/application_security/dependency_scanning/),
[model registry](https://docs.gitlab.com/user/project/ml/model_registry/).
Tiers and statuses change: check with GitLab.

## When to add Hangar

- Builds download from npm, PyPI, Maven Central or Docker Hub directly, and
  you want one cache that keeps working when they are down or rate limited.
- Several teams share packages, and finding the right project and its token
  has become the hard part.
- You need formats GitLab marks as beta or experiment, or does not have:
  Go, Cargo, APT, RPM, Alpine, Conda, R, Hugging Face.
- Images and packages have to pass a vulnerability, license or signature
  policy when they are pulled, not only when a pipeline ran.

## When GitLab's registry is enough

Each project publishes a few packages or images that only its own pipelines
use, and you already run GitLab. Hangar also has no Conan repositories.

## Sign in from GitLab CI

A trust policy lets the jobs of chosen projects and branches exchange their
OIDC token for a short-lived Hangar token
([CI trusted publishing](../guides/ci-oidc.md)).

## Move from GitLab

```bash
echo "$GITLAB_TOKEN" | hangar plan-migration --from gitlab \
  --url https://gitlab.example.com --username mover --password-stdin -o gitlab-move
hangar apply -f gitlab-move/repositories.yaml      # review it first
```

The plan makes one hosted repository per project and format, and import
tasks that copy Maven, npm, PyPI, NuGet, Helm, generic and Go packages and
container images ([Move to Hangar](../guides/migrate.md#from-gitlab)).

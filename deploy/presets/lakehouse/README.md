# Preset: data and ML platform without internet access

Everything a lakehouse platform (Spark, Trino, Flink, Airflow, Iceberg,
Jupyter, R, MLflow, Hugging Face models) needs from one Hangar, for clusters
whose hosts and pods cannot reach the internet. Apply it to a new server,
then point the clients at the group URLs.

```bash
export HANGAR_URL=https://hangar.example.com HANGAR_TOKEN=hgr_...   # system admin
export SECURITY_MAILTO=mailto:secops@example.com                     # 30-notifications.yaml
hangar diff  -f deploy/presets/lakehouse --apply-set lakehouse
hangar apply -f deploy/presets/lakehouse --apply-set lakehouse
```

Applying it again changes nothing; edit the files and apply to change the
platform, `--prune` to delete what you removed from them
([config as code](../../../docs/guides/config-as-code.md)).

| File | What it creates |
|---|---|
| `00-roles.yaml` | `platform-reader`, `data-engineer`, `ml-engineer`, `security-auditor` |
| `10-repositories.yaml` | 26 repositories: groups `maven`, `pypi`, `npm`, `docker`; proxies of Maven Central, PyPI, conda-forge, npm, CRAN, Docker Hub, the Airflow and Trino charts, Alpine, Debian, Ubuntu, Rocky Linux 9, Hugging Face; hosted repositories for your jars, Python, R and npm packages, images, charts and the MLflow artifact store |
| `20-cleanup.yaml` | SNAPSHOT and image tag cleanup |
| `30-notifications.yaml` | an email to the security team for quarantine and new vulnerabilities |

Policies it sets:

- Proxies of Maven Central, PyPI and npm scan every version they cache and
  quarantine the ones with a critical vulnerability; Docker Hub images and
  the hosted repositories are scanned as they arrive.
- Hugging Face models with code beyond tensors in pickle files are refused,
  and so are `trust_remote_code` files; MLflow refuses such model files
  too and scans the pinned requirements of every model.
- Released versions cannot be overwritten (`allow_once`), except SNAPSHOT
  jars and image tags.

Before applying:

- Every repository uses the blob store `default`. For S3 or Apache Ozone,
  add a `BlobStore` document and change `blob_store`
  ([S3-compatible servers](../../../docs/deploy/requirements.md#s3-compatible-servers)).
- Without internet access at the server either, run the proxies in offline
  mode and fill them with [offline bundles](../../../docs/guides/offline-bundles.md),
  and import the [offline OSV database](../../../docs/guides/vulnerabilities.md#offline-osv-database)
  for scanning.
- The email needs `smtp.*` in the server's configuration
  ([webhooks](../../../docs/guides/webhooks.md#create-a-webhook)).

Clients:

| Tool | Setting |
|---|---|
| Maven, Gradle, sbt, Spark `--repositories` | `https://hangar.example.com/repository/maven/` |
| pip, uv, Poetry | `https://hangar.example.com/repository/pypi/simple/` |
| conda, mamba | channel `https://hangar.example.com/repository/conda-forge/` |
| npm | `https://hangar.example.com/repository/npm/` |
| R | `options(repos = c(CRAN = "https://hangar.example.com/repository/cran-proxy/"))` |
| Docker, containerd, Kubernetes | `hangar.example.com/docker/<image>` |
| Helm | `https://hangar.example.com/repository/helm-airflow/`, `.../helm-trino/` |
| apk, apt, dnf | `.../repository/alpine/v3.25/main`, `.../debian`, `.../ubuntu`, `.../rocky9-baseos/` |
| Hugging Face | `HF_ENDPOINT=https://hangar.example.com/repository/huggingface` |
| MLflow | `--default-artifact-root https://hangar.example.com/repository/mlflow/api/2.0/mlflow-artifacts/artifacts` |

# MLflow artifact store

Hangar keeps the files of MLflow runs, logged models and registered model
versions: an `mlflow` repository is an MLflow artifact root that clients
write to and read from directly. The tracking server keeps experiments,
runs, metrics and the model registry in its database; the model weights,
`MLmodel` files, environments and every other artifact sit in Hangar, with
sha256 checksums, access control, quotas, quarantine and audit, next to the packages and images the models are served with.

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<user>`, `<token>`: your user name and a personal access token
  (`hgr_...`); runs need write access to log artifacts.

The artifact root of a repository `<repo>` is
`https://hangar.example.com/repository/<repo>/api/2.0/mlflow-artifacts/artifacts`.

## Repository

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "mlflow", "format": "mlflow", "type": "hosted"}'
```

`mlflow` repositories are hosted only. A file is not replaced by other
bytes under the default write policy `allow_once`; MLflow writes each
artifact once, so this holds for runs and models. Use `allow` if your code
logs the same artifact path twice.

## Tracking server

Give the server Hangar as its default artifact root, and do not let it
proxy artifacts:

```bash
mlflow server \
  --backend-store-uri postgresql://mlflow@db.example.com/mlflow \
  --default-artifact-root https://hangar.example.com/repository/mlflow/api/2.0/mlflow-artifacts/artifacts \
  --no-serve-artifacts
```

New experiments get `<root>/<experiment id>` as their artifact location;
one experiment can use another repository:

```python
mlflow.create_experiment("churn",
    artifact_location="https://hangar.example.com/repository/mlflow-churn/api/2.0/mlflow-artifacts/artifacts/churn")
```

Experiments created before the change keep their old location.

## Clients

MLflow sends the same credentials to the tracking server and to the
artifact root:

```bash
export MLFLOW_TRACKING_URI=https://mlflow.example.com
export MLFLOW_TRACKING_USERNAME=<user>
export MLFLOW_TRACKING_PASSWORD=<token>
```

(`MLFLOW_TRACKING_TOKEN=<token>` sends a bearer token instead.) MLflow does
not support different credentials for the two, so run the tracking server
without its own authentication, behind a proxy that accepts the same
users, or with users whose MLflow passwords are their Hangar tokens.

Then everything works as usual:

```python
import mlflow
with mlflow.start_run():
    mlflow.log_metric("auc", 0.91)
    mlflow.sklearn.log_model(model, name="model", registered_model_name="churn")

model = mlflow.pyfunc.load_model("models:/churn/1")   # read from Hangar
```

`mlflow artifacts download`, `mlflow.artifacts.download_artifacts`,
`MlflowClient().list_artifacts` and `mlflow gc` (which deletes the files of
deleted runs) go to Hangar too.

## Layout and what Hangar does with it

| Path under the root | Holds |
|---|---|
| `<experiment>/<run>/artifacts/...` | a run's artifacts |
| `<experiment>/models/<model id>/artifacts/...` | a logged model (MLflow 3), which registered versions point at |

- **One component per run and per logged model**, named by its id in the
  experiment's namespace, with all its files; search, browse, labels,
  retention and quarantine work on them. A quarantined run or model cannot
  be downloaded, so a model version found unsafe is blocked for every
  `load_model`.
- **Model files are scanned** on upload. Pickle files (`.pkl`, `.joblib`,
  `.pt`, `.pth`, `.bin`, `.ckpt`) and Keras models can run code when
  `load_model` reads them; Hangar records what each one imports and lists
  the run's or model's `unsafe_files`. The repository setting `pickle`
  decides what happens to one that imports more than tensors and arrays
  need (`os.system`, `builtins.eval`, ...):

  | `pickle` | Upload of an unsafe file |
  |---|---|
  | `allow` (default) | stored, listed in `unsafe_files` |
  | `scan` | refused with 403; `log_model` fails |
  | `deny` | every pickle and Keras `Lambda` model refused; only safetensors, ONNX and other formats without code |

  ```bash
  curl -X POST https://hangar.example.com/api/v1/repositories \
    -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
    -d '{"name": "mlflow-prod", "format": "mlflow", "type": "hosted",
         "config": {"format": {"pickle": "scan"}, "scan_on_arrival": true}}'
  ```

- **Dependencies are scanned.** The pinned versions in a run's or model's
  `requirements.txt` and `conda.yaml` (`name==version`, as
  `mlflow.<flavor>.log_model` writes them) are checked against OSV's PyPI
  advisories like any Python package: findings appear on the run or model
  with "required by the model (requirements.txt)", policies can quarantine
  it, and the fix plan gives the `pip install` that upgrades. Turn on
  `scan_on_arrival` in the repository's config to scan each model as it is
  logged.
- **SBOM.** `GET /api/v1/components/{id}/sbom` of a model is a CycloneDX
  document whose main component is a `machine-learning-model`, with the
  pinned requirements as `pkg:pypi` libraries.
- **Deleting** a file or a directory through MLflow deletes it in Hangar;
  a run or model whose last file goes is deleted too. The artifact root as
  a whole is never deleted through the MLflow API.

## Limits

- Multipart and presigned transfers are not offered: MLflow asks for them,
  gets 404 and uploads and downloads each file in one request (up to 64 GB
  a file).
- Offline bundles carry components, and runs and logged models are
  components, but moving an `mlflow` repository with a bundle is not tested
  yet; files outside a run or model (paths of other shapes) are not
  components and are left out.
- The model registry itself (registered models, versions, aliases, stages)
  stays in the MLflow tracking server; Hangar stores the files the versions
  point at.

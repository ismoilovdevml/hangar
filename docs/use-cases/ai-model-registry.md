# Self-hosted AI model registry: Hugging Face, MLflow and Ollama

**Hangar is a self-hosted AI model registry: it mirrors the Hugging Face
Hub for `hf`, `transformers` and `datasets`, hosts your own models, is the
artifact store of MLflow runs and registered model versions, serves Ollama
and Docker Model Runner models, and checks every model file before anyone
loads it.** Models sit next to the Python, container and OS packages they
run with, behind one sign-in, one set of roles and one audit log.

## What it covers

| Need | In Hangar |
|---|---|
| Download models without every GPU node going to the internet | `huggingface` proxy: `HF_ENDPOINT=https://hangar.example.com/repository/huggingface` ([guide](../guides/ai-models.md)) |
| Publish your own models and datasets | Hosted Hugging Face repositories (`hf upload`, Xet and LFS) |
| MLflow experiments, runs and the model registry | `mlflow` repositories as the artifact root of the tracking server ([guide](../guides/mlflow.md)) |
| Local LLMs | Ollama and Docker Model Runner models as OCI artifacts |
| Unsafe model files | Pickle scanning: `pickle: scan` refuses files that run code when loaded (`os.system`, `eval`, ...); `deny` keeps only safetensors, GGUF and other formats without code |
| Vulnerable dependencies of a model | The pinned `requirements.txt` of an MLflow model is scanned against OSV; the SBOM lists them |
| Lineage and provenance | Base model, fine-tunes and quantizations; ML-BOMs (CycloneDX) |
| Gated or remote-code models | `gated: deny`, `remote_code: deny` |
| Model tools for agents | An MCP registry of approved MCP servers ([guide](../guides/mcp.md)) |

## Typical setup

```bash
# GPU nodes and notebooks: models through the cache
export HF_ENDPOINT=https://hangar.example.com/repository/huggingface
hf download Qwen/Qwen3-0.6B

# MLflow: Hangar keeps the artifacts, the tracking server keeps the runs
mlflow server --no-serve-artifacts \
  --default-artifact-root https://hangar.example.com/repository/mlflow/api/2.0/mlflow-artifacts/artifacts
```

A ready set of repositories for a data and ML platform is in
[`deploy/presets/lakehouse`](https://github.com/ismoilovdevml/hangar/tree/main/deploy/presets/lakehouse).

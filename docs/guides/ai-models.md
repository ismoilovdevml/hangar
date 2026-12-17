# AI models: Hugging Face, Ollama, Docker Model Runner and ModelPack

Hangar keeps AI models next to your packages: model weights are large,
immutable files, which is what a registry's cache, sha256 checks, access
control, quotas and offline bundles are for.

| Where the models come from | Hangar repository | Clients |
|---|---|---|
| Hugging Face Hub (models, datasets) | `huggingface` proxy | `hf`, `huggingface_hub`, `transformers`, `datasets`, anything that honours `HF_ENDPOINT` |
| Your own models and datasets, Hub style | `huggingface` hosted | `hf upload`, `upload_folder`, `push_to_hub`; read like the proxy |
| registry.ollama.ai | `docker` proxy on a connector port | `ollama pull` |
| Docker Hub `ai/` models, your own model artifacts | `docker` proxy or hosted | `docker model pull` / `push`, `oras` |
| CNCF ModelPack artifacts | `docker` hosted or proxy | `modctl`, `oras` |
| MLflow runs, logged models and registered versions | `mlflow` hosted ([guide](mlflow.md)) | `mlflow`, the tracking server's artifact root |

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<token>`: a personal access token (`hgr_...`) with read access on the repository.

## Hugging Face Hub

A `huggingface` repository is a proxy of a Hub. The first download of a file
fetches it from huggingface.co; every later one, by anyone, is served from
Hangar. Files are stored per commit, so a cached commit never changes.

### Create the repository

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "hf", "format": "huggingface", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://huggingface.co"}}}'
```

Gated or private models need a Hub token: set `proxy.auth` to
`{"kind": "bearer", "token": "hf_..."}`. Everyone
who may read the Hangar repository then gets those models, so give the
repository the same audience the Hub token has.

### Point the clients at it

```bash
export HF_ENDPOINT=https://hangar.example.com/repository/hf
export HF_TOKEN=<token>          # your Hangar token, not a Hub token

hf download Qwen/Qwen2.5-0.5B-Instruct --local-dir ./qwen
python -c 'from huggingface_hub import snapshot_download; snapshot_download("Qwen/Qwen2.5-0.5B-Instruct")'
python -c 'from transformers import AutoModel; AutoModel.from_pretrained("Qwen/Qwen2.5-0.5B-Instruct")'
vllm serve Qwen/Qwen2.5-0.5B-Instruct
python -m sglang.launch_server --model-path Qwen/Qwen2.5-0.5B-Instruct
```

llama.cpp downloads GGUF models with `-hf` and reads `HF_ENDPOINT` too, but
it sends only tokens shaped like a Hub token (`hf_` and letters and
digits). Write your Hangar token as `hf_hgr` followed by the token without
its `hgr_` (`hgr_AbC…` becomes `hf_hgrAbC…`); Hangar reads both spellings
as the same token:

```bash
HF_TOKEN=hf_hgr${HANGAR_TOKEN#hgr_} llama-server -hf unsloth/SmolLM2-135M-Instruct-GGUF:Q4_K_M
```

What Hangar does:

- **Revisions.** A branch or tag (`main`, `v1.0`) is resolved to its commit
  with the Hub's revision API and trusted for the repository's
  `metadata_ttl` (10 minutes by default); a commit sha is cached forever.
  When the Hub cannot be reached, the last known commit is served.
- **Files.** Each file is downloaded once per commit, checked against the
  size the Hub lists and, for LFS files (the weights), against their sha256.
  Downloads of a file in progress are shared by everyone asking for it.
- **Xet.** Hangar does not offer the Hub's Xet protocol, so clients download
  over plain HTTP from Hangar, whatever the Hub would use. On S3 storage,
  `redirect_downloads` sends clients to the bucket for large files
  ([downloads straight from the bucket](../deploy/high-availability.md#downloads-straight-from-the-bucket-s3)).
- **What you see.** A cached commit is one version of the model
  (`org/name`, version = commit) with its files. The Model card shows the
  Hub's task (pipeline tag), the library that loads it and whether it is
  gated; the version keeps the Hub's tags and its license.

The proxy is read-only; your own models go to a hosted repository.

### Your own models: a hosted repository

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "models", "format": "huggingface", "type": "hosted"}'

export HF_ENDPOINT=https://hangar.example.com/repository/models
export HF_TOKEN=<token>          # write access on the repository

hf upload acme/support-bot ./checkpoint . --commit-message "fine-tuned on tickets"
hf upload acme/tickets ./data . --repo-type dataset
```

```python
from huggingface_hub import HfApi
HfApi().upload_folder(repo_id="acme/support-bot", folder_path="./checkpoint")
model.push_to_hub("acme/support-bot")   # transformers
```

Everyone who may read the repository downloads with the same `HF_ENDPOINT`
and `HF_TOKEN` as from a proxy (`hf download`, `from_pretrained`,
`snapshot_download`, by branch or by commit).

- **Xet.** huggingface_hub uploads through Xet whenever `hf_xet` is
  installed (it is, by default), and Hangar takes it: the client gets a
  storage endpoint of the repository and a one-hour token limited to it,
  uploads its chunks (xorbs) and describes the files (a shard); Hangar
  rebuilds every file from its chunks, checks it against its sha256 and
  stores it as for an LFS upload, so the commit, downloads and policies are
  the same. Without `hf_xet`, or with `HF_HUB_DISABLE_XET=1`, uploads use
  LFS. The chunks are kept too (under `_xet/`, counted in the repository's
  size) so later uploads can reuse them: hf_xet remembers the chunks it
  uploaded for three weeks and leaves them out of later uploads of the same
  content. Chunks no upload used for 30 days are deleted (looked for at
  most hourly, after an upload), so a repository holds its files plus the
  chunks of its last month of uploads. A shard is refused when its files
  add up to more than 1 TiB or 100,000 files, or a range claims more bytes
  than its chunks can hold. Downloads are plain HTTP.
- **Commits.** `hf upload` creates the model (`organization/name`; the
  namespace defaults to your user name) with a first commit holding
  `.gitattributes`, then commits your files. Every commit is a version of
  the model, version = commit sha, with all its files. Commits go to
  `main`: creating other branches or tags is not supported. Unchanged files are not uploaded again: a
  commit that only edits `README.md` sends `README.md`. A commit based on a
  parent that is no longer the branch head is refused (409).
- **Storage.** Files go through LFS and are stored once by sha256; a commit
  may only name content uploaded to this repository or already in its
  parent. Each commit counts all its files toward the repository's size
  (and its quota), though unchanged files share their storage.
- Pull requests (`create_pr`) and groups of huggingface repositories are not
  supported.

### Pickle files

PyTorch checkpoints (`pytorch_model.bin`, `.pt`, `.pth`, `.ckpt`), joblib
files and plain `.pkl` files are Python pickles: loading one with
`torch.load` or `pickle.load` runs whatever Python functions it names, so a
poisoned checkpoint can run `os.system` on every machine that loads it.
safetensors and GGUF files hold tensors only.

A Hugging Face repository's `pickle` setting decides what happens to them:

| `config.format.pickle` | Pickle files |
|---|---|
| `allow` (default) | Served like any file |
| `scan` | Served when the pickle imports only what tensors and arrays need (`torch._utils._rebuild_tensor_v2`, `collections.OrderedDict`, NumPy arrays, ...); one that imports anything else (`os.system`, `builtins.eval`, `subprocess.Popen`, an import the scan cannot follow) is refused with 403 |
| `deny` | Refused with 403; safetensors, GGUF and other formats without code are served |

```bash
curl -X PUT $H/api/v1/repositories/huggingface -H "Authorization: Bearer $HANGAR_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name": "huggingface", "format": "huggingface", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://huggingface.co"}, "format": {"pickle": "scan"}}}'
```

Keras models (`.keras`, `.h5`) name Python objects to rebuild, and a
`Lambda` layer carries Python bytecode that runs when the model loads:
`scan` refuses a model with a `Lambda` layer anywhere in its configuration
(read as JSON, so escapes do not hide it) or a configuration it cannot
read; `deny` refuses every Keras model.

Files without code can still be dangerous to load, and `scan` and `deny`
refuse these as well:

- An ONNX model (`.onnx`) whose tensors keep their data in a file named by
  an absolute path or one that climbs out with `..`: loading it reads, and
  `onnx.save_model` writes, a file elsewhere on the machine
  (CVE-2022-25882, CVE-2024-27318).
- A chat template that can reach Python internals to leave the Jinja
  sandbox: renderers that do not sandbox it, such as llama-cpp-python
  before 0.2.72 (CVE-2024-34359), run what it reaches. Inside the
  template's tags (read with their strings, so a `}}` in a string does not
  end one) the check refuses `__`, strings that start or end with `_` (the
  parts of an assembled `__class__`), escapes other than `\n`, `\r`,
  `\t` and quotes, the `attr` and `format` filters, `chr`, and the
  globals sandbox escapes start from (`cycler`, `joiner`, `lipsum`,
  `self`, `config`, `request`). A real chat template only formats
  messages: 33 current ones (Llama 3.1 and 3.2, Qwen 2.5 and 3, DeepSeek
  V3, Mistral Small, Gemma 3, Phi-4, GLM, Kimi K2, gpt-oss and others)
  pass. Templates are read from a GGUF file's metadata
  (`tokenizer.chat_template`), from `tokenizer_config.json`,
  `chat_template.json` and `.jinja` files; one of those that cannot be
  read is refused.

A model can also ship code that `transformers` runs with
`trust_remote_code=True` (`modeling_*.py`, `configuration_*.py`, native
extensions). `config.format.remote_code: deny` refuses `.py`, `.pyc`,
`.pyo`, `.pyw`, `.so` and `.pyd` files, and any `*config.json` with an
`auto_map` (which points `trust_remote_code` at code, possibly in another
repository), with 403, so such a model cannot load from Hangar; its
weights are served as usual. Refused files are not fetched (code) or not
kept (configurations), so they are not served later nor exported in a
bundle.

`config.format.gated: deny` refuses models whose authors gate access
behind accepting their terms. For licenses, a repository's license policy
reads each model's license (from its card); `commercial_only: true` keeps
CC-BY-NC and research-only models out ([license policies](license-policy.md)).

The scan reads the pickle's opcodes without running them: zip checkpoints
(`torch.save` since PyTorch 1.6) through their `data.pkl`, older ones as
pickle streams. ONNX and GGUF files are walked without reading their
tensor data: a GGUF model's metadata is a few megabytes at the start of
the file. A hosted repository refuses a commit that adds a file its
policy refuses; a proxy refuses to serve one (it stays in the cache, and is
refused while the policy holds). A whole model saved with `torch.save(model)`
imports its Python classes and is refused under `scan`: save the
`state_dict`, or better, safetensors.

## Ollama

registry.ollama.ai is an OCI registry, so a `docker` proxy repository
caches it. Ollama names models `host/namespace/model:tag` and cannot take a
repository name in the path, so the repository needs its own port (or host
name) through a connector.

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "ollama", "format": "docker", "type": "proxy",
       "config": {"anonymous_read": true,
                  "proxy": {"remote_url": "https://registry.ollama.ai"},
                  "connector": {"http_port": 5051}}}'
```

```bash
ollama pull --insecure hangar.example.com:5051/library/qwen2.5:0.5b
ollama cp hangar.example.com:5051/library/qwen2.5:0.5b qwen2.5:0.5b   # optional short name
```

- `--insecure` lets Ollama use the plain-HTTP connector port. Ollama also
  refuses a registry on a private address (10/8, 172.16/12, 192.168/16)
  without it, so on an internal network this is the way to run it.
- Ollama downloads large weights in up to 16 parallel byte ranges. Hangar
  answers each range from the remote while it downloads the whole file into
  the cache once; later pulls come from the cache.
- Ollama does not send credentials to a registry it was not signed in to:
  give the repository `anonymous_read`, and keep the port on your network.

## Docker Model Runner

`docker model` stores models as OCI artifacts (GGUF or safetensors layers
with an `application/vnd.docker.ai.model.config.*` config). Pull Docker
Hub's `ai/` models through your Docker Hub proxy, and push your own to a
hosted repository:

```bash
docker model pull hangar.example.com/docker-hub/ai/smollm2:135M-Q4_K_M
docker model tag ai/smollm2:135M-Q4_K_M hangar.example.com/models/acme/smollm2:1
docker model push hangar.example.com/models/acme/smollm2:1
```

Docker Model Runner talks only HTTPS to registries other than `localhost`,
and it refuses a registry token service on a private or loopback address.
For a Hangar on an internal network, serve it over HTTPS (a TLS terminator
in front is fine) and set

```yaml
docker:
  challenge: basic   # HANGAR_DOCKER_CHALLENGE=basic
```

so `/v2/` asks for HTTP Basic credentials only. docker, podman, crane and
containerd work with either setting.

## CNCF ModelPack

ModelPack artifacts (`artifactType: application/vnd.cncf.model.manifest.v1+json`,
weights in `application/vnd.cncf.model.weight.*` layers) are ordinary OCI
artifacts to Hangar: push them with `modctl` or `oras` to a hosted `docker`
repository and pull them the same way.

```bash
oras pull hangar.example.com/models/acme/qwen2:0.5b
```

The licenses in the ModelPack config become the version's licenses.

## Model facts, licenses and governance

For every tagged model in a `docker` repository Hangar reads the manifest
and its config and records, in the version's `model` attribute (and on the
Model card in the web UI):

| Field | From |
|---|---|
| `runtime` | `ollama`, `docker` (Docker Model Runner) or `modelpack` |
| `format` | `gguf` or `safetensors` |
| `architecture`, `family` | the config (`model_family`, `architecture`, `family`) |
| `parameters` | `model_type` (Ollama), `parameters` (Docker), `paramSize` (ModelPack) |
| `quantization`, `precision` | `file_type` (Ollama), `quantization` (Docker), `quantization` / `precision` (ModelPack) |
| `context_length`, `name` | the GGUF metadata Docker Model Runner records |
| `weights_bytes`, `weight_files` | the weight layers of the manifest |

A proxy reads the config from the remote when the manifest arrives first,
and caches it.

The features that govern packages govern models too:

- [Pickle policies](#pickle-files) refuse checkpoints that run code when
  loaded, or every pickle.
- [License policies](license-policy.md) check a model's licenses: ModelPack
  licenses and the license of a Hugging Face model. Ollama and Docker Model
  Runner artifacts carry their license as a text layer without an
  identifier, so a policy treats them as `unknown`.
- [Storage quotas](README.md#concepts-in-one-minute) cap a hosted model
  repository.
- [Offline bundles](offline-bundles.md) carry model artifacts of `docker`
  repositories to an air-gapped Hangar.
- [Promotion](promotion.md) moves a tested model from staging to prod
  without copying the weights.
- The **SBOM** of a Hugging Face model is an ML-BOM (CycloneDX 1.6): task,
  training datasets, base model and weight files with their SHA-256
  ([SBOMs](vulnerabilities.md#sboms)).
- **Dataset preview.** The Files tab of a dataset version previews its
  Parquet, CSV, TSV and JSON Lines files: columns (with Parquet types), the
  row count and the first 50 rows, read without downloading the file
  (`GET /api/v1/components/{id}/preview?path=`).
- **Lineage.** A Hugging Face model's page shows the models it derives
  from, as its card records them (`base_model`, with `base_model_relation`:
  fine-tune, quantization, adapter, merge) and the copies Hangar holds, and
  the models in Hangar whose card names it as their base: which fine-tunes
  and quantizations of a base model are in use
  (`GET /api/v1/components/{id}/lineage`). A hosted repository reads the
  card from the `README.md` of each commit, as it does the license, task
  and library; a proxy takes them from the Hub.
- Access control, routing rules and audit work as for any repository.

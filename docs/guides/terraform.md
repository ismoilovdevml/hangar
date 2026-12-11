# Terraform and OpenTofu: providers and modules

Hangar serves Terraform and OpenTofu in two ways:

- **Providers** through the provider network mirror protocol. Terraform installs every provider
  (`hashicorp/aws`, your own `registry.acme.io/acme/widget`) from one mirror URL.
- **Modules** through the module registry protocol, with `version` constraints, at the host root:
  `hangar.example.com/<repository>__<namespace>/<name>/<system>`.

Both work with Terraform 1.x and OpenTofu. Terraform talks only HTTPS to mirrors and registries:
Hangar must be reachable over `https://` (a TLS terminator in front of it is fine).

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<token>`: a personal access token (`hgr_...`) with read access; uploads need write access.

URLs of a repository `<repo>`:

| Purpose | URL |
|---|---|
| Provider network mirror | `https://hangar.example.com/repository/<repo>/providers/` |
| Provider upload (hosted) | `https://hangar.example.com/repository/<repo>/providers/<hostname>/<namespace>/<type>/<version>/<file>.zip` |
| Module upload (hosted) | `https://hangar.example.com/repository/<repo>/v1/modules/<namespace>/<name>/<system>/<version>` |
| Module source address | `hangar.example.com/<repo>__<namespace>/<name>/<system>` |

## Repositories

### Hosted

Holds your own providers and modules.

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "terraform-hosted", "format": "terraform", "type": "hosted"}'
```

A repository name may not contain `__`: it separates the repository from the module namespace.

### Proxy (registry.terraform.io or registry.opentofu.org)

A proxy mirrors one provider registry and serves only providers of that registry's hostname.
Make one per registry you use; OpenTofu's `hashicorp/aws` is `registry.opentofu.org/hashicorp/aws`.

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "terraform-registry", "format": "terraform", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://registry.terraform.io", "metadata_ttl": "1h"}}}'
```

- The version list is cached for `metadata_ttl` (default 30 minutes) and served stale while the
  registry is unreachable. A version's archives are cached once downloaded.
- Every archive is checked against the sha256 the registry reports, and that sha256 against the
  `SHA256SUMS` file the provider's publisher signed. The signature is verified with the GPG keys the
  registry lists for the provider. A version whose checksums are missing, unsigned or wrongly signed
  is refused (`502`), never served unverified.
- Archives and checksums come from `releases.hashicorp.com`, `github.com` and
  `*.githubusercontent.com` by default; set `config.format.download_hosts` when a registry points
  elsewhere.
- Module proxying is not supported yet: publish the modules you depend on to a hosted repository.

### Group

A group of hosted repositories and proxies is one mirror URL for every provider, and one module
registry for every module of its hosted members.

```bash
curl -X POST https://hangar.example.com/api/v1/repositories \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "terraform", "format": "terraform", "type": "group",
       "config": {"group": {"members": ["terraform-hosted", "terraform-registry"]}}}'
```

## Configure Terraform or OpenTofu

The CLI configuration file is `~/.terraformrc` for Terraform and `~/.tofurc` for OpenTofu (or the
file named by `TF_CLI_CONFIG_FILE`):

```hcl
credentials "hangar.example.com" {
  token = "<token>"
}

provider_installation {
  network_mirror {
    url = "https://hangar.example.com/repository/terraform/providers/"
  }
}
```

`terraform init` now installs every provider through Hangar. To keep some providers on their
registry, list the mirrored ones in `include` (for example `include = ["registry.terraform.io/*/*"]`)
and add a `direct {}` block for the rest.

In CI, set the token in the environment instead: `TF_TOKEN_hangar_example_com=<token>` (dots
become underscores).

## Use a module

```hcl
module "vpc" {
  source  = "hangar.example.com/terraform-hosted__acme/vpc/aws"
  version = "~> 1.2"
}
```

The namespace part of the address is `<repository>__<namespace>`. A group works too: its hosted
members are searched in order.

## Publish

### A module

A module version is a gzip-compressed tar of the module directory, holding at least one `.tf` or
`.tf.json` file:

```bash
tar -czf vpc.tar.gz -C ./modules/vpc .
curl -fT vpc.tar.gz -H "Authorization: Bearer $HANGAR_TOKEN" \
  https://hangar.example.com/repository/terraform-hosted/v1/modules/acme/vpc/aws/1.2.0
```

Versions are `MAJOR.MINOR.PATCH`. Entries outside the module directory (absolute paths, `..`,
links leading out) and device files are refused.

### A provider

Upload one zip per platform, named as `goreleaser` and the official registries name them:

```bash
for f in dist/terraform-provider-widget_1.0.0_*.zip; do
  curl -fT "$f" -H "Authorization: Bearer $HANGAR_TOKEN" \
    https://hangar.example.com/repository/terraform-hosted/providers/registry.acme.io/acme/widget/1.0.0/
done
```

The hostname (`registry.acme.io`) is part of the provider's address in `required_providers`:

```hcl
terraform {
  required_providers {
    widget = { source = "registry.acme.io/acme/widget", version = "1.0.0" }
  }
}
```

It need not resolve: Terraform asks the network mirror for every provider. A platform can be
added to an existing version later; replacing a file follows the repository's write policy.

## Downloads and credentials

Terraform sends the token to the mirror and the registry, but downloads archives without it. In a
repository without anonymous read, the archive URLs Hangar hands out are therefore signed: they
name the caller, expire after 15 minutes and carry an HMAC. A download re-checks the account (a
disabled user or a revoked token ends access at once) and its read privilege. Every node of a
cluster derives the signing key from `security.secret_key`, so a URL from one node works on all.

## Notes

- The lock file (`.terraform.lock.hcl`) records the `h1:` hash of what Terraform installed. The
  mirror reports `zh:` hashes (sha256 of the zip), which Terraform checks before installing.
- Routing rules match providers as `hostname/namespace/type` and modules as
  `namespace/name/system`, case-insensitively: block `registry.terraform.io/acme/*` on a proxy to keep
  internal provider names away from the public registry.
- Hangar serves no provider registry (`providers.v1`) at its host root: providers come through the
  mirror.

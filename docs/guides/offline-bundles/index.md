# Offline bundles: packages for air-gapped sites

A Hangar on a connected network collects what an isolated network needs
(through its proxies or hosted repositories); a bundle carries those
versions, with every file they need, to a Hangar that cannot reach it. The
isolated site gets exactly the bytes the connected one fetched, each checked
against its sha256 when it is imported.

## 1. Collect on the connected side

Pull what the isolated site needs through a proxy, as your builds would:

```sh
npm install --registry https://hangar.example.com/repository/npmjs/ express@4.21.2
docker pull hangar.example.com/docker-hub/library/nginx:1.27
```

The proxy now holds those versions and everything they depend on that the
clients fetched.

## 2. Export

```sh
hangar login --server https://hangar.example.com --token-stdin <<<"$TOKEN"
hangar bundle export --repository npmjs -o npm.hangar-bundle.tar.gz
hangar bundle export --repository docker-hub --component <version id> -o nginx.hangar-bundle.tar.gz
```

Without `--component` every version of the repository goes into the bundle
(at most 10 000; name versions to export a selection, their ids are in the
web UI and `GET /api/v1/components`). Quarantined versions are left out. A
Docker tag brings its manifests, layers and signatures.

Exporting needs read access on the repository. The REST call is
`POST /api/v1/repositories/{name}/bundle:export` with
`{"components": ["<id>", ...]}` (or an empty body); the answer is the bundle.

## 3. Carry and verify

The bundle is a gzip-compressed tar: `hangar-bundle.json` (the manifest:
format, source, versions and their files) followed by `blobs/sha256/<hex>`.
Sign or checksum it with your usual transfer process:

```sh
sha256sum npm.hangar-bundle.tar.gz > npm.hangar-bundle.tar.gz.sha256
```

## 4. Import on the isolated side

Create a hosted repository of the same format, then:

```sh
hangar bundle import --repository npm-offline npm.hangar-bundle.tar.gz
```

Every blob is stored and checked against its digest before any version is
published; a bundle with a changed byte is refused. The versions keep their
attributes and get `imported_from` (the source server and repository).
Importing the same bundle again is harmless under the `allow_once` write
policy. Package metadata (npm dist-tags, Maven metadata, indexes and
repodata) is regenerated as for an upload.

Importing needs write access on the target. The REST call is
`POST /api/v1/repositories/{name}/bundle:import` with the bundle as an
`application/octet-stream` body. Both operations are audited
(`bundle.export`, `bundle.import`).

## Limits

- One repository per bundle, imported into one hosted repository of its
  format.
- Vulnerability databases are not part of a bundle; see
  [offline databases](vulnerabilities.md#corporate-proxy-and-offline-databases).

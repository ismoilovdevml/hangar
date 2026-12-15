# Composer (PHP)

Hangar serves Composer repositories for PHP: your own packages in a hosted
repository, Packagist through a proxy that caches every archive, and both
behind one group URL. It speaks the Composer 2 repository protocol
(`packages.json` with a `metadata-url`, `p2/` metadata), so Composer 2 works
without plugins.

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<user>`, `<token>`: your user name and a personal access token
  (`hgr_...`); uploads need write access.

URLs of a repository `<repo>`:

| Purpose | URL |
|---|---|
| Repository (composer.json `url`) | `https://hangar.example.com/repository/<repo>` |
| Upload a version (hosted, or a group with a write member) | `PUT https://hangar.example.com/repository/<repo>/packages/upload/<vendor>/<package>/<version>` |

## Repositories

```bash
H=https://hangar.example.com
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "php-hosted", "format": "composer", "type": "hosted"}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "packagist", "format": "composer", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://repo.packagist.org"}}}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "php", "format": "composer", "type": "group",
       "config": {"group": {"members": ["php-hosted", "packagist"], "write_member": "php-hosted"}}}'
```

- **Hosted** holds your packages. A released version is not replaced by an
  upload of other bytes (write policy `allow_once`, the default); the same
  bytes again are accepted.
- **Proxy** stands in for Packagist (or any Composer 2 repository). A
  package's metadata is fetched when a client asks for it and trusted for
  the repository's `metadata_ttl` (10 minutes by default); while the remote
  cannot be reached the last copy is served. Archives are downloaded once,
  from where Packagist says (GitHub, GitLab, Bitbucket), and kept. GitHub
  API zipballs are fetched from `codeload.github.com`, so the GitHub API's
  limit for anonymous clients does not apply.
- **Group** merges the versions of its members; the first member listing a
  version wins. Uploads to the group go to its write member.

## Point Composer at Hangar

In the project's `composer.json`, replace Packagist with the group:

```json
{
  "repositories": [
    { "type": "composer", "url": "https://hangar.example.com/repository/php" },
    { "packagist.org": false }
  ]
}
```

Credentials go to `auth.json` (here the global one, `~/.composer/auth.json`,
or `COMPOSER_AUTH` in CI), never to `composer.json`:

```bash
composer config --global --auth http-basic.hangar.example.com <user> <token>
```

Then `composer install`, `composer require acme/widget:^1.2` and
`composer update` work as with Packagist. Composer insists on HTTPS; for a
test server on plain HTTP add `"config": {"secure-http": false}`.

For CI, the same as an environment variable:

```bash
export COMPOSER_AUTH='{"http-basic": {"hangar.example.com": {"username": "ci", "password": "'"$HANGAR_TOKEN"'"}}}'
```

## Publish a package

Upload a zip of the package with `composer.json` at its root (or in its
only top-level directory, as GitHub's zipballs have it):

```bash
git archive --format=zip -o widget.zip v1.2.0
curl -fu <user>:<token> --upload-file widget.zip \
  https://hangar.example.com/repository/php/packages/upload/acme/widget/1.2.0
```

- The name in `composer.json`, if it has one, must match the upload path;
  so must its `version`, if it has one.
- Versions such as `dev-main` or `2.0.x-dev` are branches: Composer reads
  them from the `~dev` metadata and installs them with
  `minimum-stability: dev` or an explicit `dev-` constraint.
- The metadata Composer gets is the package's `composer.json` (require,
  autoload, license, ...) with the archive's sha1 as `shasum` and dist
  `reference`.
- The upload path is the one Nexus uses, so scripts written for a Nexus
  composer repository work with a changed URL.

## Governance

- [License policies](license-policy.md) read the `license` of
  `composer.json` (and of Packagist's metadata for proxied packages).
- [Routing rules](routing-rules.md) keep your vendor names off the
  Packagist proxy: a rule `acme/*` on the proxy member stops dependency
  confusion.
- Quarantined versions are left out of the metadata and their archives are
  refused.

## Limits

- Composer 1 is not supported (no `provider-includes`).
- Archives are zip (or tar from a remote); an upload must be a zip.
- `composer audit` asks Packagist's advisories API, which Hangar does not
  serve; Hangar scans PHP packages against OSV's Packagist advisories
  instead ([vulnerability scanning](vulnerabilities.md)).
- Moving a Nexus composer repository: `hangar plan-migration` creates the
  repository, but its content is not imported; proxy the old repository
  from Hangar meanwhile.

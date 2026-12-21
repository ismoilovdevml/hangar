# FAQ

Short answers to common questions about Hangar: where it comes from, moving to it, offline use, limits, the database and security reports.

## Is Hangar a fork of another registry?

No. It is written from scratch in Go, from the public protocol specifications and the behaviour of real clients, and does not use code from other registry products.

## Can I move from another registry?

Yes. The `repository_import` task copies your published packages from any registry that speaks the format's protocol into hosted repositories, and `proxy_prewarm` fills the proxy caches from lockfiles or from the old registry. See [Move to Hangar](/docs/guides/migrate/).

## Does it work without internet?

Yes. Hosted repositories need nothing outside, and a proxy with `offline: true` serves only what it has cached. The install script installs from an internal mirror (`--mirror`) or a copied archive (`--files-from`), and scanning reads an [offline OSV database](/docs/guides/vulnerabilities/#offline-osv-database) you import. See [Air-gapped registry](/docs/use-cases/air-gapped/).

## Are there user or storage limits?

Hangar has no user or seat limits and no activation key. Storage is limited by your disk or bucket.

## Which database?

PostgreSQL 16 or newer. Hangar applies its own schema migrations. Other databases are not supported.

## What is not done yet?

A search reindex task, and publishing the Terraform provider on the Terraform Registry (the provider itself works from its repository). Everything the enterprise tier of other registries charges for is in: SAML, SCIM and Kerberos sign-in, projects with quotas, four-eyes promotions, signature (cosign, keyless and keyed) and license policies, SBOMs, live blob store moves, edge and disaster recovery replication, and encrypted scheduled database backups. The [roadmap](/docs/roadmap/) lists what is done, partial and planned.

## Can it move from Artifactory, Nexus, Harbor or GitLab?

Yes. `hangar plan-migration --from nexus|artifactory|harbor|gitlab` reads the old server's repositories and writes the Hangar ones (hosted, proxies, groups) and import tasks that copy the packages. See [Move to Hangar](/docs/guides/migrate/).

## Is there commercial support?

Yes, and it is optional: support plans with response times, and fixed-price migration, setup and architecture reviews. The software is the same for everyone. See [Pricing and support](/pricing/).

## How do I report a security issue?

Privately, with **Report a vulnerability** on the [repository's Security tab](https://github.com/ismoilovdevml/hangar/security), not in a public issue.

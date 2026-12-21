<!-- description: Nexus Repository Community Edition stops adding components above 40,000 components or 100,000 requests a day. What counts, how to check, what to do. -->
# Nexus Community Edition limits: 40,000 components, 100,000 requests a day

**Sonatype Nexus Repository Community Edition, the free edition since
version 3.77.0, supports up to 40,000 components in total and 100,000
requests a day. Above either limit nobody can add new components until the
server is back under both.** This page shows how to see where you stand,
what frees space quickly, and what your options are if it is not enough.

## What happens above the limit

- **New components are refused** while the server is over either limit
  ([Sonatype: Usage Center](https://help.sonatype.com/en/usage-center.html)).
  For a build that means a release that cannot be published.
- **It ends by itself** when usage is below both limits again. The numbers
  Nexus shows can lag by up to an hour after you delete something.
- **A Pro license removes the limits**
  ([Community Edition onboarding](https://help.sonatype.com/en/ce-onboarding.html)).

## What counts

The limit is on the *total* of components, and proxies are usually the larger
part. Nexus stores every version a proxy caches as a component of its own: two
versions of an npm package downloaded through a proxy are two components.
A few front-end projects with their transitive dependencies can hold more
components than everything your teams ever published.

Requests add up in the same quiet way: CI jobs that start with an empty cache
ask for the metadata of every dependency on every run.

## Check where you stand

The **Usage Center** on the Nexus landing page shows administrators the
current totals and warns when a limit is near.

It does not say which repository to look at first. This script counts the
components of each one through the public REST API (it needs `jq`, and a login
for the server in `~/.netrc`):

```bash
NEXUS=https://nexus.example.com        # the login comes from ~/.netrc

curl -sn "$NEXUS/service/rest/v1/repositories" |
  jq -r '.[] | select(.type != "group") | .name' |
  while read -r repo; do
    count=0 token=
    while :; do
      page=$(curl -sn "$NEXUS/service/rest/v1/components?repository=$repo${token:+&continuationToken=$token}")
      count=$((count + $(jq '.items | length' <<<"$page")))
      token=$(jq -r '.continuationToken // empty' <<<"$page")
      [ -n "$token" ] || break
    done
    echo "$count $repo"
  done | sort -rn
```

The API answers in small pages, so tens of thousands of components take
thousands of requests: run it in a quiet hour.

## Your options

| Option | Good when | The catch |
|---|---|---|
| Clean up | You are slightly over, and old cached versions make up most of it | Proxies fill up again with every new dependency |
| Buy Nexus Repository Pro | You rely on Sonatype's support, on Repository Firewall, or on a format few others have | A yearly subscription ([pricing](https://www.sonatype.com/products/pricing)) |
| Split into several servers | Teams share few packages | Several servers to run, and no single URL for clients |
| Stay on the last OSS release | Only as a short pause | Fixes, security fixes among them, arrive in newer versions |
| Move to a registry without limits | You grow every month | A migration, though it can run next to the old server |

## Get under the limit today

1. Run the script above and take the largest proxy first.
2. Create a [cleanup policy](https://help.sonatype.com/en/cleanup-policies.html)
   on *Component Usage* (not downloaded for 60 or 90 days), attach it to that
   proxy, and use the preview.
3. Run the cleanup task. A cached version somebody needs again is simply
   downloaded again. Do not do the same to hosted repositories: what you
   published exists nowhere else.
4. For the request limit, give CI a cache of its own (`~/.m2`,
   `~/.npm`, `~/.cache/pip`), so a job asks only for what changed.

## Move to a registry without limits

Hangar is an Apache-2.0 registry with the same hosted, proxy and group
repositories, and no component, request or user limits
([Hangar vs Nexus](nexus.md)). The plan of a move takes a minute and changes
nothing on the Nexus server:

```bash
echo "$NEXUS_PASSWORD" | hangar plan-migration --from nexus \
  --url https://nexus.example.com --username mover --password-stdin -o nexus-move
```

On our test server it answered:

```text
16 repositories to create (6 hosted, 5 proxy, 5 group) in nexus-move/repositories.yaml;
6 import tasks in nexus-move/import-tasks.json (fill in the source credentials).
```

You review the YAML, apply it to a Hangar server, and put the old Nexus behind
Hangar as a proxy. Clients switch once and keep working while the packages
move in the background; publishing goes to Hangar from the first day, so the
limit stops mattering before the move is over
([the steps](../guides/migrate.md#zero-downtime-the-old-registry-behind-hangar-while-it-moves)).

Check two things first. Hangar has no Conan, CocoaPods, Bower or p2
repositories, and it has not reached 1.0. If you depend on those formats or
need a vendor with a long track record, Pro is the better answer.

## Questions

### Do cached packages count towards the 40,000?

The limit is on total components, and Nexus lists every cached version as a
component. The script above shows proxies next to hosted repositories.

### Do downloads stop too?

Sonatype documents that new components cannot be added. It does not say that
downloads of what the server already holds stop.

### Which version introduced the limits?

Community Edition arrived with
[Nexus Repository 3.77.0](https://help.sonatype.com/en/sonatype-nexus-repository-3-77-0-release-notes.html).
Earlier releases are Nexus Repository OSS.

The limits on this page are from Sonatype's documentation as read on
21 December 2026. Vendors change them: check the linked pages.

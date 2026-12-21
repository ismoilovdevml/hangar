# Hangar — architecture

## Runtime topology

```
                  ┌──────────── clients ─────────────┐
                  docker  npm  mvn  pip  go  helm  CI
                              │ HTTPS
                     ┌────────▼────────┐   (L7 load balancer, sticky not required)
                     │  hangar node ×N │  single Go binary: format handlers, API, UI, jobs
                     └───┬────┬────┬───┘
         PostgreSQL ◄────┘    │    └────► S3 / MinIO / FS  (blobs, content-addressed)
         (metadata, audit,    │
          job queue, events   │
          via LISTEN/NOTIFY)  │
        Trivy server + scan adapter (optional) · OSV advisories · OIDC/LDAP
```

- Image scanning: Hangar asks the scan adapter (`cmd/hangar-scanner`) to scan
  an image by digest; the adapter runs the Trivy client against the Trivy
  server and pulls the image back from Hangar's `/v2/` with a short-lived,
  pull-only registry token for that repository
  ([vulnerabilities.md](guides/vulnerabilities.md#design-how-hangar-talks-to-trivy)).

- Nodes are stateless. They keep small in-memory caches (repository lookups,
  authorization decisions, generated metadata) that events invalidate. Events
  travel through PostgreSQL LISTEN/NOTIFY; a node whose listener connection
  was lost drops its caches when it is back. Background work is a jobs table
  claimed with `FOR UPDATE SKIP LOCKED` under a lease the running node
  renews ([ADR 0011](adr/0011-postgresql-events-and-jobs.md)). Each node may
  keep a disk cache of blobs in front of S3, and hosted repositories
  replicate to edge and disaster recovery sites as offline bundles
  ([high availability](deploy/high-availability.md)).
- Leader (via PostgreSQL advisory lock) starts scheduled task runs (cron schedules in `tasks`); any node executes runs, heart-beating progress, and takes over runs whose node went silent (resuming from checkpoints).
- Single-node mode: filesystem blobs and one PostgreSQL, nothing else — `docker compose up` works.

## Request path (download)
1. Router matches format mount (`/v2/` for OCI, `/repository/<repo>/...` for others, plus vanity hosts like `cr.acme.io`).
2. Auth: bearer/basic/token → principal; anonymous if repo allows.
3. RBAC check `repo:<name>:read`.
4. Format handler resolves path → component/asset (group: walk members in order; proxy: cache lookup → upstream fetch on miss with singleflight).
5. Quarantine check → 403 with explanation body.
6. Stream blob from the blob store; record download (batched, async) for "last downloaded" and stats.

## Upload path
Handler validates format rules → streams to temp blob while hashing → dedup by sha256 → transaction: component/asset rows, write policy check → emits `component.published` → scanner job, live feed (SSE). Search reads PostgreSQL directly; the replication task sends new and changed versions to its targets.

## Core interfaces (Go, `internal/core`)

```go
type BlobStore interface {
    Put(ctx context.Context, r io.Reader) (Digest, int64, error) // streams, hashes, dedups
    Get(ctx context.Context, d Digest) (io.ReadSeekCloser, error)
    Stat(ctx context.Context, d Digest) (BlobInfo, error)
    Delete(ctx context.Context, d Digest) error // only by GC/compaction
}

type Format interface {
    Name() string                          // "docker", "npm", ...
    Mount(r chi.Router, deps Deps)         // registers protocol routes
    Validate(repo *Repository) error       // format-specific config checks
    Coordinates(asset *Asset) Coordinates  // for UI/search
}

type Upstream interface { // proxy repos
    Fetch(ctx context.Context, req UpstreamRequest) (*UpstreamResponse, error) // path, method, headers, conditional
}
```

The full set, with doc comments, is in `internal/core/interfaces.go`:
`BlobStore`, `BlobStores`, `Format` (+ optional `RootMounter`), `Upstream`/`Upstreams`,
`HTTPClientFactory`, `RepositoryService`, `ComponentService`, `Authenticator`,
`TokenIssuer`, `AuthZ`, `EventBus`, `JobQueue`, `AuditLog`, and the `Deps` struct
every format receives. In-memory fakes for all of them live in
`internal/core/coretest`. Decisions behind them: `docs/adr/`.

## Routing

| Path | Served by |
|---|---|
| `/healthz`, `/readyz`, `/metrics` | operations (liveness; DB + blob store + event listener readiness; Prometheus) |
| `/api/v1/...` | REST API (`api/openapi.yaml`) |
| `/repository/{repo}/...` | format handlers; the dispatcher resolves the repository first |
| `/v2/...` | OCI (docker format, root mount) |
| anything else | web UI (SPA, embedded) |

## Corporate networks and reverse proxies

- **Outbound**: every proxy repository reaches its remote through one HTTP
  client factory. Server-wide `http.proxy` (http/https/socks5, credentials from
  env), `http.no_proxy`, `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY` (default on),
  `http.ca_file`, timeouts and pool limits; each remote may override `proxy`
  (`inherit` | `none` | URL), `ca_bundle`, `insecure_skip_verify` and timeouts.
  Upstream credentials (basic, bearer, named header) are sent only to the
  remote's own host, never to redirect targets.
- **Inbound**: `server.base_url` is the only source of generated absolute URLs
  (npm tarballs, OCI token realm, Maven/PyPI links). `X-Forwarded-For/Proto/Host`
  are honoured only from `server.trusted_proxies`. Docker repositories can get
  a connector: a dedicated host name (`cr.example.com`) or port.
- See `docs/adr/0008-outbound-http-and-reverse-proxies.md`.

## Data model (PostgreSQL, simplified)

```
blob_stores(id, name, kind, config jsonb, soft_quota_bytes)
blobs(store_id, digest, size, created_at, ref_count, soft_deleted_at, pk(store_id, digest))
repositories(id, name unique, format, type, blob_store_id, config jsonb, online)
group_members(group_id, member_id, position)
components(id, repo_id, namespace, name, version, created_at, published_by,
           quarantined bool, attributes jsonb, content_changed_at,
           unique(repo_id, namespace, name, version))
component_downloads(component_id, download_count, last_downloaded_at)  -- also asset_downloads
assets(id, component_id null, repo_id, path, blob_digest, content_type, size,
       checksums jsonb, created_at, unique(repo_id, path))
findings(id, component_id, advisory_id, severity, cvss, package, installed, fixed_in,
         status, waiver_reason, waiver_until, assignee)
users, roles, privileges, role_bindings, tokens(hash, scopes, expires_at), identity_providers
cleanup_policies(id, name, criteria jsonb, schedule), policy_repos
tasks(id, name, type, schedule, config, enabled, builtin, policy_id, next_run_at),
task_runs(id, task_id, status, progress, message, log, state, result, node, heartbeat_at, claims, started, finished)
audit_events(id, at, actor, action, target, ip, details jsonb)  -- append-only, partitioned by month
system_nodes(id, hostname, url, version, role, status, heartbeat_at, subsystems jsonb)  -- node heartbeats
```

## API

- `GET/POST /api/v1/...` JSON REST for UI and automation, described in `api/openapi.yaml`.
  Resources: repositories, blob-stores, components, assets, search, findings, waivers,
  cleanup-policies (+ `/preview`, `/{name}/run`, `/{name}/stop`, `/{name}/runs`), tasks (+ `/{id}/run`, `/{id}/stop`, `/{id}/runs`), users, roles, tokens,
  audit, nodes, system/status, metrics/overview, projects, promotion-requests,
  replication/targets, webhooks, trust-policies.
- `GET /api/v1/events` — Server-Sent Events: publishes, quarantines, task progress, upstream state, promotion requests and decisions.
- Config as code: `hangar apply -f` / `hangar diff` / `hangar export` manage
  repositories, blob stores, cleanup policies, roles, outbound proxies, CI
  trust policies and webhooks from YAML over the REST API; ownership for
  `--prune` is kept in resource labels (`/resource-labels`). See
  [guides/config-as-code.md](guides/config-as-code.md). The Terraform/OpenTofu
  provider, [terraform-provider-hangar](https://github.com/ismoilovdevml/terraform-provider-hangar),
  manages these and also routing, service accounts, role bindings, signing
  keys and the OIDC and LDAP settings over the same API.
- Health: `/healthz` (liveness), `/readyz` (DB, blob store, event listener connected), `/metrics`.

## Security
- TLS everywhere; HSTS on UI.
- Passwords argon2id; tokens stored as SHA-256 hashes, prefix `hgr_` for secret scanners.
- CSRF protection for cookie sessions; tokens for CLI/CI.
- Rate limiting per client address; lockout on failed logins.
- Proxy SSRF guard: loopback, private, link-local and other internal ranges are refused unless listed in `http.allow_private_networks` ([security](security.md)).
- Cosign signatures are stored and served, and signature policies verify them (keyed, keyless and cosign 3 bundles) before an image is served ([signature policies](guides/signature-policy.md)).

## Integrations (no hard dependency)
- CI systems (GitLab CI, Gitea Actions, GitHub Actions, Jenkins, Drone) authenticate with service-account tokens; docs show snippets for each.
- CI trust policies exchange a job's OIDC token (GitLab `id_tokens`, GitHub Actions) for a short-lived Hangar token: no long-lived secret in CI ([CI trusted publishing](guides/ci-oidc.md)).
- Webhooks send events to Slack, Teams, Discord, Mattermost, Telegram, PagerDuty or any URL, signed and retried ([webhooks](guides/webhooks.md)); `GET /api/v1/events` (SSE) and the audit log remain.

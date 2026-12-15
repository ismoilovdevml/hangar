# Artifact promotion: dev, staging, prod

Promotion copies a version that passed its checks from one hosted repository to
another, without rebuilding or uploading it again: the image, package or file
that reaches production is the one that was tested.

- **Zero-copy within a blob store.** Blobs are content-addressed, so the target
  only gets new records that point at the same bytes. Between blob stores the
  bytes are copied once and their sha256 checked.
- **Whole artifacts.** A Docker tag brings its manifest (or multi-platform
  index), every layer and config, and what is attached to it: signatures,
  attestations and SBOMs, whether cosign stored them as `sha256-<digest>.sig`
  tags or through the referrers API. An npm version becomes `latest` in the
  target when it is the highest release there. Maven metadata, Helm and PyPI
  indexes and APT/RPM repodata of the target are regenerated as for any
  publish.
- **Gates.** A quarantined version is never promoted. `max_severity` refuses a
  version with open findings of that severity or worse; with
  `require_scan: true` (`hangar promote --require-scan`) also one no scan has
  looked at yet (no findings is not the same as clean). Leave it off where
  a format is not scanned (images without the image scanner).
- **Audited.** Every promotion and every refusal is an audit event
  (`component.promote`), and the target publishes `component.published`, so
  webhooks fire as for an upload.

## Rights

| To | You need |
|---|---|
| promote | read on the source repository, write on the target |
| move (copy, then delete from the source) | also delete on the source |

The target must be a hosted repository of the same format. Its write policy
applies: under `allow_once` a version can be promoted again only with the
same bytes.

## From the web UI

Open the version (Browse or Search), choose **Promote**, pick the target
repository and optionally a vulnerability gate or **Move**.

## From CI: the REST API

Find the version's id, then promote it:

```bash
ID=$(curl -fsS -H "Authorization: Bearer $HANGAR_TOKEN" \
  "https://hangar.example.com/api/v1/components?repository=docker-staging&name=payments-api" |
  jq -r '.items[] | select(.version == "2.14.0") | .id')

curl -fsS -X POST -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  "https://hangar.example.com/api/v1/components/$ID:promote" \
  -d '{"repository": "docker-prod", "max_severity": "high"}'
```

The answer names the version in the target and what was copied:

```json
{"component": {"id": "…", "repository": "docker-prod", "name": "payments-api", "version": "2.14.0", "…": "…"},
 "from": "docker-staging", "to": "docker-prod", "assets": 13, "bytes_copied": 0, "moved": false}
```

| Status | When |
|---|---|
| `400` | The target is the source, of another format, not hosted, or `max_severity` is unknown |
| `403` | Missing rights, a quarantined version, findings at or above `max_severity`, or `require_scan` with a version not scanned yet |
| `404` | No such version or target repository |
| `409` | The target already holds the version with other bytes (`allow_once` or `deny`) |

A pipeline can give its CI token (or a [CI OIDC](ci-oidc.md) trust policy)
read on `*-staging` and write on `*-prod`, so it can promote but not upload
to production.

## Four eyes: promotions that need approval

Turn on **Promotions into it need approval** on a hosted repository (prod),
or `hosted.promotion_approval: true` in its config. A promotion into it then
copies nothing: once every check passed (access, quarantine, the
vulnerability gate, the license policy) it becomes a request, and the call
answers `202` with `"pending": true`. Someone else with write access to the
target approves it under **Promotions** (or the bell's "A promotion waits
for your approval"); only then is the version copied. The person who asked
cannot approve their own request (under another name either: the account
is compared, not the name); they can withdraw it. Approvals are made by
people: a service account token cannot approve.

The request pins the version's files (`content_digest`): if they change in
the source after the request, the approval fails and the request is marked
failed, so what was reviewed is what lands. Publishing into the repository
directly, past promotions, needs its admin (`repo:<name>:admin`): with
write alone, the only way in is an approved promotion.

A webhook subscribed to `promotion.requested` (and `promotion.decided`)
tells the approvers in Slack, Teams, Telegram or any other chat.

Approving runs every check again: a version that picked up a critical
finding since it was asked for is not promoted, and the request is marked
failed with the reason. Requests, approvals and rejections are in the audit
log (`component.promote_request`, `component.promote_approve`,
`component.promote_reject`).

```bash
# CI asks; the answer is 202 with the request
curl -X POST https://hangar.example.com/api/v1/components/$ID:promote \
  -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"repository": "docker-prod", "max_severity": "high", "note": "release 2026.11"}'

# a lead lists and approves
curl -H "Authorization: Bearer $LEAD_TOKEN" https://hangar.example.com/api/v1/promotion-requests
curl -X POST -H "Authorization: Bearer $LEAD_TOKEN" \
  https://hangar.example.com/api/v1/promotion-requests/$REQUEST/approve -d '{"note": "ok"}'
```

## Signatures stay valid

A promoted image keeps its digest, so its cosign signature verifies against the
target:

```bash
cosign verify --key cosign.pub hangar.example.com/docker-prod/team/app@sha256:…
```

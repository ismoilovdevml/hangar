# Moving repositories between blob stores

Move repositories from one blob store to another while clients keep using
them: from a filesystem to S3, from one bucket to another, or off a store
that is filling up.

## Start a move

Web UI: **Blob stores** → the store to move to → **Repositories using …** →
**Move repositories here**, pick the repositories, **Start the move**. The
dialog links to the run on **Scheduled tasks**.

REST API:

```bash
curl -X POST https://hangar.example.com/api/v1/blob-stores/s3-main/move-repositories \
  -H "Authorization: Bearer <token>" -H "Content-Type: application/json" \
  -d '{"repositories": ["npm-hosted", "docker-proxy"]}'
```

The answer (202) is the task run. Follow it under
`/api/v1/tasks/move-to-s3-main/runs/<id>`; its log names every repository
and how many blobs were copied.

It needs `system:blobstores:admin`, and admin on every repository moved (or
`system:repos:admin`). Groups have no store of their own: move their
members.

## What happens

For each repository, in name order:

1. **Copy.** Every blob its assets reference is copied into the target store,
   unless the target holds it already (content shared with repositories
   there), and checked against its sha256 on the way.
2. **Switch.** In one database transaction that holds the repository row,
   so publishes to it wait for a moment, the server checks the target has
   every blob, moves the blobs' references to the target and points the
   repository at it. Content published during the copy is copied and the
   switch tried again.

Downloads keep working throughout: from the old store before the switch,
from the new one after. A publish whose content was stored in the old store
just before the switch fails with "changed blob store during the publish";
clients retry it (Docker, npm, Maven and the others do).

The old store's copies lose their references. Blob compaction deletes them
after `storage.gc.grace_period` (48 hours by default), unless other
repositories still use them.

## Notes

- One move per target store runs at a time (409 `already_running`); the
  task is `move-to-<store>`, of type `blob_store_move`.
- A run is resumable: after a restart or a stop, start it again; repositories
  already moved are skipped and blobs already copied are not copied again.
- The target needs room for every repository moved until compaction frees
  the old copies.

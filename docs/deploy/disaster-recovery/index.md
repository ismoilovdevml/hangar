# Disaster recovery

What to keep where, how long a recovery takes and how much it can lose,
and the steps to bring Hangar back at another site after losing the
first. It ties together [backup and restore](backup-restore.md) and
[high availability](high-availability.md); read those for the details of
each part.

## What has to survive

| Part | Where it lives | Lost without it |
|---|---|---|
| Database | PostgreSQL | everything but the bytes: repositories, versions, users, roles, tokens, settings, policies, audit log |
| Blobs | the blob store (S3 bucket or `storage.fs.path`) | the artifacts themselves |
| `HANGAR_SECRET_KEY` (and `security.previous_secret_keys`) | your secret store | encrypted database backups, and the credentials the database keeps sealed (upstream passwords and tokens, S3 keys of added stores, replication tokens, signing keys) |
| `HANGAR_DOCKER_TOKEN_KEY` | your secret store | nothing lasting: registry tokens and unfinished uploads stop working until clients sign in again |
| Configuration | `hangar.yaml`, the Helm values or the Compose files, in Git | the time to rebuild it |

Keep the keys apart from the data: a backup and its key in the same bucket
protect nothing.

## Choose a recovery point and time

| Approach | Recovery point (RPO) | Recovery time (RTO) | What you run |
|---|---|---|---|
| Nightly database backup task + blob store copy | up to a day | hours: a new database, the restore, the blobs back | the `db_backup` task ([backups](backup-restore.md#database-backups-from-hangar-itself)) to a repository on a store in another region; bucket replication or `backup.sh` for blobs |
| Continuous WAL archiving + replicated bucket | minutes | an hour or less | pgBackRest, Barman, WAL-G or a managed database's point-in-time recovery; the object store's own cross-region replication |
| Standby database + replicated bucket at the DR site | seconds | minutes: promote the standby, start Hangar | streaming replication to a standby in the DR region |
| Hangar replication to a DR target | minutes for hosted versions | minutes | a `dr` replication target ([replication](high-availability.md#replication-to-an-edge-site-or-a-disaster-recovery-copy)): hosted repositories only, no users, settings or proxy caches |

The last row keeps the packages you publish ready at a second, running
Hangar; it is no full copy. Combine it with one of the others when users,
roles, tokens and settings must survive too.

Blob GC deletes unreferenced bytes only after `storage.gc.grace_period`
(48 hours by default). A database restored to a point older than that may
name blobs the store no longer has: keep the grace period longer than the
oldest point you would restore to, or copy the blob store with the
database.

## Recover at another site

The steps for the first and second approaches. With a standby database,
start at step 4.

1. **Keys.** Fetch `HANGAR_SECRET_KEY` (and any previous keys) and
   `HANGAR_DOCKER_TOKEN_KEY` from the secret store.
2. **Database.** Create an empty PostgreSQL 16+ database. Restore into it:
   - a Hangar backup:
     `hangar db restore --config hangar.yaml hangar-db-<time>.tar.gz.enc`
     (with the same `HANGAR_SECRET_KEY`; a backup that is not encrypted is
     refused while the key is set, unless you pass `--allow-unencrypted`);
   - or `pg_restore` of a `pg_dump`, or your PITR tool to the chosen point.
3. **Blobs.** Point `storage` at the replicated bucket, or copy the blob
   store back (`restore.sh` copies without deleting). Blob stores added in
   the UI keep their endpoint, bucket and prefix in the database, and these
   cannot change while the store holds repositories: at the DR site the
   replicated bucket must answer at the same endpoint (a DNS name you move)
   under the same bucket name. Their credentials and region can change in
   **Blob stores**.
4. **Start.** `hangar serve --config hangar.yaml --migrate` with the keys of
   step 1 and the DR site's `server.base_url`. A newer Hangar applies its
   newer migrations; the same or an older one starts as it is.
5. **Check.** `hangar doctor` (or **System**): the database, the blob stores
   and the job queue are up. Download a few artifacts, including one
   published shortly before the loss: a 404 for its bytes means the blob
   copy is older than the database (see the grace period above).
6. **Redirect clients.** Move the DNS name, or the load balancer, to the DR
   site. Clients keep their URLs and tokens: tokens are in the database.
   Docker clients sign in again only if `HANGAR_DOCKER_TOKEN_KEY` changed.
7. **Replication targets.** Targets the lost site sent to are in the
   restored database. Disable the one that is now this site, and edit the
   others' tokens if they changed (`PUT /api/v1/replication/targets/{name}`).

Time each step in a rehearsal, with production-sized data: that is your
recovery time. Rehearse at least twice a year, and after every major
upgrade.

## After the recovery

- Look at the audit log for the time between the recovery point and the
  loss: what was published then is not in the database; publish it again
  from CI.
- Rotate any secret the lost site held that may have leaked with it (the
  database's sealed credentials are safe without `HANGAR_SECRET_KEY`;
  tokens are stored as hashes).
- Set up the backups again at the new site before anything else.

# External checkpoint and streamed artifact storage (PR1)

New workspace checkpoint archives and streamed artifact blobs require a local
persistent file store. MySQL keeps their manifests, object identities and write
job metadata. Existing inline checkpoints, checkpoint chunks and artifact chunks
remain readable when their manifest has no `storage_object_id`.

This change does **not** migrate, purge or garbage-collect old payloads or files.

Retention/purge never shrinks SQL tables automatically. Operators may run
`agentflow-storage compact` separately after a verified backup. Without
`--apply` it only reports the two chunk tables and free disk space. Applying
requires `--apply`, a non-empty `--backup-id`, matching `--database`,
`AGENTFLOW_STORAGE_COMPACT=true`, and at least 1 GiB plus the estimated table
size free. Tables are processed serially with `OPTIMIZE TABLE`; a failure stops
without deleting rows. InnoDB physical files may shrink depending on its
tablespace configuration.
It does not change checkpoint capture exclusions or the existing 12 MiB inline,
512 MiB compressed, 2 GiB expanded and 4 MiB transfer limits. The streamed artifact
limit remains 20 MiB. Small `run_artifacts.content` text bodies remain in SQL.

## Initialize once, then open on startup

Set `AGENTFLOW_STORAGE_ROOT` to an absolute private directory on a persistent
volume, separate from (neither inside nor an ancestor of) `-workspaces`.
`AGENTFLOW_WORKSPACE_CHECKPOINT_DIR` is a compatibility alias; setting both to
different values is an error. All API/Worker processes using the same database
must have the same persistent store mounted. The resolved `-workspaces` argument,
not a separate environment guess, is used to validate directory separation.

The following is an **operator-run initialization example**, not an automatic
upgrade command (the database DSN must be supplied through the normal private
configuration):

```sh
export AGENTFLOW_STORAGE_ROOT=/srv/loopforge/checkpoint-objects
agentflow -storage-init -workspaces /srv/loopforge/workspaces
```

Initialization creates a `0700` directory and a private `store.json`, and
explicitly registers its random store/installation identity in
`run_storage_stores`. Repeat initialization with the same identity is safe.
Normal startup only checks this binding. A missing/wrong marker or missing mount
is an error; it is never recreated by startup. An already registered database
cannot silently adopt a replacement empty directory. Restore the original mount
and marker instead. Do not edit or duplicate markers across installations.

Compose passes `AGENTFLOW_STORAGE_ROOT`, defaulting to a sibling directory under
`LOOPFORGE_DATA_DIR` covered by its existing bind mount. Initialize this directory
with the new binary **before** starting the upgraded platform. This PR does not
run initialization, database commands or container operations for the operator.
Container deployments should preserve the exact same root and marker across
recreation. Keep the root `0700`, files `0600`, and run writers as the same UID.
The archive store must not be mounted into an agent sandbox or served as static
content. On Unix, objects/markers with multiple hard links are rejected.

With no configured store, legacy reads remain available, but **all new checkpoint
and blob writes fail explicitly**. File/DB/permission failures never select an
SQL payload writer. Initialize/configure storage before enabling normal writes.
Do not mix old SQL-writing binaries and new file-writing binaries against the
same database. Roll back only to a version that understands external pointers,
or restore a verified paired database/store backup; retained old SQL bytes may
represent an older generation, not the latest workspace.

## Publication and failure semantics

The local driver uses opaque random object names, exclusive staging creation,
streamed length/SHA-256 calculation, file fsync, exclusive destination
reservation, atomic rename and directory fsync. It independently rereads and
checks the installed file before publishing a manifest. File I/O for streamed
uploads runs before the short run-locked manifest transaction. The existing
bounded inline-artifact overflow conversion still belongs to its run transaction,
but now also writes files, never SQL blob chunks.

Checkpoint publication rechecks the workspace lease token, expiry and storage
generation under the run row lock. It cannot revive an expired lease or overwrite
a newer generation. A lost commit reply leaves the immutable file and job in
place; it cannot delete a possibly published object. Retries remain safe.

An external reference is authoritative: a missing/corrupt external file or an
unavailable store returns an error, **never an older SQL snapshot**. Readers check
manifest/object/store identities, size and SHA-256 while streaming. Verification
requires consuming the full stream; closing a partial download is not proof of
integrity. The restore transfer checks the final source EOF/error before commit.

The original `archive` bytes and legacy chunk rows are not cleared when a new
external checkpoint supersedes them. Its write job records the old source
identifier, digest, size and chunk count so that later migration can identify the
retained generation. No old payload is copied into a new SQL column. Explicit
run deletion retains the existing business deletion behavior; this is distinct
from a storage sweep and does not delete external files in this PR.

Prepared, failed or superseded files/jobs can accumulate, including after an
ambiguous DB commit. **There is no file GC in PR1.** Monitor disk space and retain
these files; do not delete by age or assume an unreferenced-looking file is safe
while writers/readers are active. Migration/retirement and coordinated manual
reclamation belong to later PRs.

## Schema and backups

`migrations/057_external_storage_metadata.sql` is additive and rerunnable: it adds
nullable object references and generation counters, plus metadata-only object,
job and store-identity tables. Normal incremental GORM DDL also adds missing
columns/tables/indexes; neither path drops old columns/tables or rewrites legacy
payloads. This PR contains no payload migration or cleanup command.

Back up the database **together with** the persistent directory, including
`store.json`. A DB-only backup cannot restore external objects. Installed objects
are immutable and retained, which allows a consistent DB backup plus all files
referenced by that backup. Verify hashes and perform recovery drills on separate
scratch data before relying on this backup procedure.

# Manual storage migration and legacy retirement

Depends on PR1 external storage. Deploy all writers on this version, apply the
additive schema (062, or platform incremental DDL), and keep the original
store marker and paired backups. `agentflow-storage` connects without DDL,
seed, schedulers or automatic migration. No command runs on service startup.

```sh
agentflow-storage inventory --run RUN --output inventory.json
agentflow-storage migrate --plan inventory.json                 # dry run
agentflow-storage migrate --plan inventory.json --apply --batch-size 5
agentflow-storage verify --plan inventory.json --apply
# Resume using the SAME plan, recorded transfer states, and --skip N for the
# next batch. A failed copy restarts that object, not at an arbitrary gzip offset.
agentflow-storage migrate --plan inventory.json --apply --skip 5
```

Plans bind exact source generation, digest/size, run/artifact IDs and store
identity. Inventory materializes bounded metadata, never SQL payload bodies.
`--limit` is bounded at 10000; filter by run when a larger inventory is refused.
Both current SQL manifests and retained SQL generations recorded by PR1 are
included. Copying preserves the original compressed bytes (no repack). Publication
uses run-locked generation CAS, verifies the installed SHA/size, and validates
checkpoint tar/gzip structure before exposing the external reference. Saved/last
used timestamps, run state and workspace binding are not changed by migration.

Read pins and maintenance leases coordinate with downloads, restores, workspace
use, writers and deletion. Running/queued runs, live execution/workspace leases,
restoring workspaces, active child runs, readers, another maintenance operation
and active `run_storage_jobs` backup holds block mutation. Backup holds use
`kind=backup, phase=active, owner_id=<run>` and a future or null `retain_until`.
They must be registered by trusted backup orchestration. Expired readers cannot
continue reading; crashed maintenance guards expire and can be retried. Job
history remains for audit. There is no automatic expiry/payload cleanup.

New source/target transfers are journaled in `run_storage_transfers`. `copying`
restarts safely, `published_dual` is idempotently verifiable, and `purging` resumes
at a transactional chunk cursor. A stale/changed plan is refused rather than
silently adopted. File/SQL corruption never authorizes deletion.

## Explicit legacy-purge

The default observation period is 14 days after migration (configurable with
`--observation`, never less than one hour). Keep a verified paired DB/store backup
and independently test restore. Purge requires all three explicit acknowledgments:

```sh
agentflow-storage legacy-purge --plan inventory.json            # dry run
AGENTFLOW_STORAGE_LEGACY_PURGE=true agentflow-storage legacy-purge \
  --plan inventory.json --apply --backup-id VERIFIED_BACKUP --batch-size 5
```

Before clearing bytes it rereads/verifies the external object and original SQL
source under maintenance protection, then clears only that inline archive or
its exact archive/blob chunk rows. At most four chunks (16 MiB) are deleted per
transaction with an atomic cursor. Existing tables/columns/manifests are not
dropped. An interrupted purge can resume from the same plan. The backup ID is an
operator attestation, not a claim that the tool itself created or validated an
external backup. `--rate-bytes` throttles reads/copies; chunk deletion transactions
remain bounded. JSON results report each completed/blocked entry and return a
nonzero exit for blocked work. Without `--apply`, commands do not create jobs,
pins or alter DB/file state; `verify --apply` permits read-pin metadata writes.

This is SQL payload retirement, not workspace deletion, file GC, quota management
or physical InnoDB/binlog shrinkage. Rolling back to a file-aware PR1 binary keeps
objects readable. An original SQL-only binary is not a safe rollback after
publication/purge. Migration of malformed/orphaned data is deliberately refused
for manual investigation; never rewrite checksums just to make a copy pass.

Runner-local and expired checkpoints from v0.4.7 are not SQL payload sources. Inventory excludes them; applying an old/forged SQL plan against such a manifest fails closed. Restore old Runner-local checkpoints through the original Runner; no automatic conversion is performed by maintenance.

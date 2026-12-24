# Reviewed manual snapshot/artifact reclamation

PR3 depends on PR2 (and PR1). It adds **no** periodic expiry or GC service. It
never deletes workspace directories, run history or schema. It explicitly
retires the selected recoverable snapshot/artifact and deletes its SQL payload
and/or immutable external file. This is irreversible without a paired backup.

```sh
agentflow-storage reclaim --run RUN --dry-run --output reclaim.json
# Review/narrow entries. Keep the store/operation/fingerprint fields intact.
agentflow-storage reclaim --plan reclaim.json --dry-run
agentflow-storage reclaim --plan reclaim.json --apply --batch-size 5
```

A plan is mandatory for apply. Without apply, planning and preview do not create
pins/jobs/audit rows or change DB/file state. Use the same plan and `--skip N`
for the next batch. JSON reports blocked entries and the CLI exits nonzero when
any selected entry is blocked. The normal `inventory` plan cannot be substituted
for a reclaim plan: the operation field is checked explicitly.

Every entry is rechecked under ancestor/owner maintenance leases and run locks.
Active run/workspace leases, running/queued work, active children, restore-in-
progress, read pins, maintenance, backup holds, copying/purging transfers and
unexpired migration rollback windows refuse deletion. External objects shared
by another manifest are refused. The tool does not sweep unknown/orphan files:
its scope is explicit owner manifests and retained legacy generations in the
inventory. There is no unguarded force-delete option.

Reclamation first transactionally records `run_storage_reclaims` and makes the
manifest/object non-recoverable. Checkpoints clear saved_at/SHA validity and set
storage_reclaimed_at/restore error; legacy bytes are removed only for the exact
source. External reads fail closed immediately. File unlink and directory fsync
then complete the audit receipt. Missing files are idempotent; a crash or unlink
failure leaves a `marked` receipt that can be retried. A completed old plan never
reclaims a subsequently captured generation. Audit/source identifiers remain.

Only operator-selected entries expire. Inventory does not infer that a current
checkpoint is disposable from run age, success or workspace_cleaned_at. Before
applying, verify a paired backup and the owner/run selection. Test this path on
scratch data. Original SQL-only binaries cannot honor the new tombstone column;
all writers/readers must be upgraded before manual reclaim is enabled.

The additive schema for this v0.4.7 stack is 063_manual_storage_reclaim.sql. Existing Runner-local/expired manifests are excluded from SQL/file plans; this tool never unlinks a remote Runner file.

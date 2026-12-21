# Storage Commands And Safety Gates

## Read-Only Orientation

```bash
loom files roots
loom files explain <path>
loom backup status
loom backup coverage
loom backup remote status
```

Command availability does not prove main is reachable. Preserve connection
errors as evidence and avoid replacing a failed LOOM check with direct writes.

## Reviewed Recovery Checks

```bash
loom storage inventory --root <export-root>
loom storage cleanup plan
loom storage fidelity report
loom storage fidelity backfill --dry-run
loom storage safe-delete check <path>
loom backup restore-drill <backup-ref-or-path> --dry-run
```

For pending Lane work, inspect the saved receipt and its selected transport.
Use the designated recovery step for that batch. New delivery uses the native
file owner.

Lane status also reports retained recovery bytes, successful-grace bytes,
protected evidence, cleanup-quarantine bytes, transport-safety bytes, untracked
bytes, and the next successful-quarantine expiry. Status and dry-run are
read-only: automatic expiry belongs to the local node-agent housekeeping
worker. A successful quarantine has a 30-minute grace period; failed,
interrupted, active, and cleanup-withheld evidence has no automatic age-based
deletion, including after acknowledgement or archival.

Use each subcommand's `--help` to confirm required identifiers and node-local
preconditions. Apply a retained recovery or cleanup only through its owner and
reviewed plan. `partially_safe` and unknown results block source removal.
Preserve protected evidence and quarantine by default.

## Protect Folder Lifecycle

Inspect existing protection through its recorded owner and contract:

```bash
loom backup coverage
loom backup contracts status --node <node>
loom backup contracts inspect <contract-key>
```

The owner-node evidence establishes whether protection is waiting, active,
protected or held for attention. Use the existing owner runbook for changes
to protection. Preserve accepted work while the owner is offline.

## Verification

```bash
loom storage verify <path>
loom storage verify-path <path>
loom storage retention status
loom storage status <path>
```

Verify the accepted destination and protection state before any source-side
deletion. A generated backup path is not a writable recovery shortcut.
For a Lane bundle, treat its tar and manifest as local retry evidence and
verify the extracted accepted tree and catalog totals on main; do not treat the
bundle artifacts themselves as cataloged user storage.
After a successful completed record is durable, the redundant bundle artifact
or file-tree safety tree should be removed and only the current cleanup
quarantine should remain during its grace period. If protected evidence remains,
do not delete it merely to reduce retained bytes.

## Fixture Hygiene

Put manual storage evidence under an explicit `.loom-acceptance/<scenario>/`
folder in a canonical source root. Do not write test files into production
storage exports or generated backup views.

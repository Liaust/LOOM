---
name: operate-loom-storage
description: Inspect or operate LOOM Box, Lane, archive, storage, backup, retention, fidelity, or cloud workflows when real user files, custody, protection, or safe deletion are involved.
---

# Operate LOOM Storage

Treat every non-fixture storage path as real user data. Determine ownership and
custody before proposing a write, transfer, cleanup, restore, or deletion.
Ordinary saves and moves do not need a storage operation or proof of backup.
Use the original writable path or Files; respect protected and reserved paths,
current access, and pending edits. Keep indexing and bulk transfers paused.

## Source-Of-Truth Order

1. The explicit user scope and instructions at the source path.
2. Box `.loom/box.yaml` and area policies for local source folders.
3. Project contracts for project-owned roots.
4. Main storage catalog, physical refs, retention, transfer, and fidelity
   evidence.
5. Release-matched docs, current CLI help, and the relevant operations runbook.
6. Generated exports only as read-only representations of accepted state.

Change canonical source or use the controlling LOOM command. Retained archives
are readable custody. Keep those bytes in place and use the exact recorded
operation for an authorized recovery.

## Classify The Surface

- **Box Notes/Topics/Library:** writable source controlled by Box policy.
- **Project root:** ordinary source folder, optionally registered.
- **Storage:** configured writable areas support normal file work; other
  roots and retained originals keep their own restrictions.
- **Lane:** explicit send-to-main custody staging.
- **Main archive:** readable inactive custody, not an editable project source.
- **Generated Notes/client vault:** local editable replica; saves route to its
  enrolled canonical source. It is not another authoritative backup tree.
- **Backup/cloud artifact:** protection evidence, not an ordinary source tree.

If classification is unclear, inspect paths and status without changing them.
Main has no Box Dropzone or Lane; Mac Lane delivery ends in Main Imports.

## Filing And Saved Recovery

Use Files for ordinary filing, or move an ordinary folder at its writable
original. Keep custody, protection and pending edits with their owners. For a
saved project archive or restore, resolve its exact receipt and use the
retained owner's recovery runbook.

For a saved workspace operation, use `loom storage workspace inspect "$operation_id"`.
Resume only an authorized unfinished operation with the exact ID and saved
reviewed digest using `loom storage workspace recover "$operation_id"
--plan-digest "$saved_digest" --yes`. Preserve a restore fence until the owner
accepts completion. Read archived files at the retained path when available.
Treat copying, restoring and access changes as separate effects.

## Inspect, Plan, Apply, Verify

1. Inspect Box, transfer, catalog, retention, backup, and cloud status relevant
   to the exact path.
2. Plan with dry-run, inventory, coverage, fidelity, or safe-delete checks. For
   Lane, record the automatic transport recommendation, reason, and estimated
   temporary space before deciding whether an override is justified.
3. Classify the action and state the custody transition.
4. Apply only the reviewed command to explicit paths.
5. Verify catalog state, physical protection, destination, checksum when
   supported, and source-side safe-to-delete state.
6. Escalate ambiguity or failed convergence before retrying broadly.

For retained Lane work, preserve the saved content policy, transport,
manifest and acknowledgement. Resolve one transfer using its exact receipt
and the native recovery owner before considering source-side cleanup.

On success, expect only the current rename-based cleanup quarantine during its
30-minute grace period. The redundant file-tree safety tree or bundle artifact
is removed only after the completed record is durable, and the local node-agent
expires the successful quarantine automatically. A newer success retires the
prior successful quarantine immediately. Never interpret age,
acknowledgement, or archival as authority to remove failed, interrupted,
active, or cleanup-withheld recovery evidence. Inspect retained/protected byte
diagnostics; large protected evidence requires retry, repair, or explicit
operator cleanup, not automatic pruning.

Read [storage commands and safety gates](references/storage-commands.md)
before custody transfers, cleanup, retention changes or recovery, not for an
ordinary file edit or move.

## Protect A Folder

Use `loom backup coverage` to inspect protection and the existing protection
owner's runbook for any configuration change. Read current owner-node and
backup evidence separately.

## Source Removal Gate

Check recovery evidence before any cleanup. Use `loom storage fidelity report`
or `loom storage fidelity backfill --dry-run` before a reviewed backfill.
Use `loom storage safe-delete check "$path"` before considering source removal.
A `partially_safe` or unknown result blocks removal. Quarantine is preferred.
Permanent deletion requires explicit operator approval and a reviewed plan.

---
title: "Health and Recovery"
description: "Check service reports, separate activity from success, and confirm what is recoverable."
audience: [operator, user]
tags: [loom, operations, backup, troubleshooting]
status: draft
verified_at: null
source_scope: ["internal/loomcli/root.go", "internal/loomcli/service_health.go", "internal/loomcli/activity_status.go", "internal/loomcli/backup.go"]
related: ["[[Build and First Run]]", "[[Files and Inbox]]"]
aliases: ["Backup Restore And Drills"]
---

# Health and recovery

## Check what happened

On a configured installation, `loom health` checks daemon readiness.
`loom health list` shows service-reported checks in the selected context;
`loom health list --host` selects host reports. Inspect the check's scope
and timestamp. A missing or stale report is not a pass. `loom activity status`
summarizes observed activity and resource use. It does not tell you whether
a particular service succeeded; check the service itself before retrying.

If a client cannot connect, check the selected installation, socket or
transport, and access settings. Do not change permissions or switch accounts
to work around a refusal. Keep pending edits and captures while diagnosing
connection or synchronization failures.

## Check what is recoverable

`loom backup coverage --protection` shows dated Box and Storage evidence
where an operator has configured protection. Check the exact source,
selection, and date. A successful backup of one selection says nothing about
an unsent edit, an excluded folder, or an unrelated application's database.
Unknown coverage is not permission to remove the source.

Before relying on a backup, restore a small owned fixture into a separate
empty destination with the owning service's restore procedure. Verify the
actual files and, where applicable, the application state. Preserve the
originals, old readers, and pending operations. This is not a migration or
live restore runbook. For an older installation, use the
[v0.9.0 recovery guide](https://github.com/Liaust/LOOM/blob/v0.9.0/docs/operations/backup-restore-and-drills.md)
with that release.

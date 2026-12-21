# Notes Source, Delivery And Recovery

## Loom Is The Normal File Interface

Use the installed Loom desktop app or the writable original on its owning
machine. Keep files at their canonical source and give the verified Main path
and Box-relative path when sharing an original. Use folder focus for the
working view. Reserve Obsidian layout work for an explicitly requested legacy
client task.

Browsing, local/offline copies, indexed content and verified recovery have
separate owners. Keep indexing and bulk transfers paused. Check iPhone/iPad
availability independently. Use `loom files explain "$source_path"` for path
treatment and consult [application-data](application-data-notes.md) for a
retained allocation.

## Inspect Existing Notes Delivery

Use `loom notes overview` for source coverage and `loom notes pipelines inspect`
with the exact processing reference when a published extraction needs review.
Keep source admission, lexical publication, embedding completion and device
delivery separate. To exclude a superseded extraction, use `--require-current`
on Notes search.

For a retained sync run, the exact worker inspection may still expose
`data.last_run.result_summary_json.enrollment.collections`. Filter to the
needed `SourceCollection` IDs. Check the owning runtime before changing
filters, placement or scheduling.

## Interpret Legacy Obsidian Layouts

Existing collections retain their earlier client roots. In v0.5 compatibility
collections, a nested source retains its suffix. `category: research` does not
shorten it. Later layouts group sources under `Projects/<display name>` while
preserving established aliases.

Some existing records include an optional `workspace.path` for exact
placement and independent workspace include/exclude filters. An empty
include inherits all files. Earlier records that included and excluded every
path express no delivery. Interpret that value alongside the actual enrolled
sources and current owner policy.

Preserve collection/file identities, sync bases, existing exclusions and
pending edits. Do not delete/recreate the collection. Ask its native layout
owner to reconcile placement. Keep an existing hold until the owner resolves
it. A saved source move is a different case from client placement.

For an already-performed source move with a saved recovery need, the retained
`loom notes moves review "$old_path" "$new_path"` reader checks exact source
absence and destination binding. Preserve both hashes, local edits and the
owner's current review. Use the approved recovery path for that exact pair.
An accepted move still needs verification on the intended offline device.

## Retained Archive Evidence

Verified legacy archives may use `Projects/_Archived/<name>`. Retained
originals are read-only. Work from the recorded custody reference, with
existing privacy restrictions, limits and exclusions.

Enrollment `active` entries carry live source paths. Admitted `reference`
entries carry `archive_operation`, `archive_manifest`, `source_generation`
and optional `reference_files` or `reference_bytes`. An unverified
`reference_held` entry may lack those IDs and has no readable archive reference.
Preserve that qualification. Leave archive bytes with their existing protection
owner. Verify cloud readback, client delivery and unexported offline edits
through their separate evidence.

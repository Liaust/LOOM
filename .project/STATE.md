# LOOM public source state

The v0.10.0 source release focuses on one workflow: capture material, share one
task, and find its result from a later session. See the [user guide](../docs/user-guide/README.md)
and [release notes](../CHANGELOG.md#0100).

| Surface | Release scope |
| --- | --- |
| Files and Inbox | Browse original files without enrollment. Edit in authorized writable locations; capture a note, attachments, or a shared task. Storage access and protection depend on the configured root. |
| Boards | Keep one task ID across handoffs, with one home board, references from other boards, separate questions, and links to sources and results. |
| Search | Filename lookup does not need a text index. Content retrieval is limited to sources with coverage and access. |
| Health and Activity | Read service-reported checks separately from activity and resource history. Use the native service to confirm its outcome. |
| Clients and operations | The CLI and daemon are source targets. The desktop client requires its own connection configuration. Source, built clients, and an accepted installation are separate; no public binary or hosted service is provided. |

Use a fresh setup. A tested in-place upgrade from v0.9.0, uniform platform
support, and recovery of an arbitrary installation are not release claims.
Older project lifecycle, central automation, and prior knowledge/reconciliation
workflows are not setup requirements. Retained code is not evidence that a
previous release's workflow is still supported.

See [build and first run](../docs/operations/installation.md) and the
[roadmap](ROADMAP.md).

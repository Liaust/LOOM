# Changelog

## 0.10.0

### Added

- Inbox captures notes and attachments, or creates one shared task when you
  explicitly choose the task action.
- Boards keep tasks, questions, answers, and links to originals and results.
  Continue work by task ID from another session. Give each board its own
  typed fields and reference a task from another board without copying it.
- The iPhone client source includes the shared editor, Inbox, a share
  extension, Boards and pending edits. The Mac client has an expandable
  capture window with separate note and task drafts.
- The public source includes Herdr integration helpers, native agent
  instructions and a Knowledge schema. No configured identities, personal
  layout, credentials or signed apps are supplied.
- Filename lookup complements content search where it is configured. Health
  shows service-reported checks separately from Activity and resource use.

### Changed

- Work directly with ordinary files. You do not need project registration to
  browse, edit, or hand off a file. Access and write eligibility are properties
  of the selected location; Storage is not uniformly read-only or writable.
- The Mac source build requires an explicit SSH alias. The update wrapper
  now requires an explicit host and leaves files untouched on dry runs.
- See the [short v0.10.0 guide](docs/README.md) in place of the previous
  reference collection. Use the help shipped with your CLI for command options.

### Previous workflows

- File placement is a folder operation, not a project lifecycle transition.
  Use the owning service or agent runtime for execution and scheduling.
  Project lifecycle, central automation, and Provenance are no longer part of
  the starter workflow.
- This is a source release. Start with fresh data; no in-place v0.9.0 upgrade
  or public binary download is provided. For old client and recovery guidance,
  use the [v0.9.0 documentation](https://github.com/Liaust/LOOM/tree/v0.9.0/docs)
  with that version.

## 0.9.0 - Public Beta

The first usable-system source baseline, following the September developer
preview. This is not a stable 1.0 API or a turnkey installation. The tag and
GitHub release identify the published commit; development snapshots are not
additional release guarantees.

### Added

- A source-backed writable Notes workspace spanning declared collections and
  projects, with pinned encrypted LiveSync transport and Mac/iPhone clients.
- Durable edit intent, offline reconnect, event-driven source reflection,
  explicit text conflict review/resolution, and exact citation-to-vault navigation.
- Project Notes refresh/processing policies and one-version selective OCR,
  image description and embedding requests, including bounded folder previews.
- Native Hermes schedule observation in CLI/Portal and project-owned Hermes
  declarations. Hermes retains its scheduler; LOOM capabilities remain a separate
  route for project coding-agent jobs.
- General authorized agent SSH to the Mac, separate from the paired desktop
  computer-use integration and ORCA's shared-browser surface.
- Matching Notes recovery cohorts and optional bounded client vault captures.

### Improved

- Indexed lexical candidate retrieval, batched search and embedding work,
  source-version lookup, queue draining and idle worker/scanner behavior.
- Recoverable archive lifecycle, watcher retries, schedule delivery recovery,
  and update restart behavior.
- Application-data Notes enrollment, source-specific attachment processing,
  provenance reconciliation guidance and agent-visible errors.

### Compatibility And Known Limits

- PostgreSQL migrations now extend through 00083. Follow the migration/update
  path; do not mix newer sources with an older schema or assume SQL downgrades.
- The Notes plugin is a pinned overlay on LiveSync 1.0.32. Stock clients and
  unreviewed upstream updates are not interchangeable with the paired build.
- Text edits are writable; binary attachments are source-owned references.
  Reference snapshots are limited to 64 MiB, independently of Notes intake limits.
- Handwriting/equation recognition is optional. OCR, vision and embeddings are
  selectable processing, not requirements for every imported attachment.
- Large imports and searches have no latency SLA. Further throughput, ranking
  and resource-pressure optimisation is planned for the next cycle.
- Cloud inclusion and application-consistent recovery are different claims.
  Client vault captures do not capture a live native browser database or a
  phone's unsent offline edits.
- Installation is manual; example host bindings are synthetic. Legacy Portal
  forms do not yet have complete parity with file-first project workflows.

See the [v0.9.0 recovery guide](https://github.com/Liaust/LOOM/blob/v0.9.0/docs/operations/backup-restore-and-drills.md).

## public-preview-2026-09-15

Initial clean-history, privacy-reviewed source release: coordination, projects,
managed applications, storage/recovery, Notes search, qualified Provenance,
optional agent integrations, licensing and public documentation.

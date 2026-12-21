# LOOM

**A self-hosted workspace for people and AI agents.**

Capture a thought, a document, or a task. Ask an agent to work on it. Come
back later and open the result without having to find the conversation.

Your files stay in ordinary folders. LOOM connects the original capture,
the task, and the result. Work in the app, an editor, or a terminal. You do
not have to register a folder as a project.

[Build from source](docs/operations/installation.md) |
[User guide](docs/user-guide/README.md) |
[Changes in v0.10.0](CHANGELOG.md#0100) |
[Contributing](CONTRIBUTING.md) |
[Security](SECURITY.md)

## A task someone else can pick up

Two venues send quotes for a workshop. One charges extra for equipment.
You need to compare the cost for 40 people, not sort another folder of PDFs.

1. In Inbox, choose **Create a shared task**. Title it **Compare workshop
   quotes**, ask **Which room costs less for 40 people, including equipment?**,
   attach the fictional North Hall and River Room quotes, and save. An ordinary
   capture would stay a note instead.
2. Give the task to an agent that already has the right access. Ask it to
   save the comparison in `Workshops/comparison.md` and link that file to
   the original task.
3. Open the task from the capture, or give its ID to someone in a new
   session. They can open the report and check its numbers against the quotes.

On a configured installation, the CLI can read the same task. Replace
`T42` with the ID returned by the first command.

```sh
loom work task list --text "Compare workshop quotes" --json
loom work task show T42 --json
loom work task links T42 --json
```

## What LOOM does

- **Inbox** keeps captures and links to where they were filed.
- **Files** browses originals in Boxes and Storage. Some locations are
  writable; others are protected or read-only.
- **Boards** let each group of tasks use its own fields. A venue shortlist
  can track capacity and fees; a software release can track the target OS
  and a blocking bug. [Try a board with custom fields](docs/user-guide/boards-and-handoffs.md#give-a-board-its-own-vocabulary).
  A task has one home and can be referenced elsewhere. Assignment does not
  start an agent or give anyone access to a file.
- **Search** finds files by name and can search the contents of covered
  notes and documents. Browsing does not depend on indexing.
- **Health and Activity** separate reports from the services themselves
  from resource use and activity history.

Use your own tools for editing, execution, schedules, and agent sessions.
Use LOOM where work needs to outlast a conversation.

## Clients and agents

The [Mac](modules/workspace-electron/README.md) and [iPhone](modules/workspace-mobile/README.md)
clients share an editor and the same Inbox and Boards views. The
[agent examples](ai-loom-pack/host-instructions/README.md) explain what an
operator configures. [Herdr helpers](modules/loom-work/README.md) demonstrate
how independent sessions can be surfaced without hosting them in LOOM.
The project journal linked in GitHub's About section covers the design
decisions and the author's installation.

## Distribution

v0.10.0 is a source release, not a hosted service or a public binary
download. You supply your own infrastructure and accounts. Start with a
fresh workspace; upgrading an existing v0.9.0 installation in place is not
a supported path for this release.

Original LOOM work is [Apache-2.0](LICENSE). Dependencies and upstream patches
retain their own licenses; see [NOTICE](NOTICE) and the
[third-party notices](THIRD_PARTY_NOTICES.md). LOOM is an independent project
by [Liaust](https://github.com/Liaust).

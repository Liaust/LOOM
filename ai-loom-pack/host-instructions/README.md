# Operator-Installed Host Instructions

These are **examples**, not active grants. Replace every sample identity,
account, location and permission with your reviewed local policy before
installation. Never rely on a sample to authorize an external action.

These are host bootstrap sources, not project workspace templates or named-agent
identities. The operator installs `codex/AGENTS.md` into each already-approved
Codex home on Main, preserving any existing user instructions. It is not
automatically scaffolded into new repositories. The global bootstrap and
`CODEX-IDENTITY.md` are account-neutral. `loom box context --json` derives the
selected Box's `.loom/agents/WORKFLOW.md`, including from nested Git checkouts.
Install reviewed `boxes/<key>/` policy sources at that directory. Personal's
`CODEX-ACCOUNT.md` alone contains the example Codex/ExampleOwner binding, not secrets.
For explicitly Personal tasks outside a Box, install that same Personal policy
bundle at `CODEX_HOME/box-policies/personal/`; never use it for Company fallback.

Personal's companion `BASECAMP-ORGANIZATION.md` is copied from the exact section
between `BEGIN LOOM SHARED BASECAMP ORGANIZATION` and
`END LOOM SHARED BASECAMP ORGANIZATION` in
`templates/morathustra/protocols/BASECAMP.md`. That marked section is the sole
source for shared organizational rules. Do not copy the named identity sections
into a general-agent bootstrap or maintain a second edited organizational copy.
Install it alongside Personal's policy, not as global Company instructions.
This gives each runtime a complete local instruction copy without a live
cross-workspace dependency or edits to the official Basecamp skill.

Publish only from a reviewed source checkpoint, refuse unexpected existing
content, and verify installed hashes. Existing sessions may need a new session
to load their bootstrap; do not interrupt them or restart services just to
refresh instructions. Merge only reviewed operational deltas in named workspaces;
never replace learned SOUL/USER/MEMORY, skills, settings or conversations from
templates. Keep private before-images outside captured native state. Authentication,
credentials, defaults and schedules are not changed by installing these files.

Main's Box-selected `basecamp`/`gh` launchers dispatch absolute native binaries,
using the existing trusted Box account-context mapping. Explicit cross-Box use
is `loom-box-tool --box <Box ID> <tool> ...`. No reduced command API or approval
classifier is introduced; Company Basecamp approval remains task policy.
Named `loom-mina-*` tools remain fixed Personal identities. Missing Company
bindings refuse instead of using Personal credentials. Shared Unix access is
not a security boundary; account sign-in and normal cloud proof remain separate.

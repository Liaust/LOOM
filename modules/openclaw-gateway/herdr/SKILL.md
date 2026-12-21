---
name: openclaw-in-herdr
description: Use the native OpenClaw CLI for Personal specialist sessions and goals on Main. Herdr automatically observes the work.
---

For authorized Personal specialist work, use the installed `openclaw` CLI
from Main's existing `agents` account with its native local authentication. Do not
start another gateway, borrow a profile or route Company material to Personal.
Give the specialist the real paths and scope it needs. Keep secrets out of
arguments, briefs, logs and public searches.

## Start and follow native work

For gateway methods use `openclaw gateway call METHOD --json --params JSON`
with `--expect-url ws://127.0.0.1:18891`.

1. List agents with `openclaw agents list` or gateway `agents.list`. Reuse a
   suitable specialist with its own tools, native skills and configuration.
2. Call `sessions.create` with that `agentId` and a unique
   `idempotencyKey`. Save the returned `key` and `sessionId`.
   Use a new conversation for each independent request. If creation is
   uncertain, inspect the inventory before retrying.
3. Call `chat.send` with `sessionKey`, `expectedSessionId`, `deliver: false`
   and a unique `idempotencyKey`. For one turn, write a plain-language
   brief that starts with a sentence, not a slash command. Omit admin-only
   provenance flags. Check for an error even when the CLI exits normally.
   For a requested goal, set `message` to `/goal start <objective>`. Include
   the source path, output path and stopping criteria. Submit once. The
   specialist uses native files, shell and discovered skills.
4. Find that same key with `sessions.list` or `sessions.describe`. Check
   the goal status, active run, and actual saved result. Use `chat.history`
   for the reply. A timeout calls for inspection of that session. Follow
   up with a fresh `chat.send` idempotency key and the same session key and
   expected session ID. To stop the identified run when asked, use
   `chat.abort` with its exact `runId`, `sessionKey`, and `sessionId`.
   Check the returned outcome and current run state before retrying.

Delegation works with Herdr closed. When enabled, the observer follows active
native sessions and reuses an existing view for the same key. No Herdr
launcher, LOOM job or assignment record is needed. To attach
manually, run `openclaw tui --session SESSION_KEY` with the full returned key
in an existing terminal. In Herdr set `PI_PROGRAM_STATUS=1` for that
invocation. Closing the TUI leaves work with the gateway. Escape interrupts
its current turn. Use a native goal pause if the user requests it.

Use the native `openclaw cron` operations for an explicitly requested
schedule. Inspect the existing schedule first and preserve held jobs.

## Change a specialist only when needed

For an authorized new role, use `agents.create` with `--admin`, `agentId`,
`name` and `onboarding: false`. Use its returned ID. Keep reusable methods in
the specialist's `AGENTS.md`; for a researcher see
`/etc/loom-herdr/openclaw-researcher.md`. Keep the actual task in the session.
For reviewed edits, read with `agents.files.get` and write with
`agents.files.set` and `--admin`. Preserve the current content, pass the
returned workspace as `expectedWorkspace` and its file hash as
`expectedHash` (or `expectedMissing: true`), then read back the result.
For recovery inventory, `openclaw backup create --dry-run --json` shows native
backup scope; it does not create a backup.

An unbound specialist can do ordinary file work. When a managed resource
requires identity, have the specialist check `loom auth whoami --json` in its
own shell. The caller's account, credentials and grants do not transfer. Use
`openclaw skills list --agent <id> --json` and its `modelVisible` result when
skill discovery is unclear.

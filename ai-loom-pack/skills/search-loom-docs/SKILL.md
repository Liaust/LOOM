---
name: search-loom-docs
description: Find the right LOOM command for files, Inbox filing, shared Boards and agent handoffs, or check current documentation against installed behavior.
---

# Working in LOOM

Start with the requested result. Use known tools directly; this inspect-only
guide is for choosing a route, not a required step or permission to act.

| What you have | Where to start |
|---|---|
| A path or repository | Read its instructions and edit the original with normal tools. No project registration, indexing or task required. Use Files to relocate a folder with an existing managed binding. |
| A filename without a path | Search the likely folder with `rg --files`, or use `loom files roots --json` then `loom files find NAME --root ROOT --json`. |
| A topic or passage | Use `loom notes search` and check the original (`search-loom-knowledge`). No match does not prove absence. Use the dedicated Knowledge database for maintained facts when useful. |
| A person's capture | In the intended Box, `loom inbox list --box BOX --unfiled --json` or `loom inbox show ID --box BOX --json`. Check the result links before filing. |
| A board task or handoff | `loom work task show T42 --json` with the actual ID. Without one, filter by board, text, assignee or unanswered question. Continue that task, not a copy. |
| A service, session, schedule or external account | Use its native tool. `loom connections list --json` describes configured connections, not permission. For agent credentials see `use-loom-1password`. |

MINA, Tyler, Codex and OpenClaw use the same boards for Personal and Company work.
A Box's captures and source files do not become shared just because a task is.
Use `loom work --help --json` and the [handoff and filing examples](references/shared-boards.md).
Keep standing Basecamp capture and existing items in their own account.

If context is unclear, `loom auth whoami --json` identifies the runtime;
`loom box context --json` explains workspace scope. Follow the current
workspace's instructions and account rules. Do not borrow another profile.

## When you need documentation

Check installed `loom --help --json` or the subcommand's help for syntax.
For explanation use `loom docs search`, then `loom docs show` on the relevant
page. Check `loom docs status` if the corpus is missing or mismatched.
See [docs workflow](references/docs-workflow.md) for examples.

Answer the question directly. Cite the controlling page or command when
useful. Distinguish observed runtime behavior from plans, draft or deferred
pages and historical records. Report a mismatch rather than recommending
a retired command.

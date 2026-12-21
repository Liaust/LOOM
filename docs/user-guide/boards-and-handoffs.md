---
title: "Boards and Handoffs"
description: "Save a result and let another person or agent resume the same shared task."
audience: [user, agent]
tags: [loom, user-guide, boards, tasks]
status: draft
verified_at: null
source_scope: ["internal/loomcli/work.go", "internal/loomcli/work_read.go", "internal/loomcli/work_write.go"]
related: ["[[Files and Inbox]]", "[[Find Sources]]", "[[User Guide]]"]
---

# Boards and handoffs

A task has one home board. Other boards can reference it without making a
copy. The Inbox for Box captures keeps the original message and attachments;
the shared Inbox board holds tasks that do not yet have another home.
Assignment records who should pick the task up. It does not notify them,
launch their agent, or grant access to the quotes.

Give an agent that already has the necessary access this handoff:

> Continue the existing workshop task by ID. Read the two quotes linked
> from the capture. In the same work folder, save `Workshops/comparison.md`
> with both all-in prices and the difference. Link the file to the existing
> task and leave a brief note about anything still unresolved.

From a configured CLI, use the actual ID in place of `T42`. The list finds
matching open tasks; use `--status all` to include completed tasks.

```sh
loom work task list --text "Compare workshop quotes" --json
loom work task show T42 --json
loom work task links T42 --json
```

To attach a result with the CLI, the following **changes task state**.
Substitute the writable shared Files root returned by `loom files roots`
and the exact task ID. Link only after the result exists at that location.

```sh
loom work task link "$TASK_ID" --file-root "$FILES_ROOT" \
  --file Workshops/comparison.md --label "Workshop comparison"
```

In another authorized session, open the same task and verify there is one
comparison link, the file opens, and its numbers match the original quotes.
Check the current links before retrying a write after an unclear result. For
a CLI retry, reuse the original `--request-id` when you supplied one.

If a decision is still needed, record an outstanding question on the task.
A task being complete does not by itself answer the question.

## Give a board its own vocabulary

A shopping list only needs titles. For a workshop, a room can be on the
shortlist while its price still needs checking. Track that distinction on
the venue board, not in every other list. The task itself is still open
or done. No project registration or Knowledge entry is necessary.

The following example **creates a board and a new task**. Use it in an
empty example workspace, separately from the Inbox exercise above. Create
the board once and use its returned ID in place of B7:

```sh
loom work board add --input - --json <<'JSON'
{
  "title": "Workshop venues",
  "fields": {
    "stage": {"type": "choice", "options": ["checking", "shortlist", "declined"]},
    "cost_eur": {"type": "number"},
    "equipment_included": {"type": "boolean"}
  }
}
JSON
loom work task add "Check North Hall availability" --board B7 \
  --set stage=shortlist --set cost_eur=480 --set equipment_included=true --json
loom work task list --board B7 --where stage=shortlist --json
```

Fields belong to the home board. Use `text`, `number`, `boolean`, `date` or
`choice` for the questions that actually recur. On a release board,
`platform` might be a choice between Mac and iPhone, with a `test_date`
instead of a price. Plain tasks need none of these. To inspect an unfamiliar
board, read `loom work board show B7 --json` first. Use `--include-refs` in
a separate task list when you also want tasks from other boards; it cannot
be combined with a local `--where` filter.

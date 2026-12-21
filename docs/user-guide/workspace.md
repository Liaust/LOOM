---
title: "Files and Inbox"
description: "Open original files, capture the workshop quotes, and check where the capture leads."
audience: [user, agent]
tags: [loom, user-guide, files, inbox]
status: draft
verified_at: null
source_scope: ["internal/loomcli/files.go", "internal/loomcli/inbox.go", "modules/workspace-electron/renderer/inbox-view.js"]
related: ["[[Getting Started]]", "[[Boards and Handoffs]]", "[[Find Sources]]"]
aliases: ["Desktop Workspace", "Files Storage And Lane"]
---

# Files and Inbox

## Work on the originals

Start in Files and open the ordinary folder that holds the work. Use an editor
appropriate to the file. A Box is a normal place for writable work; Storage
can contain writable or protected locations. Treat a root or path marked
read-only as read-only. Do not write into a generated backup view.

A draft or an offline save is not proof that the server accepted the edit.
Keep pending work and inspect any conflict before retrying or replacing the
original. Browsing, text search, and backup coverage are separate.

## Capture one workshop task

1. Open **Inbox**, pick the Box from [Getting started](getting-started.md),
   and choose **Create a shared task**.
2. Enter **Compare workshop quotes** and **Which room costs less for 40
   people, including equipment?** Attach both quotes and save.
3. Check Inbox history for the saved capture and open its linked task.
   Record that task ID. A normal Inbox note without the task action does
   not create a shared task. Do not create a second task if the first
   capture already has one.

To inspect an existing capture by ID from a configured CLI, substitute
your Box key and the actual message ID:

```sh
loom inbox show "$CAPTURE_ID" --box "$BOX_KEY" --json
```

The original and its links tell you what was captured and where the result
belongs. A filing link records a confirmed destination; it does not copy or
move bytes. If Inbox still shows pending work, check the original capture
before submitting a new one. Continue in [Boards and handoffs](boards-and-handoffs.md).

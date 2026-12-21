---
title: "Find Sources"
description: "Find original files by path or name, and verify any content-search result against its source."
audience: [user, agent]
tags: [loom, user-guide, files, search]
status: draft
verified_at: null
source_scope: ["internal/loomcli/files_find.go", "internal/loomcli/notes.go", "modules/workspace-electron/renderer/app.js"]
related: ["[[Files and Inbox]]", "[[Boards and Handoffs]]", "[[Documentation CLI]]"]
aliases: ["Notes And Search"]
---

# Find sources

If you know the original path, open it directly. If you have the task ID,
check its links before looking for a similarly named file.

- **Search files** finds originals by filename. It does not require the file
  to be indexed. Check the selected Files root and folder. If a CLI result is
  incomplete, use its continuation cursor with the same query and scope.
- **Search contents** finds covered text when content search is configured.
  An empty result can mean a source is outside coverage, has not been
  processed, or is not accessible to you. Check the original before quoting
  text or treating a result as current.

For example, on a configured installation:

```sh
loom files find north-hall.txt --root "$FILES_ROOT" --json
```

Set `FILES_ROOT` to the intended root reported by `loom files roots`. Verify
the returned path in Files. If search is unavailable, you can still browse
authorized folders; do not start an import or indexing run just to find a
known file.

For product help rather than your own files, use the
[documentation CLI](../cli/documentation.md).

---
title: "Documentation CLI"
description: "Search and validate the v0.10.0 guide locally without connecting to a server."
audience: [user, operator, developer, agent]
tags: [loom, cli, documentation]
status: verified
verified_at: "2026-12-21"
source_scope: ["internal/loomdocs", "internal/loomcli/docs.go"]
related: ["[[LOOM Documentation]]", "[[Build and First Run]]", "[[Boards and Handoffs]]"]
aliases: ["LOOM Docs CLI", "Docs Commands"]
---

# Documentation CLI

`loom docs` looks up product instructions, not your workspace files. It reads
Markdown and its metadata locally, without connecting to the daemon or
building a workspace index. From the source checkout:

```sh
go run ./cmd/loom --json docs --docs-dir docs status
go run ./cmd/loom docs --docs-dir docs search "workshop quotes"
go run ./cmd/loom docs --docs-dir docs inspect "Boards and Handoffs"
go run ./cmd/loom docs --docs-dir docs related "Files and Inbox"
```

With an installed CLI, replace `go run ./cmd/loom` with `loom`. Supply
`--docs-dir` to select this checkout rather than a packaged or discovered
corpus. The status command reports the source, document count, parse errors,
duplicate titles or aliases, and unresolved wikilinks. Check the issue list
even if the command exits successfully.

Inspection accepts an exact title, alias, or path relative to the corpus.
Use `--heading` for one section. The docs describe workflows;
`loom <command> --help` describes the options in your running CLI. Use the
[historical guide](https://github.com/Liaust/LOOM/tree/v0.9.0/docs) for v0.9.0.

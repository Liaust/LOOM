---
title: "Build and First Run"
description: "Check a fresh source build and identify what a configured LOOM workspace needs."
audience: [user, operator, developer]
tags: [loom, operations, configuration]
status: draft
verified_at: null
source_scope: ["go.mod", "cmd/loom", "cmd/loomd", "migrations", "modules/workspace-electron/package.json"]
related: ["[[Getting Started]]", "[[Documentation CLI]]", "[[Health and Recovery]]"]
aliases: ["Installation"]
---

# Build and first run

## Check the source

Use the Go version specified by [go.mod](../../go.mod) or a compatible newer
version. From the root of the v0.10.0 source checkout:

```sh
go build -mod=readonly ./cmd/loom ./cmd/loomd
go run ./cmd/loom --version
go run ./cmd/loomd serve --help
go run ./cmd/loom --json docs --docs-dir docs status
```

These are local build and discovery checks. `serve --help` does not start
the daemon. The documentation status should show a nonempty corpus and no
parse, duplicate-name, or link issues. There is no database or account needed
for these checks. The build command checks both targets without installing them.

To build the Electron renderer and run its tests, use Node.js 24 and npm:

```sh
cd modules/workspace-electron
npm ci
npm test
npm run build
```

A successful build does not verify a desktop connection, authorize a mobile
device, or produce a signed download. A Go development build can report a
development version rather than the release tag.

## Before opening a workspace

Set up the daemon on a host you control with an empty PostgreSQL database,
the migrations from the same checkout, a new data directory, and a writable
Box (a configured root for your working files). Use an explicit, private
connection to the daemon, not a public listener. Configure the client with
that connection and with access only to the fixture Box. Inspect
`loomd serve --help` and `loom --help` for the settings available in your
build; do not copy someone else's host configuration.

The source checks above do not provision a working desktop and server pair.
Do not point this build at an existing v0.9.0 database or Box. An in-place
upgrade is not supported by this guide.

Follow the [Mac source instructions](../../modules/workspace-electron/README.md)
for the native helper and SSH alias, or the [iPhone source instructions](../../modules/workspace-mobile/README.md)
for the simulator and device pairing. Once your operator has
configured access, run `loom health --json` on the configured CLI to check
daemon readiness, then follow [Getting started](../user-guide/getting-started.md).
Confirm that you can see the intended fixture files before capturing or
editing anything.

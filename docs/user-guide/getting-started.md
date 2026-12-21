---
title: "Getting Started"
description: "Check a configured workspace and prepare two fictional quotes for a first task."
audience: [user, agent]
tags: [loom, user-guide]
status: draft
verified_at: null
source_scope: ["internal/loomcli/root.go", "internal/loomcli/files.go"]
related: ["[[Build and First Run]]", "[[Files and Inbox]]", "[[Health and Recovery]]"]
aliases: ["Start With LOOM"]
---

# Getting started

This page assumes the daemon and your workspace access are already configured.
For a source checkout, start with [Build and first run](../operations/installation.md).

1. Open **Files** and select the intended Box. A Box is a configured work
   context; selecting it does not grant access to restricted locations.
2. Confirm you can see your synthetic files, not someone else's. From a CLI
   configured for the same installation, `loom files roots --json` lists
   the original-file roots visible to you. A connection error is not an
   empty folder.
3. In an ordinary `Workshops/` folder in that Box, make two small text
   files. No database import or indexing is needed.

| Fictional file | Quote |
| --- | --- |
| `north-hall.txt` | North Hall: room EUR 480, equipment included, seats 40. |
| `river-room.txt` | River Room: room EUR 420, equipment EUR 100, seats 40. |

Use these files in [Files and Inbox](workspace.md). The expected all-in totals
are EUR 480 and EUR 520 respectively; North Hall is EUR 40 cheaper. Make the difference
traceable to the quotes.

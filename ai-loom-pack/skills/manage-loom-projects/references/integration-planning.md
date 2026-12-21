# Plan Integration Before Infrastructure

For a change that introduces runtime, persistent state, scheduling or shared
infrastructure, or changes their ownership, design its fit with deployed LOOM
before implementing that infrastructure. Do not build a standalone deployment,
credential, task or sync system and only then discover how to retrofit it.

Keep a short integration section in the existing project/feature plan. A plain
library, ordinary folder, small fix or source read needs no new plan or approvals.

Keep member repositories and client deliverables portable. Work from
their normal source, build and test setup. Main can be the test host while the
requested deliverable runs elsewhere. Preserve existing workspace declarations
as context for retained bindings.
Resolve work policy with `loom box context --json`; account identity and work
Box are separate. Follow that Box's Basecamp rules throughout this guide:
Company reporting, even an existing-task update/completion or remote draft,
requires Operator's explicit approval. Prepare locally; never mirror Company
content into Personal task/knowledge systems. Missing auth holds only that tool.

## Record The Relevant Fit

- **Ownership and filesystem:** which node owns execution/source; the actual
  project and repository paths; where authoritative data lives. Use the existing
  project layout and normal ecosystem files. No fake Git membership, duplicate
  database, hidden second workspace or copy of generated views.
- **Existing owners:** use native execution, services and timers, approved
  profile credentials and existing file/knowledge and protection owners.
  Keep standing task capture and existing items in Basecamp. Use shared Boards
  when work is organized there.
  Keep durable decisions with the owning project and link the evidence. Do not
  clone these systems into an application. State which surfaces are unnecessary instead of activating
  everything by default.
- **Supported build and run path:** verify the current command/contract and
  actual producer/adapter support before choosing service wrappers or deployment
  architecture. Read known source/reference directly; use a relevant supported
  check when needed. Planned is not deployed, and declaration acceptance is not
  proof of working execution. Use the [retained application
  reference](managed-applications.md) only for old installations and evidence.
- **Bindings and lifetime:** use genuine settings and approved credential/data
  references, portable application code and normal package manifests. Choose the
  real runtime owner; persistent Main work must not accidentally depend on a Mac
  client or its harness remaining online. Local-only/Mac-native work can stay
  local when that is the intended product. Declare only requested managed effects.
- **Integration and acceptance:** identify the small bridge/code change, relevant
  interfaces and actual-use check, preserving current data/services. Publication,
  website login/contact and protection retain their own real authority/readiness.
  Neither a test nor a project declaration implies missing credentials are valid.

## Handle A Real Gap At Its Owner

If LOOM lacks a required build adapter or primitive, name that precise gap before
committing the application to an incompatible architecture. Prefer a reusable
backend integration in its actual owning source over repeated project-specific
wrappers, handwritten artifact hashes, copied validators or mandatory HTTP health
services for workers that do not need HTTP.

MINA and coding agents may implement substantial code and the integration
themselves when the accepted scope covers that source/effect. A separate
integrator is not automatically required. If the gap is outside the task's
scope, identify that bounded dependency and continue independent work; do not
invent support, bypass policy or force a language change merely to fit a missing
producer. A future Rust/Cargo plan, for example, is not evidence that the current
deployment can package Rust.

This planning step does not authorize deployment, credentials, public exposure,
spending or destructive changes. It also does not require registering every
script, adopting an optional repo-development pack, creating another document,
or obtaining Operator's approval for each ordinary implementation step. Pass the
relevant integration decisions to delegated workers without private agent memory.

## Report Substantial Friction

When LOOM substantially blocks a workflow, forces repeated rework/duplicate
infrastructure, or appears unable to support a required feature, write a concise
report in the owning project's existing issue/handoff area. Only add it to Basecamp
when the account policy authorizes it. Tyler prepares every proposed write
locally unless Operator already approved that exact change.
This applies during planning or implementation, even when the agent fixes the
problem in the same task. Routine tool errors need no separate report.

Investigate enough to distinguish a confirmed unsupported capability from a
bug, stale guidance, configuration, missing permission/credential, or an untested
hypothesis. Do not call a feature impossible merely because a command failed.
Include:

- Intended outcome and affected project/workflow.
- Expected versus observed behavior, relevant deployed version/source, bounded
  reproduction or command/error evidence, and what was actually checked.
- Analysis of the limitation, confidence and remaining unknowns; explain why the
  current supported LOOM path cannot meet the need when that is the conclusion.
- User impact, attempted alternatives and their tradeoffs, smallest proposed
  platform/protocol fix, and the exact dependency or decision still needed.
- Current status: blocked, mitigated or fixed, with verification if fixed.

Search the relevant approved Basecamp destination first. Update an existing
matching task or create one actionable follow-up, with a self-contained summary
and the report attached or included. A private filesystem path alone is not a
reader-accessible report; use a native Doc for longer material under the current
Basecamp protocol. Link any separately required LOOM-owned fix rather than
duplicating task state or routing company work into an unapproved account.
Keep credentials and unrelated private data out of the report.

Continue independent authorized work. Reporting is not a compulsory integrator
handoff, unlimited investigation, permission to bypass LOOM or authorization for
an unrequested platform change. If Basecamp access is unavailable, preserve the
report locally and explicitly hand off the outstanding Basecamp capture.

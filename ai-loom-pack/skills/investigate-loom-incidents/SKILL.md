---
name: investigate-loom-incidents
description: Diagnose a LOOM failure when the cause is unclear or spans services. Use the affected service's own evidence and verify the repair.
---

# Investigate LOOM Incidents

An obvious local defect needs a focused fix and a check, not an incident
process. For ambiguous failures, start with the smallest observation that
distinguishes the possible causes.

## Source-Of-Truth Order

1. User report, affected scope instructions, and current safety state.
2. The affected service's own result, health report or failure response.
3. Actual files, configuration, running revision and any relevant Activity.
4. Redacted logs and host evidence from approved read-only checks.
5. Release-matched docs, current CLI help, and the relevant runbook.
6. Hypotheses clearly separated from observations.

Do not edit generated views, delete failed artifacts, rotate credentials, or
restart/rebuild production merely to see whether the symptom disappears.

## Investigate And Repair

Compare expected behavior with the observed failure. Read the relevant
source, recent change or failing call. When ordering matters, compare
timestamps. A running process is not proof that its last transfer worked.
Preserve the relevant failure before changing it. Do not retry an uncertain
external effect just to reproduce it.

Choose a check that can disprove the likely cause. Avoid stacking speculative
fixes. Apply a reversible correction within the task's authority, then check
the original symptom and its direct effects. Report remaining uncertainty.
Use the [handoff guide](references/handoff.md) only if another owner needs
to continue or a support artifact would help.

## Safety Classification

- **Inspect:** status, events, job/worker/transfer records, redacted logs,
  source contracts, health, and support-bundle previews.
- **Plan:** timeline, reproduction, defect classification, rollback-aware repair
  plan, and owner handoff.
- **Safe run:** a single reversible repair in a non-production or explicitly
  scoped project fixture with direct validation.
- **Sensitive:** production restart/update/rebuild, credential use, data repair,
  restore, deletion, bulk retry, policy/authorization change, or external
  contact.

Repeated retries can destroy evidence or duplicate effects. Stop when the fix
path is no longer bounded or validation keeps failing after focused repair.

## Evidence Hygiene

Preserve concise relevant output, not indiscriminate logs. Redact secrets and
personal data. Never put credentials, Proton session state, tokens, private
memory, or unrelated user files into Git, Notes, Basecamp, handoffs, or support
artifacts. Correlation IDs and timestamps should use the system's actual values.

## Current Environment

Main is the live system. MINA uses native Hermes; independent native Codex
and direct SSH/CLI remain available. ORCA is retired. Existing Main browser and Mac bridge
tools have separate targets. Check the affected route, not every node, and use
known commands directly; consult current help for an unfamiliar operation.
Old acceptance notes establish only their dated scenario, not present availability
or a blanket restriction. Report a route as unavailable only from current evidence.

## Escalation

Fix task-owned project defects directly. The current agent may implement a
LOOM-core repair in its real development checkout when that scope is authorized;
coordinate actual concurrent owners rather than requiring another coding agent.
For host policy, credentials or another effect outside the task, request the
exact missing authority or involve its actual owner. Hold only dependent work
and continue independent implementation. Skills organize work; they do not grant
permission or justify bypassing a failed supported interface with an unmanaged
service, copied validators or a substitute test platform.

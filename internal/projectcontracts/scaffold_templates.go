package projectcontracts

import "embed"

// repositoryDevelopmentPackTemplates is copied only into a new LOOM project's
// project-local agent-pack directory. It is never installed into a repository.
//
//go:embed all:repo_development_pack
var repositoryDevelopmentPackTemplates embed.FS

const rootContractTemplate = `kind: loom.project
schema_version: project.contract.v0.4

project:
  id: {{.ProjectID}}
  slug: {{.Slug}}
  name: {{printf "%q" .Name}}
  description: ""
  owner_node: {{.OwnerNode}}
  status: draft

facets:
{{- range .Facets}}
  {{.}}: true
{{- end}}

{{if or .HasSyncPolicy .HasBackupPolicy .HasWorkerPolicy .HasSecrets}}
policies:
{{- if .HasSyncPolicy}}
  sync: .loom/contracts/sync.yaml
{{- end}}
{{- if .HasBackupPolicy}}
  backup: .loom/contracts/backup.yaml
{{- end}}
{{- if .HasWorkerPolicy}}
  workers: .loom/contracts/workers.yaml
{{- end}}
{{- if .HasSecrets}}
  credentials: .loom/contracts/credentials.yaml
{{- end}}
{{end}}
portal:
  display_group: projects
  summary: ""

metadata:
  scaffolded_by: loom
  scaffold_preset: {{.Preset}}
`

const loomGitignoreTemplate = `state/
tmp/
`

const noteContentTemplate = `---
title: {{printf "%q" .Title}}
created_at: {{printf "%q" .CreatedAt}}
updated_at: {{printf "%q" .UpdatedAt}}
---

# {{.Title}}

LOOM indexing reads these timestamps but never rewrites source frontmatter.
Update ` + "`updated_at`" + ` when the note changes materially.
`

const datedFileManifestTemplate = `file:
  path: {{printf "%q" .Path}}
created_at: {{printf "%q" .CreatedAt}}
updated_at: {{printf "%q" .UpdatedAt}}
metadata: {}
`

const datasetManifestTemplate = `dataset:
  key: {{printf "%q" .DatasetKey}}
  title: {{printf "%q" .Title}}
created_at: {{printf "%q" .CreatedAt}}
updated_at: {{printf "%q" .UpdatedAt}}
sources: []
`

const conciseRootReadmeTemplate = `# {{.Name}}

This is a LOOM project. Human-authored work stays in the visible project
folders; portable LOOM metadata and guidance live under ` + "`" + `.loom/` + "`" + `.

- Project slug: ` + "`{{.Slug}}`" + `
- Owner node: ` + "`{{.OwnerNode}}`" + `
- Preset: ` + "`{{.Preset}}`" + `
- Enabled facets: ` + "`{{.FacetList}}`" + `

For changes to LOOM declarations:

` + "```sh" + `
loom project validate .
loom project plan .
` + "```" + `

See ` + "`.loom/project.yaml`" + ` for project identity and ` + "`AGENTS.md`" + ` for the
agent entry point. Use ` + "`loom project register .`" + ` if the owner wants LOOM to
track this project. Run project code and native clients directly.
`

const conciseRootAgentsTemplate = `# Project Agent Entry Point

<!-- loom-managed: project-agent-entry/v1 -->

Your default working boundary is this project root.

Resolve the work Box and its operating policy with ` + "`loom box context --json`" + `;
ancestor instructions outside a member Git root may not have loaded. Actor,
Box and service account are distinct. Every Company Basecamp write, including
routine updates/completion and remote drafts, needs Operator's explicit approval.
Prepare locally; never mirror Company work into Personal Basecamp/knowledge.
Registration is optional. Ordinary code, builds and tests use native tools;
portable member repos need no LOOM SDK, runtime declaration or protocol pack.
Use the native owner for services and schedules, without a generic job or
capability. Declare only requested managed effects.
Treat older ORCA and Main Provenance instructions as historical only.

When changing infrastructure, verify the existing owner, real paths, data and
deployment support in the existing plan. Use ` + "`manage-loom-projects`" + ` when
you need LOOM-specific details; ordinary edits need no new ceremony.

Report substantial LOOM friction or suspected unsupported features with evidence
in the project and Basecamp; use ` + "`manage-loom-projects`" + ` for reporting detail.
Apply the selected Box's write/approval rules to that reporting; Company changes
are proposals until Operator approves the exact external effect.
Continue independent authorized work; do not silently bypass LOOM.

Before changing LOOM declarations or managed resources, read ` + "`.loom/project.yaml`" + `,
` + "`.loom/agents/project.md`" + `, and the relevant files under
` + "`.loom/agents/surfaces/`" + ` if present.

For known files, use scoped ` + "`rg --files`, `rg`" + ` and direct reads on the owning
machine, without LOOM search, registration or health preflight. Use Notes for
discovery and owning project files for durable decisions; get exact references
directly. Use local ` + "`--help`" + ` or ` + "`search-loom-docs`" + ` only when needed.

File ordinary folders by moving them. Use Files for a registered folder so
its location record follows. Filing does not change project status or stop
services. Keep drafts on refusal; leave indexing and bulk transfers paused.

Keep notes, decisions and evidence with their original files. Preserve source
dates and attribution. Tags, links and direct SQL curation in the dedicated
Knowledge database are optional. Project workers use their own identity.

Edit canonical project sources only. Never edit generated ` + "`loom-storage`" + `
views. For changes to LOOM metadata, validate with ` + "`loom project validate .`" + `
and review ` + "`loom project plan .`" + ` before optional project registration.
Leave storage and backup changes to the responsible owner. Escalate node,
storage, backup, credential, or LOOM-core defects with evidence instead of
broadening the project boundary.

Use your profile's native skills and CLI, MCP and SSH connections. They do
not grant authority. New LOOM secrets are private to the creating OpenBao
profile; another profile needs an explicit grant. Preserve existing logins and
approved Proton Pass bindings. Project declarations use logical references,
not secret values. Keep private agent memory and machine-local settings out
of source.

The optional repository-development pack lives at
` + "`.loom/agent-packs/repo-development/`" + `. It is reference and template material,
not an installed repository control plane. Only a repository-leading agent may
explicitly opt a repository in by creating and reviewing its own Git-tracked ` + "`.repo/`" + ` commit.
LOOM scaffolding, validation, and planning never copy, update, or apply the pack
inside repositories.
`

const projectAgentsTemplate = `# {{.Name}} Project Guidance

<!-- loom-managed: project-guidance/v1 -->

This project is identified by ` + "`.loom/project.yaml`" + ` as ` + "`{{.Slug}}`" + ` and is owned
by the ` + "`{{.OwnerNode}}`" + ` node. Work with project-relative paths so the same tree
can be used from a workspace node, main, or an agent-managed checkout.

- Enabled facets: ` + "`{{.FacetList}}`" + `

Use this loop for contract changes:

` + "```sh" + `
loom project validate .
loom project plan .
` + "```" + `

Run scripts, services and timers with their native owners. Keep human content
in its ordinary files and any requested LOOM declarations under ` + "`.loom/`" + `.
Optional registration is not a condition of file work. Search, offline access
and verified protection are separate; keep indexing and bulk transfers paused.
The credential contract still accepts logical references with environment
or absolute-file sources. It never contains credential values or grants
access to an OpenBao profile.

This project carries an optional repository-development pack at
` + "`.loom/agent-packs/repo-development/`" + `. The pack is not installed into any
member repository. A repository-leading agent must explicitly opt in, verify
the authoritative membership and owner backlink, review the complete
` + "`.repo/`" + ` diff, and commit it in that repository. Never apply or upgrade the
pack automatically.
`

const surfaceAgentsTemplate = `# {{.Facet}} Surface Guidance

<!-- loom-managed: project-surface-guidance/v1 -->

This guidance applies to the ` + "`{{.Facet}}`" + ` facet of {{.Project}}.

- Keep authored paths project-relative.
- Treat source files and contracts as authoritative over backend projections.
- Never store secret values in the project.
- Run ` + "`loom project validate .`" + ` after changing LOOM metadata.
`

const rootReadmeTemplate = `# {{.Name}}

This is a LOOM project scaffold. A LOOM project is a folder that describes
something the user is working on: notes, code, scripts, automations,
connectors, modules, datasets, documentation, or any combination of those.

The folder is the source of truth. LOOM reads the contracts in this tree,
validates them, registers declared intent in the backend, and activates specific
runtime surfaces only when asked.

## Project Identity

- Project slug: ` + "`{{.Slug}}`" + `
- Owner node: ` + "`{{.OwnerNode}}`" + `
- Project provider: ` + "`{{.ProjectProvider}}`" + `
- Preset: ` + "`{{.Preset}}`" + `
- Facets: ` + "`{{.FacetList}}`" + `

## First Commands

Validate local contracts:

` + "```sh" + `
loom project validate .
` + "```" + `

Preview what LOOM would register:

` + "```sh" + `
loom project plan .
` + "```" + `

Register declared project intent:

` + "```sh" + `
loom project register .
` + "```" + `

Nothing becomes active just because a file exists. Validation, registration,
activation, and watched-root application are explicit lifecycle steps.

## Native execution

Run project programs directly and use each service through its own client.
Historical capability addresses remain in the project declarations.

## Activation Order

Use this order when enabling runtime behavior:

1. Validate and plan the project.
2. Register the project.
3. Run project programs directly and configure triggers at their owners.
4. Apply watched-root policy only when the owner node should use the sync,
   backup, and indexing plan.

Example:

` + "```sh" + `
loom project apply-watch-policy {{.Slug}} --project-root .
` + "```" + `

## Facets

- ` + "`notes/`" + `: markdown project knowledge that can be synced and indexed
- ` + "`repos/`" + `: project-associated code and repository references
- ` + "`scripts/`" + `: native scripts and their retained declarations
- ` + "`workflows/`" + `: executable workflow packages and design-only workflow intent
- ` + "`connectors/`" + `: historical connector declarations
- ` + "`schedules/`" + `: historical schedule declarations
- ` + "`direct_events/`" + `: historical event declarations
- ` + "`modules/`" + `: larger LOOM expansion packages
- ` + "`datasets/`" + `: datasets, samples, fixtures, or external data references
- ` + "`docs/`" + `: operational documentation for humans and agents
- ` + "`secrets/`" + `: credential references only, never secret values
- ` + "`policies/`" + `: sync, backup, worker, and credential policy
- ` + "`tests/`" + `: validation and smoke-test helpers

Read facet-specific ` + "`AGENTS.md`" + ` files before changing a facet. Start with
` + "`docs/contracts.md`" + ` when creating or modifying LOOM contracts.
`

const rootAgentsTemplate = `# AGENTS

This folder is a LOOM project source tree.

LOOM records project identity, declared resources and watched-root policies.
Run programs directly and configure triggers at the service that owns them.

From an agent or developer perspective, this project folder is the source of
truth. The backend is derived from it through explicit lifecycle commands.

## Project Mental Model

A LOOM project is anything the user is working on: notes, research, scripts,
automations, connectors, modules, datasets, documentation, or a mix of those.

The root contract is ` + "`" + `loom.project.yaml` + "`" + `. It defines:

- project identity, including slug, name, owner node, and status
- enabled facets, such as ` + "`" + `notes` + "`" + `, ` + "`" + `scripts` + "`" + `, ` + "`" + `direct_events` + "`" + `, and ` + "`" + `connectors` + "`" + `
- provider defaults for project-owned scripts and workflows
- policy files for sync, backup, workers, and credential references
- portal metadata used by the human terminal interface

Each facet folder can contain its own contracts. LOOM reads these contracts
during validation and registration. LOOM does not create backend runtime state
just because files exist.

## Lifecycle

Use this loop when developing the project:

` + "`" + `` + "`" + `` + "`" + `sh
loom project validate .
loom project plan .
loom project register .
loom project doctor {{.Slug}} --project-root .
loom project diff . --project {{.Slug}}
` + "`" + `` + "`" + `` + "`" + `

Registration records the project and its declarations. Historical script,
workflow, connector and event declarations remain available for inspection.
Apply watched-root policy explicitly when the owner node should use it.

## Facet Map

- ` + "`" + `notes/` + "`" + `: durable markdown knowledge; can be synced, indexed, and backed up
- ` + "`" + `repos/` + "`" + `: project-associated repository or code references
- ` + "`" + `scripts/` + "`" + `: native scripts and their retained declarations
- ` + "`" + `workflows/` + "`" + `: executable workflow packages and design-only workflow intent
- ` + "`" + `connectors/` + "`" + `: historical connector declarations
- ` + "`" + `schedules/` + "`" + `: historical schedule declarations
- ` + "`" + `direct_events/` + "`" + `: historical event declarations
- ` + "`" + `modules/` + "`" + `: larger LOOM expansion packages and module registration contracts
- ` + "`" + `datasets/` + "`" + `: project datasets or dataset references
- ` + "`" + `docs/` + "`" + `: project documentation for humans and agents
- ` + "`" + `secrets/` + "`" + `: secret references only, never secret values
- ` + "`" + `policies/` + "`" + `: sync, backup, worker, and credential reference policy
- ` + "`" + `tests/` + "`" + `: validation and smoke scripts for this project

Read the facet-specific ` + "`" + `AGENTS.md` + "`" + ` file before editing a facet.

## Safe Editing Rules

- Treat ` + "`" + `loom.project.yaml` + "`" + ` as the root project contract.
- Edit source contracts and source files; do not invent backend IDs by hand.
- Keep contract names, keys, slugs, provider keys, and endpoint names stable
  unless all dependent targets are updated.
- Store credential names and references only; never store secret values.
- Do not assume validation, planning, or registration starts background work.
- Do not assume scaffolded schedules, direct events, scripts, connectors, or
  modules are active.
- Prefer small, deterministic examples that can be validated and smoke-tested.
- Run ` + "`" + `loom project validate .` + "`" + ` after changing contracts.
- Run ` + "`" + `loom project plan .` + "`" + ` to inspect the read-only registration plan before
  registration or activation.

## Common Development Paths

Run a new script through its executable entrypoint. Configure schedules and
webhooks with the program or service that handles them. Test with disposable
inputs and document the expected output and side effects.

To add sync or backup behavior:

1. Update notes/repos/policy contracts.
2. Run ` + "`" + `loom project watch-plan .` + "`" + `.
3. Register the project.
4. Run ` + "`" + `loom project apply-watch-policy {{.Slug}} --project-root .` + "`" + `.
5. Check ` + "`" + `loom project sync-status {{.Slug}}` + "`" + `.
6. Check ` + "`" + `loom project backup-status {{.Slug}}` + "`" + `.

If something is unclear, prefer adding documentation or examples before adding
new runtime behavior.
`

const notesReadmeTemplate = `# Notes

Use this folder for durable markdown knowledge about the project.

Notes are meant to survive beyond a single terminal session or chat. They can
become synced, indexed, and queryable project knowledge when the owner node
applies the project watch policy.

## What Belongs Here

- research notes
- decisions and rationale
- implementation outlines
- operating notes
- source summaries
- project status notes
- explanations of scripts, connectors, schedules, direct events, or modules

Prefer small named markdown files over one large scratchpad.

## Notes Contract

` + "`loom.notes.yaml`" + ` declares notes sync/index intent.

In this template:

` + "```yaml" + `
notes:
  sync: true
  index: true
  backup: true
` + "```" + `

That means notes are intended to become synchronized/indexed knowledge while
the full notes folder is preserved as backup material. Markdown/text files are
eligible for the text pipeline; attachments are backed up without becoming text
objects by default.

## Lifecycle

From the project root:

` + "```sh" + `
loom project validate .
loom project watch-plan .
loom project register .
loom project apply-watch-policy {{.Slug}} --project-root .
loom project sync-status {{.Slug}}
` + "```" + `

Validation and registration do not scan the folder by themselves. The owner
node applies watched-root desired state after the explicit apply step.

## Writing Rules

- Use markdown.
- Keep headings descriptive.
- Include source links or references when useful.
- Include capability URLs when documenting LOOM capabilities.
- Include schedule keys or direct-event keys when documenting automations.
- Do not store secrets, API keys, private payloads, or one-time codes.
- Do not put generated artifacts here unless the user wants them indexed.

## Notes Versus Docs

Use ` + "`notes/`" + ` for durable project knowledge.

Use ` + "`docs/`" + ` for operational instructions, contract authoring guides, runbooks,
and troubleshooting material.
`

const notesAgentsTemplate = `# Notes Agents

This folder contains durable project knowledge.

LOOM treats notes as source material that can become searchable, synchronized,
and backed up. Notes are not just scratch text. They are part of the project's
long-term context for humans, agents, and later database/object search.

## What Belongs Here

Use markdown files for:

- project decisions and rationale
- research notes
- implementation outlines
- external source summaries
- operational runbooks
- design notes for scripts, connectors, schedules, direct events, and modules
- status notes that should survive beyond a single chat session

Prefer small, named files over one large scratchpad. A future user or agent
should be able to find the relevant note by filename and heading.

## Notes Contract

` + "`" + `loom.notes.yaml` + "`" + ` declares how this notes folder should participate in LOOM.

In this template it declares that notes should be:

- synced as selected files
- indexed as markdown text
- treated as project knowledge
- included and excluded through explicit glob rules

The notes contract does not start filesystem watching by itself. LOOM compiles
notes and policy intent into watched-root desired state. The owner node-agent
then applies that watched-root policy explicitly.

Useful commands from the project root:

` + "`" + `` + "`" + `` + "`" + `sh
loom project validate .
loom project watch-plan .
loom project apply-watch-policy {{.Slug}} --project-root .
loom project sync-status {{.Slug}}
` + "`" + `` + "`" + `` + "`" + `

## Relationship To Sync, Indexing, And Backup

Notes are usually the most important synced content in a project.

When sync is enabled, the owner node-agent scans the configured notes root and
reports matching markdown/text files to main. When indexing is enabled,
markdown/text content can be turned into searchable objects. Non-text
attachments in notes are still backup material, but they do not enter the text
pipeline by default.

Do not assume every file in the project is synced. The contract and policies
decide what LOOM should track.

## Editing Rules

- Use markdown for durable notes.
- Keep headings descriptive.
- Keep links and source references explicit.
- Do not store secret values, API keys, access tokens, private credentials, or
  one-time codes.
- If a note describes a capability, include its capability URL when known.
- If a note describes an automation, include the schedule key, direct-event key,
  or target capability URL when known.
- If you change sync/index intent, update ` + "`" + `loom.notes.yaml` + "`" + ` or the project
  policy files and run validation.

## Common Mistakes

- Do not use notes as a hidden configuration surface. Runtime behavior belongs
  in contracts such as ` + "`" + `loom.script.yaml` + "`" + `, ` + "`" + `loom.exposure.yaml` + "`" + `,
  ` + "`" + `loom.schedule.yaml` + "`" + `, or ` + "`" + `loom.direct_event.yaml` + "`" + `.
- Do not place large generated artifacts here unless the user explicitly wants
  them synced and indexed.
- Do not move or rename important notes without considering search, references,
  and backup history.
- Do not assume validation means the node-agent has already scanned or synced
  the folder.
`

const notesContractTemplate = `kind: loom.notes
schema_version: notes.contract.v0.3

notes:
  status: draft
  sync: true
  index: true
  backup: {{if .HasBackupPolicy}}true{{else}}false{{end}}
  root_key: notes
  path: .
  include:
    - "**/*"
  exclude: []
`

const scriptsReadmeTemplate = `# Scripts

Run each script at its native entrypoint. Retain the package manifest and any
older exposure declarations for inspection.
`

const scriptsAgentsTemplate = `# Script guidance

Test the entrypoint directly with disposable inputs. Document the required
working directory, dependencies, inputs, outputs and side effects. Keep
credentials outside the project source tree.
`

const scriptPackageReadmeTemplate = `# Hello World Script

Run the example from this folder with ./run.sh.
`

const scriptManifestTemplate = `kind: loom.script
id: hello_world
name: Hello World
version: 0.1.0
description: Minimal scaffolded script package.

entrypoint:
  command:
    - ./run.sh

runtime:
  shell: bash

inputs: {}
outputs: {}

execution:
  timeout_seconds: 30
  network: false
  filesystem:
    mode: read_only

artifacts: []
usage_documents:
  - path: README.md
metadata:
  scaffolded_by: loom
`

const scriptRunTemplate = `#!/usr/bin/env bash
set -euo pipefail
printf '{"message":"hello from LOOM project script"}\n'
`

const scriptExposureTemplate = `kind: loom.script_exposure
schema_version: script.exposure.v0.3

expose:
  enabled: true
  provider: project
  endpoint: hello_world
  display_name: Hello World
  description: Minimal scaffolded script capability.

capability:
  class_namespace: project
  class_name: scaffolded_script
  form: job
  risk_level: low
  execution_authorization_level: 1
  requires_approval: false
  side_effects: []
  input_schema:
    type: object
  output_schema:
    type: object

execution:
  default_mode: wait_until_started
  wait_timeout_seconds: 120

credentials:
  required: []
`

const workflowsReadmeTemplate = `# Workflows

Run workflows through their own program or service. The historical workflow
contracts describe entrypoints, inputs and earlier usage.
`

const workflowsAgentsTemplate = `# Workflow guidance

Use the native entrypoint and disposable inputs for a smoke check. Document
side effects and the workflow owner's retry and recovery behavior.
`

const workflowReadmeTemplate = `# Example Workflow

Run the example from this folder with ./run.sh.
`

const workflowRunTemplate = `#!/usr/bin/env bash
set -euo pipefail

result_file="${LOOM_RESULT_FILE:-}"
if [ -z "$result_file" ]; then
  printf '{"status":"ok","outputs":{"message":"hello from LOOM project workflow"},"artifacts":[]}\n'
  exit 0
fi

cat > "$result_file" <<'JSON'
{
  "status": "ok",
  "outputs": {
    "message": "hello from LOOM project workflow"
  },
  "artifacts": []
}
JSON
`

const workflowContractTemplate = `kind: loom.workflow
schema_version: workflow.contract.v0.3.1

workflow:
  id: example_workflow
  name: Example Workflow
  description: Minimal scaffolded executable workflow package.
  status: active
  version: 0.1.0

implementation:
  kind: workflow

entrypoint:
  command:
    - ./run.sh

runtime:
  shell: bash

execution:
  timeout_seconds: 60
  network: false
  filesystem:
    mode: read_only

expose:
  enabled: true
  provider: project
  endpoint: example_workflow
  display_name: Example Workflow
  description: Minimal scaffolded workflow capability.

capability:
  class_namespace: project.workflow
  class_name: example_workflow
  form: job
  risk_level: medium
  execution_authorization_level: 2
  requires_approval: false
  side_effects: []
  input_schema:
    type: object
  output_schema:
    type: object

credentials:
  required: []

inputs:
  schema:
    type: object
outputs:
  schema:
    type: object

artifacts: []
usage_documents:
  - path: README.md
    target: endpoint

steps: []
metadata:
  scaffolded_by: loom
`

const connectorsReadmeTemplate = `# Historical connectors

These declarations record earlier LOOM integration intent. Run the program
with its own CLI or contact the service through its own client. Project
registration preserves the declaration without publishing a runtime.
`

const connectorsAgentsTemplate = `# Historical connector guidance

Keep the original declarations and documentation for inspection. Run and test
the program directly. Use the service's own credential and access controls.
`

const connectorAgentsTemplate = `# Connector package

Use the package's native entrypoint to test the integration. Historical LOOM
connector declarations are available for inspection.
`

const schedulesReadmeTemplate = `# Historical schedules

This folder preserves definitions from the retired LOOM scheduler. Use the
service that runs the work to configure timing. Use the LOOM schedule inspect
and fires commands to read retained schedule history.
`

const schedulesAgentsTemplate = `# Historical schedule records

Keep older definitions and operation evidence readable. Configure new or changed
timing through the owning service. Check the owner and pending work before
replacing any previously configured trigger.
`

const scheduleContractTemplate = `kind: loom.schedule
schema_version: schedule.contract.v0.3

schedule:
  key: example_schedule
  display_name: Example Schedule
  description: Draft scaffolded schedule.
  status: draft

target:
  capability: {{.ExampleCapability}}
  input_file: input.example.json
  run_as: owner

timing:
  kind: interval
  expression: 24h
  timezone: UTC

misfire:
  policy: mark_missed
  lateness_window_seconds: 0

concurrency:
  policy: allow_parallel

approval:
  policy: none

timeout:
  seconds: 60

retry:
  max_attempts: 1
`

const directEventsReadmeTemplate = `# Historical direct events

These declarations document earlier event inputs and mappings. The receiving
service owns current event delivery, authentication and retries.
`

const directEventsAgentsTemplate = `# Historical event guidance

Test the current receiver with a disposable payload. Keep secrets outside the
project source and preserve earlier mappings and receipts for inspection.
`

const directEventContractTemplate = `kind: loom.direct_event
schema_version: direct_event.contract.v0.3

event:
  key: example_event
  display_name: Example Event
  description: Draft scaffolded direct event.
  status: draft

integration:
  key: example_integration
  display_name: Example Integration
  description: Scaffolded direct-event integration.
  main_auth_level: 3

endpoint:
  slug: example_event
  display_name: Example Event
  event_type: example.received
  status: draft

target:
  capability: {{.ExampleCapability}}

auth:
  profiles:
    - name: private_network
      kind: private_network
      create_if_missing: true

mapping:
  fields:
    message:
      source: body
      expr: $.message
  required:
    - message

idempotency:
  strategy: payload_path
  path: $.id

response:
  mode: accepted

storage:
  payload_limit_bytes: 1048576
  store_raw_body: true

examples:
  payload: examples/payload.json
  expected_mapped_input: examples/expected_mapped_input.json
`

const modulesReadmeTemplate = `# Modules

This folder holds native module packages owned or tracked by the project.
Run a module through its owning application.

Each package contains a ` + "`module.json`" + ` manifest and a
` + "`loom.module_project.yaml`" + ` wrapper. The manifest describes the version,
requirements, storage, object types, and backup hooks. The wrapper describes
ownership, registration, installation intent, and backup validation.

Run these commands from the project root.

` + "```sh" + `
loom project validate .
loom project plan .
loom project register .
loom project activate {{.Slug}} --facet modules --project-root .
loom modules list --project {{.Slug}}
` + "```" + `

Module activation records the package and associates its version with the
project. Install and enable are explicit operator actions.

Keep module IDs stable. Provide backup hooks or an explicit backup plan for
stateful storage. Keep credentials outside module packages.
`

const modulesAgentsTemplate = `# Module Agents

Use the application's native development and smoke tests first. For a module
owned by this project, keep the manifest and wrapper at the package root.

- Set ` + "`module.manifest: module.json`" + ` and record whether registration is enabled.
- Keep ` + "`install.plan: explicit_only`" + ` and provide backup hooks for stateful
  storage when the project wrapper requires them.
- Use ` + "`loom project validate .`" + ` and ` + "`loom project plan .`" + ` before
  registering a changed package.
- Inspect a registered package with ` + "`loom module inspect <module-ref>`" + `.
  Use ` + "`loom module health <installation-ref>`" + ` for installation status.
`

const reposReadmeTemplate = `# Repositories

Use this folder for project-associated code and repository references.

The ` + "`repos/`" + ` facet lets a LOOM project keep code context near the project that
owns or uses it. This does not automatically make repository contents synced,
indexed, or callable. Runtime behavior belongs in ` + "`scripts/`" + `, ` + "`connectors/`" + `, or
` + "`modules/`" + `.

## What Belongs Here

- small project-owned code folders
- README files describing external repositories tied to the project
- source examples that should be backed up with the project
- implementation notes explaining how a repo relates to this project
- metadata about external checkouts that live outside the project tree

Large standalone repositories can stay outside this folder. In that case, keep
a short reference here describing where the repo lives and why it belongs to the
project.

## Repos Contract

` + "`.loom/contracts/repos.yaml`" + ` separates watched-root policy from explicit
repository membership. ` + "`watch_roots`" + ` controls sync, backup, and index behavior;
` + "`members`" + ` lists only repositories deliberately added with stable ` + "`repo_...`" + `
identities and descriptive ` + "`primary`" + `, ` + "`component`" + `, or ` + "`reference`" + ` roles.

In this template, repo roots are backup-first:

` + "```text" + `
sync: false
backup: true
index: false
` + "```" + `

That means repo material is meant to be preserved as raw project material rather
than turned into searchable markdown/object content by default.

## Relationship To Capabilities

If a repo contains executable behavior that should be callable through LOOM, do
not expose it from ` + "`repos/`" + ` directly.

Use:

- ` + "`scripts/`" + ` for project-owned executable capabilities
- ` + "`connectors/`" + ` for provider namespaces wrapping systems or APIs
- ` + "`modules/`" + ` for deeper LOOM expansion packages

## Lifecycle

From the project root:

` + "```sh" + `
loom project validate .
loom project watch-plan .
loom project register .
loom project apply-watch-policy {{.Slug}} --project-root .
loom project backup-status {{.Slug}}
` + "```" + `

Validation and registration do not start file watching. The owner node applies
watched-root desired state only after the explicit apply step.

## Safety Rules

- Do not store secrets, tokens, private keys, or ` + "`.env`" + ` files here.
- Avoid backing up large dependency folders such as ` + "`node_modules/`" + `, ` + "`.venv/`" + `,
  ` + "`vendor/`" + `, ` + "`dist/`" + `, or ` + "`build/`" + `.
- Keep repo paths project-relative.
- Update ` + "`.loom/contracts/repos.yaml`" + ` when watched-root policy or explicit
  membership changes.
- Never infer members from folders, ` + "`.git`" + ` directories, or worktrees.
- Do not assume repo contents are searchable unless sync/index policy says so.
`

const reposAgentsTemplate = `# Repositories Agents

This folder is for project-related code and repository material.

LOOM projects can collect notes, scripts, automations, and code under one
project identity. The ` + "`" + `repos/` + "`" + ` facet is where project-owned or project-linked
code repositories are represented inside the project tree.

The important boundary is this: ` + "`" + `repos/` + "`" + ` records code as project material, but
it is not where callable LOOM behavior is declared. If a repo contains something
that should become callable, expose it through ` + "`" + `scripts/` + "`" + `, ` + "`" + `connectors/` + "`" + `, or
` + "`" + `modules/` + "`" + ` and leave ` + "`" + `repos/` + "`" + ` as the source-code/context layer.

## What Belongs Here

Use this folder for:

- small project-owned code repositories
- lightweight source folders that belong to this project
- README files describing external repositories tied to the project
- project-local scripts or source examples that should be backed up with the
  project
- metadata or notes that explain how an external repo relates to the project
- implementation docs that help future agents understand the project codebase

Large standalone repositories can live outside this folder if the user wants to
keep normal development checkouts separate. In that case, use notes or repo
metadata here to document the relationship.

## What Does Not Belong Here

Do not use this folder for:

- secrets, tokens, private keys, OAuth refresh tokens, or ` + "`" + `.env` + "`" + ` files
- large generated dependency trees such as ` + "`" + `node_modules/` + "`" + `, ` + "`" + `.venv/` + "`" + `, ` + "`" + `vendor/` + "`" + `,
  ` + "`" + `dist/` + "`" + `, ` + "`" + `build/` + "`" + `, target directories, or caches
- one-off runtime outputs that should be regenerated
- capability contracts, connector contracts, module manifests, or automation
  contracts that belong in their dedicated facets

## Repos Contract

` + "`" + `.loom/contracts/repos.yaml` + "`" + ` declares watched-root policy and explicit
repository membership for the project.

The repo contract and project policies compile into watched-root desired state.
That lets LOOM back up repo-related files, optionally sync selected project
documentation, and keep project/code relationships visible in the backend.

In ` + "`" + `repos.contract.v0.4` + "`" + `, ` + "`" + `watch_roots` + "`" + ` retain the existing policy meaning and
` + "`" + `members` + "`" + ` are explicit identities. A watched root never implies that a folder,
Git checkout, or worktree is a member. If a repo contains markdown that should
be indexed or synced, make that intent explicit in policy instead of assuming
every file under ` + "`" + `repos/` + "`" + ` is searchable.

Validation and registration do not start file watching. The usual lifecycle is:

` + "`" + `` + "`" + `` + "`" + `sh
loom project validate .
loom project watch-plan .
loom project register .
loom project apply-watch-policy {{.Slug}} --project-root .
loom project backup-status {{.Slug}}
` + "`" + `` + "`" + `` + "`" + `

The owner node-agent applies local filesystem watchers after main records the
desired policy.

## Agent Workflow

When adding or changing repo material:

1. Decide whether the repo should live inside this project or be referenced as an
   external checkout.
2. Put human/agent context near the repo root: what it is, why it belongs to the
   project, how to test it, and how it relates to LOOM.
3. Update ` + "`" + `.loom/contracts/repos.yaml` + "`" + ` if watched-root policy or the explicit
   member set changes. Never discover membership from folders or Git metadata.
4. If the repo contains callable behavior, add the callable contract in the
   correct facet instead of relying on free-form docs.
5. Run project validation and inspect the watch plan before applying policy.

## Editing Rules

- Keep repository material project-relative.
- Do not store secret values, tokens, private keys, ` + "`" + `.env` + "`" + ` files, or generated
  credentials.
- Avoid committing huge dependency folders, build artifacts, caches, or binary
  outputs unless the user explicitly wants them backed up.
- Keep repo descriptions explicit enough that another agent can understand why
  this repo belongs to the project.
- If a repo exposes scripts or capabilities, declare those through ` + "`" + `scripts/` + "`" + `,
  ` + "`" + `connectors/` + "`" + `, or ` + "`" + `modules/` + "`" + `; do not hide runtime behavior in repo notes.
- Preserve stable folder names when other contracts refer to them.
- Run ` + "`" + `loom project validate .` + "`" + ` from the project root after edits.

## Common Mistakes

- Do not assume everything in ` + "`" + `repos/` + "`" + ` is synced. Sync and backup behavior comes
  from the repo contract and policy files.
- Do not move external working repos into this folder without considering size,
  backup cost, and user workflow.
- Do not use ` + "`" + `repos/` + "`" + ` as a secret store.
- Do not create backend object IDs or watched-root IDs by hand.
- Do not rename a repo root without updating ` + "`" + `loom.repos.yaml` + "`" + ` and checking the
  generated watch plan.
`

const datasetsReadmeTemplate = `# Datasets

Use this folder for project datasets, dataset samples, fixtures, and references.

In v0.3, ` + "`datasets/`" + ` is an organizational facet. It does not have a dedicated
dataset contract yet, and files placed here are not automatically synced,
indexed, backed up, or exposed as capabilities.

## What Belongs Here

- small sample datasets
- test fixtures
- input/output corpora for scripts or connectors
- schema notes and data dictionaries
- README files describing external datasets
- references to remote object stores, APIs, databases, or files

For large datasets, prefer a small representative sample plus instructions for
where the authoritative source lives.

## Recommended Shape

` + "```text" + `
datasets/<dataset_key>/
  README.md
  schema.md
  samples/
  fixtures/
` + "```" + `

Each dataset README should explain what the dataset represents, where the
authoritative source lives, expected format/schema, privacy concerns, and which
scripts, tests, or docs use it.

## Relationship To Sync And Backup

Putting files under ` + "`datasets/`" + ` does not automatically make them background
managed. If a dataset should be backed up, synced, or indexed, declare that in
project policy and inspect the watch plan.

Useful commands:

` + "```sh" + `
loom project validate .
loom project watch-plan .
loom project backup-status {{.Slug}}
` + "```" + `

## Safety Rules

- Do not store secrets or credential exports.
- Do not copy large external datasets into the project without user approval.
- Do not store private personal data without explicit policy.
- Do not rely on implicit sync or backup behavior.
- Keep samples small, representative, and documented.
`

const datasetsAgentsTemplate = `# Datasets Agents

This folder contains project datasets and dataset references.

Datasets are project context, not runtime wiring by themselves. A dataset can be
a small local fixture, a sample input/output corpus, a reference to an external
data source, or documentation about data that the project uses. In the current
v0.3 template, this facet is intentionally lightweight: there is no dedicated
dataset contract like ` + "`" + `loom.dataset.yaml` + "`" + ` yet.

## Dataset Mental Model

The flow is:

` + "`" + `` + "`" + `` + "`" + `text
dataset files or references -> project context -> validation/backup/sync policy as declared elsewhere
` + "`" + `` + "`" + `` + "`" + `

Putting a file under ` + "`" + `datasets/` + "`" + ` does not automatically make it indexed,
synced, backed up, or exposed as a capability. Those behaviors come from project
policies, watched-root plans, scripts, connectors, or modules.

## What Belongs Here

Use this folder for:

- small sample datasets used by tests or examples
- input/output fixtures for project development
- README files describing external datasets
- data dictionaries and schema notes
- local synthetic data that is safe to store in the project
- references to database tables, object stores, APIs, or remote files

Large datasets can be referenced instead of copied into the project. Prefer a
small representative sample plus clear retrieval instructions when the full
dataset is large, private, generated, or expensive to duplicate.

## What Does Not Belong Here

Do not store:

- secret values, API tokens, passwords, private keys, or credential dumps
- private personal data unless the user explicitly says it belongs here
- large generated outputs that should be regenerated
- database snapshots without a clear backup/security policy
- files that should be treated as notes or documentation instead

If a dataset contains sensitive material, document the reference and required
credential name without storing the sensitive payload in the project tree.

## Organization Rules

Prefer this shape:

` + "`" + `` + "`" + `` + "`" + `text
datasets/<dataset_key>/
  README.md
  schema.md
  samples/
  fixtures/
` + "`" + `` + "`" + `` + "`" + `

Each dataset README should explain:

- what the dataset represents
- whether the data is real, synthetic, sample, or external
- where the authoritative source lives
- how scripts/tests use it
- expected format and schema
- size expectations
- privacy or retention concerns

Use stable dataset keys. Scripts, tests, docs, and future dataset contracts may
refer to these paths.

## Relationship To Sync, Backup, And Indexing

Datasets are not automatically watched just because the facet is enabled. If a
dataset should be backed up, synced, or indexed, express that in the project
policy/watch configuration rather than assuming it from folder placement.

As a rule:

- sample fixtures can usually be kept in git/project source
- large raw datasets should usually be referenced externally
- generated datasets should usually be excluded or regenerated by scripts
- markdown data dictionaries may belong in ` + "`" + `docs/` + "`" + ` or ` + "`" + `notes/` + "`" + ` if they should be
  searchable knowledge

## Agent Workflow

When adding a dataset:

1. Decide whether to store data, store only a sample, or store a reference.
2. Create ` + "`" + `datasets/<dataset_key>/` + "`" + `.
3. Add a README with source, schema, usage, privacy, and size notes.
4. Put small fixtures or samples under clear subfolders.
5. Update scripts/tests/docs that depend on the dataset path.
6. Update sync/backup/watch policy only if the dataset needs background
   handling.
7. Run ` + "`" + `loom project validate .` + "`" + ` from the project root.

## Common Mistakes

- Do not assume ` + "`" + `datasets/` + "`" + ` has a dedicated runtime contract in v0.3.
- Do not store secrets or credential exports.
- Do not copy huge external datasets into the project without user approval.
- Do not put user-private data here without explicit policy.
- Do not rely on implicit sync or backup behavior.
- Do not leave dataset files unexplained; future agents need source, schema, and
  usage context.
`

const docsReadmeTemplate = `# Documentation

Use this folder for operational documentation that helps humans and agents build,
run, extend, and troubleshoot the project.

Docs are different from notes:

- ` + "`notes/`" + ` is durable project knowledge that may be synced and indexed.
- ` + "`docs/`" + ` is practical documentation for operating and extending the project.

## Start Here

Read [contracts.md](contracts.md) before changing YAML or JSON contracts. It
explains the main contract files, stable names, capability URLs, activation
order, and safety rules.

## What Belongs Here

- contract authoring guides
- architecture notes
- setup and development instructions
- operational runbooks
- troubleshooting guides
- connector or automation walkthroughs
- decision records

Facet-local docs can stay near the facet they describe. For example, a connector
README belongs inside ` + "`connectors/<connector>/`" + `, while broad project operating
docs belong here.

## Suggested Shape

` + "```text" + `
docs/
  contracts.md
  architecture.md
  operations.md
  development.md
  troubleshooting.md
  decisions/
    0001-example.md
` + "```" + `

Only add files when they reduce ambiguity. Small projects do not need the whole
shape.

## Documentation Rules

- Keep commands executable and project-relative.
- Include full capability URLs when documenting capabilities.
- Include target capability URLs when documenting schedules or direct events.
- Document credential reference names only, never secret values.
- Update docs when contract names, provider keys, endpoints, or lifecycle steps
  change.
- Run ` + "`loom project validate .`" + ` if examples or contract references changed.
`

const docsAgentsTemplate = `# Documentation Agents

This folder contains project documentation for humans and agents.

Docs are different from notes. ` + "`" + `notes/` + "`" + ` is durable project knowledge that may be
synced, indexed, and queried as part of the user's knowledge base. ` + "`" + `docs/` + "`" + ` is
operational documentation for building, running, extending, testing, and
understanding this project.

## Documentation Mental Model

The flow is:

` + "`" + `` + "`" + `` + "`" + `text
project behavior -> docs -> future humans/agents can safely operate it
` + "`" + `` + "`" + `` + "`" + `

Documentation does not create backend runtime state by itself. It supports the
contracts that do: scripts, connectors, schedules, direct events, modules, and
policies.

## What Belongs Here

Use this folder for:

- architecture notes for this project
- setup and development instructions
- operational runbooks
- connector or automation walkthroughs
- troubleshooting guides
- decision records that explain why a contract is shaped a certain way
- user-facing instructions that should not be mixed into executable packages

Facet-local docs can stay near the facet they describe. For example, a connector
README belongs inside ` + "`" + `connectors/<connector>/` + "`" + `, while broad project operating
docs belong here.

## Documentation Rules

- Keep files project-relative.
- Use stable filenames and headings so other agents can link to them.
- Prefer short examples that match real contract files in the project.
- When documenting a capability, include its full URL.
- When documenting a schedule or direct event, include the one target capability
  it calls.
- When documenting credentials, include reference names only, never secret
  values.
- Update docs in the same change as contract or behavior changes.
- Run ` + "`" + `loom project validate .` + "`" + ` from the project root after edits.

## Recommended Shape

Use this shape when the project grows:

` + "`" + `` + "`" + `` + "`" + `text
docs/
  architecture.md
  operations.md
  development.md
  troubleshooting.md
  decisions/
    0001-example.md
` + "`" + `` + "`" + `` + "`" + `

Small projects do not need all of these files. Add structure when it removes
ambiguity for the next human or agent.

## Agent Workflow

When adding documentation:

1. Decide whether the information belongs in ` + "`" + `docs/` + "`" + `, ` + "`" + `notes/` + "`" + `, or a facet-local
   README.
2. Link to the source contract or capability URL being explained.
3. Keep instructions executable and specific.
4. Do not copy secret values, machine-local absolute paths, or private tokens.
5. Validate the project if contract examples or paths changed.

## Common Mistakes

- Do not let docs become the only place where runtime behavior is declared.
- Do not document a capability URL that does not exist in the contracts.
- Do not put durable research knowledge here if it should be synced/indexed as
  ` + "`" + `notes/` + "`" + `.
- Do not store credentials or copied private payloads.
- Do not leave stale activation instructions after contract names change.
`

const contractsDocTemplate = `# LOOM Contract Authoring Guide

This project is controlled by contract files. A contract is a structured file
that tells LOOM what the project declares. Contracts are validated locally,
registered into the backend, and activated only when a supported runtime surface
should exist.

## Core Lifecycle

` + "```text" + `
edit contracts -> validate -> plan -> register -> activate/apply specific facets
` + "```" + `

Run these from the project root:

` + "```sh" + `
loom project validate .
loom project plan .
loom project register .
` + "```" + `

Run scripts and integrations through their native entrypoints.

Watched-root policy is also explicit:

` + "```sh" + `
loom project watch-plan .
loom project apply-watch-policy {{.Slug}} --project-root .
` + "```" + `

## Stable Names

Treat these fields as public interfaces:

- ` + "`project.slug`" + `
- ` + "`project.owner_node`" + `
- script ` + "`id`" + `
- script exposure ` + "`expose.endpoint`" + `
- connector ` + "`provider.key`" + `
- connector capability ` + "`endpoint`" + `
- schedule ` + "`schedule.key`" + `
- direct-event ` + "`event.key`" + `, ` + "`integration.key`" + `, and ` + "`endpoint.slug`" + `
- module ` + "`module.id`" + `
- watched-root keys in policy and facet contracts

Keep historical addresses and declaration keys stable so older receipts can be
traced to their source.

## Native execution

Run project programs directly and use each service through its own client.
Historical capability addresses remain in the project declarations.

## Main Contract Files

- ` + "`loom.project.yaml`" + `: root project identity, enabled facets, policy refs, portal metadata
- ` + "`scripts/<script>/loom.script.yaml`" + `: how to run a script package
- ` + "`scripts/<script>/loom.exposure.yaml`" + `: historical script address
- ` + "`connectors/<connector>/loom.connector.yaml`" + `: historical provider and endpoint declarations
- ` + "`schedules/<schedule>/loom.schedule.yaml`" + `: historical schedule declaration
- ` + "`direct_events/<event>/loom.direct_event.yaml`" + `: historical event mapping
- ` + "`workflows/<workflow>/loom.workflow.yaml`" + `: historical workflow declaration and entrypoint
- ` + "`modules/<module>/module.json`" + `: module package manifest
- ` + "`modules/<module>/loom.module_project.yaml`" + `: module registration and installation intent
- ` + "`policies/*.yaml`" + `: sync, backup, worker, and credential policy

Configure timers and event delivery in the service that runs the work.

## Secret Rule

Do not put secret values anywhere in this project. Store only credential
reference names, auth profile names, setup instructions, and fake placeholders.

## Final Checklist

Before finishing any contract change:

` + "```sh" + `
loom project validate .
loom project plan .
` + "```" + `

Then check:

- Did I keep stable names stable?
- Did I update every dependent capability URL?
- Did I avoid storing secret values?
- Did I add or update examples?
- Did I activate dependencies before automations?
- Did I update README or AGENTS guidance if behavior changed?
`

const secretsReadmeTemplate = `# Secret References

This folder is for documenting secret requirements and credential references.

Do not store secret values in this project. LOOM project files may name a
credential, describe what it is used for, and explain how to create it outside
the project tree. The actual secret value must live in LOOM credentials or an
external secret store.

## Allowed Here

- credential reference names
- auth profile names
- setup instructions
- rotation and revocation notes
- fake placeholder examples
- mappings from connectors/events/scripts to required credentials

## Never Store Here

- API keys
- OAuth client secrets or refresh tokens
- passwords
- private keys
- webhook signing secrets
- session cookies
- database URLs with embedded credentials
- copied ` + "`.env`" + ` files
- real sensitive payloads

## Credential Policy

The project credential policy lives at:

` + "```text" + `
policies/credentials.yaml
` + "```" + `

It should keep:

` + "```yaml" + `
inline_secrets_allowed: false
` + "```" + `

If a connector or direct event needs a token, create or reference a LOOM
credential/auth profile outside this project and document only the reference
name here.

## Suggested Documentation Shape

` + "```text" + `
secrets/
  README.md
  required_credentials.md
` + "```" + `

A credential note should include reference name, purpose, permissions, used-by
list, rotation expectations, and setup steps that do not reveal the value.

## Safety Check

Before finishing changes that touch credentials, run a search and inspect
matches manually:

` + "```sh" + `
rg -n "token|secret|password|api[_-]?key|private[_-]?key|BEGIN " .
` + "```" + `

Documentation may contain these words, but it must not contain real values.
`

const secretsAgentsTemplate = `# Secret References Agents

This folder is for secret references and secret-handling documentation only.

Do not store secret values in this project tree. LOOM project files can describe
that a credential is needed, what it is used for, and which LOOM credential or
auth profile should provide it, but the actual value must live outside the
project source files.

## Secret Reference Mental Model

The flow is:

` + "`" + `` + "`" + `` + "`" + `text
credential need -> reference name in project files -> actual secret stored in LOOM credentials or external secret store
` + "`" + `` + "`" + `` + "`" + `

Contracts in ` + "`" + `scripts/` + "`" + `, ` + "`" + `connectors/` + "`" + `, ` + "`" + `direct_events/` + "`" + `, and ` + "`" + `policies/` + "`" + ` should
refer to credentials by name or existing reference. They should not contain the
credential value.

## What Belongs Here

Use this folder for:

- README files explaining required credentials
- lists of credential reference names
- setup instructions for creating credentials outside the project tree
- notes about which capabilities, connectors, or events use each credential
- rotation and revocation procedures

## What Must Never Be Stored Here

Never store:

- API keys
- OAuth client secrets or refresh tokens
- passwords
- private keys
- webhook signing secrets
- session cookies
- database URLs with credentials
- copied ` + "`" + `.env` + "`" + ` files
- production payloads containing sensitive data

If you need an example, use fake placeholder values that are obviously invalid,
such as ` + "`" + `example.invalid` + "`" + ` or ` + "`" + `REPLACE_WITH_CREDENTIAL_REFERENCE` + "`" + `.

## Relationship To Policy

` + "`" + `policies/credentials.yaml` + "`" + ` is the project-level credential policy. In this
template it sets:

` + "`" + `` + "`" + `` + "`" + `text
inline_secrets_allowed: false
` + "`" + `` + "`" + `` + "`" + `

Keep that rule. If a connector or direct event needs a token, create or reference
a LOOM credential/auth profile outside project files and document the reference
name here.

## Agent Workflow

When adding a credential requirement:

1. Identify which script, connector, module, schedule, or direct event needs it.
2. Choose a stable credential reference name.
3. Document the purpose, required permissions, and rotation expectations.
4. Update the relevant contract to use the reference, not the value.
5. Confirm no secret values were added with ` + "`" + `rg` + "`" + ` before finishing.
6. Run ` + "`" + `loom project validate .` + "`" + ` from the project root.

Useful local check:

` + "`" + `` + "`" + `` + "`" + `sh
rg -n "token|secret|password|api[_-]?key|private[_-]?key|BEGIN " .
` + "`" + `` + "`" + `` + "`" + `

Review matches manually. Some matches are expected in documentation, but no real
values should be present.

## Common Mistakes

- Do not create ` + "`" + `.env` + "`" + ` files in this folder.
- Do not paste temporary tokens "just for testing".
- Do not put webhook shared secrets into direct-event YAML.
- Do not put provider API keys into connector examples.
- Do not confuse a credential reference with the credential value.
- Do not weaken ` + "`" + `inline_secrets_allowed: false` + "`" + `.
`

const reposContractTemplate = `kind: loom.repos
schema_version: repos.contract.v0.4

repos:
  status: draft
  defaults:
    sync: false
    backup: {{if .HasBackupPolicy}}true{{else}}false{{end}}
    index: false
    include:
      - "**/*"
    exclude: []
  watch_roots:
    - key: repos
      path: .
      display_name: Project Repositories
{{if .RepositoryMembers}}  members:
{{range .RepositoryMembers}}
    - id: {{.ID}}
      key: {{.Key}}
      path: {{.Path}}
      role: {{.Role}}
{{if .StateRoot}}
      state_root: {{.StateRoot}}
{{end}}
{{end}}{{else}}  members: []
{{end}}
`

const policiesReadmeTemplate = `# Policies

Policies describe how LOOM should treat this project in the background.

They are declarative. Editing a policy file does not start a watcher, sync job,
backup job, worker, or credential flow by itself. LOOM validates policy files,
derives desired state, registers that desired state, and applies it only through
explicit lifecycle commands.

## Files

- ` + "`sync.yaml`" + `: which project files should become synced/indexed object content.
- ` + "`backup.yaml`" + `: which project files should be preserved as raw project
  material.
- ` + "`workers.yaml`" + `: whether this project wants background workers.
- ` + "`credentials.yaml`" + `: credential-reference rules.

## Sync Versus Backup

Sync is for curated knowledge that should become searchable/queryable object
content. In this template, the notes watched root scans broadly so attachments
can be backed up, while LOOM narrows sync/index output to markdown/text files:

` + "```text" + `
notes/**
` + "```" + `

Backup is for preserving project files. In this template, backup covers the
project root with explicit includes and excludes.

Do not broaden sync or backup casually. Full repositories, generated folders,
binary datasets, dependency trees, and secret folders can be expensive or unsafe
to track.

## Watched-Root Lifecycle

Inspect derived watched-root intent:

` + "```sh" + `
loom project watch-plan .
` + "```" + `

Register the project:

` + "```sh" + `
loom project register .
` + "```" + `

Ask the owner node to apply watched-root desired state:

` + "```sh" + `
loom project apply-watch-policy {{.Slug}} --project-root .
` + "```" + `

Then inspect status:

` + "```sh" + `
loom project sync-status {{.Slug}}
loom project backup-status {{.Slug}}
` + "```" + `

## Credential Policy

` + "`credentials.yaml`" + ` should keep:

` + "```yaml" + `
inline_secrets_allowed: false
` + "```" + `

Store credential reference names only. Do not put tokens, passwords, webhook
secrets, private keys, database URLs with credentials, or copied ` + "`.env`" + ` files in
the project tree.

## Worker Policy

` + "`workers.yaml`" + ` declares intent, not a running process. Keep workers disabled
until the project has a clear background task and the owner node should run it.

## Safety Rules

- Keep policies conservative by default.
- Prefer explicit includes and excludes over broad whole-tree rules.
- Never include ` + "`secrets/`" + ` in backup or sync.
- Do not assume validation or registration starts watchers.
- Review ` + "`loom project watch-plan .`" + ` before applying policy.
`

const policiesAgentsTemplate = `# Policy Agents

This folder contains project-level policy contracts.

Policies describe how LOOM should treat the project in the background: sync,
backup, worker behavior, and credential references. Policy files are
declarative. They do not start workers, watchers, sync jobs, or backups just
because they exist.

## Policy Mental Model

The flow is:

` + "`" + `` + "`" + `` + "`" + `text
policy files -> validation/plan -> registered desired state -> explicit owner-node application -> workers/watchers act
` + "`" + `` + "`" + `` + "`" + `

The project folder is source of truth. The backend and node-agent derive desired
state from the contracts after explicit lifecycle commands.

## Policy Files

This template uses:

- ` + "`" + `sync.yaml` + "`" + `: which project files should become synced/indexed object content
- ` + "`" + `backup.yaml` + "`" + `: which project files should be backed up as raw project material
- ` + "`" + `workers.yaml` + "`" + `: project worker policy intent
- ` + "`" + `credentials.yaml` + "`" + `: credential reference policy

Each file should keep its ` + "`" + `kind` + "`" + ` and ` + "`" + `schema_version` + "`" + ` stable unless the LOOM
contract schema changes.

## Sync Policy

Sync policy is for files that should become structured/searchable project
knowledge. In this template, the watched root scans the whole notes folder so
attachments can be backed up, while LOOM narrows sync/index output to
markdown/text files:

` + "`" + `` + "`" + `` + "`" + `text
notes/**
` + "`" + `` + "`" + `` + "`" + `

Do not broaden sync casually. Syncing large trees, generated files, secrets,
binary files, or full repositories can make object search noisy and expensive.

Use sync for curated knowledge. Use backup for preserving raw project files.

## Backup Policy

Backup policy is for preserving project material. In this template, backup is
incremental raw backup for the project root with explicit includes and excludes.

Keep exclusions for:

- secrets
- dependency trees
- virtual environments
- git internals
- generated caches
- platform noise such as ` + "`" + `.DS_Store` + "`" + `

When adding a new facet or large folder, decide deliberately whether it belongs
in backup, sync, both, or neither.

## Worker Policy

Worker policy declares background-process intent. It should not imply that a
worker is already running.

In this template, workers are disabled by default:

` + "`" + `` + "`" + `` + "`" + `text
workers.enabled: false
` + "`" + `` + "`" + `` + "`" + `

Turn workers on only when the project has a clear background task and the owner
node is ready to run it. Activation/application remains an explicit lifecycle
step.

## Credential Policy

Credential policy should remain reference-only:

` + "`" + `` + "`" + `` + "`" + `text
inline_secrets_allowed: false
` + "`" + `` + "`" + `` + "`" + `

Do not add inline tokens or secret values here. If a connector, direct event, or
module needs a credential, reference a credential or auth profile that is created
outside project source files.

## Lifecycle

From the project root:

` + "`" + `` + "`" + `` + "`" + `sh
loom project validate .
loom project plan .
loom project watch-plan .
loom project register .
loom project apply-watch-policy {{.Slug}} --project-root .
loom project sync-status {{.Slug}}
loom project backup-status {{.Slug}}
` + "`" + `` + "`" + `` + "`" + `

Validation checks local contract shape. ` + "`" + `watch-plan` + "`" + ` shows derived watched-root
intent. Registration records project intent. ` + "`" + `apply-watch-policy` + "`" + ` is the step
that asks the owner node-agent to apply desired watched-root state.

## Agent Workflow

When changing policies:

1. Identify which behavior is changing: sync, backup, workers, or credentials.
2. Keep defaults conservative.
3. Add explicit includes and excludes rather than broad whole-tree rules.
4. Confirm no secret-bearing path is included.
5. Run validation and inspect ` + "`" + `loom project watch-plan .` + "`" + `.
6. Apply watch policy only when the user wants the owner node to adopt it.

## Common Mistakes

- Do not assume ` + "`" + `loom project register .` + "`" + ` starts watchers.
- Do not sync full repositories by default.
- Do not back up secret folders.
- Do not put credential values in ` + "`" + `credentials.yaml` + "`" + `.
- Do not enable workers without a clear owner-node runtime expectation.
- Do not make broad include patterns without matching excludes.
`

const syncPolicyTemplate = `kind: loom.project_sync_policy
schema_version: sync.policy.v0.3

sync:
  enabled: true
  defaults:
    safe_root: project
    mode: markdown
    index: markdown_text
    delete: tombstone
    max_file_bytes: 1048576
    max_text_bytes: 524288
    logical_name_strategy: relative_path
  roots:
    - key: notes
      path: notes
      include:
        - "**/*"
      exclude: []
`

const backupPolicyTemplate = `kind: loom.project_backup_policy
schema_version: backup.policy.v0.3

backup:
  enabled: true
  defaults:
    safe_root: project
    mode: incremental_raw
    max_file_bytes: 1048576
    max_batch_bytes: 1048576
    max_pending_items: 10000
    max_pending_bytes: 1073741824
    include_deletion_markers: true
    on_limit: degrade_and_require_manual_action
  roots:
{{if .HasNotes}}
    - key: notes
      path: notes
      include:
        - "**/*"
      exclude: []
{{end}}
{{if .HasRepos}}
    - key: repos
      path: repos
      include:
        - "**/*"
      exclude: []
{{end}}
    - key: project
      path: .
      include:
        - .loom/project.yaml
        - .loom/contracts/**
        - .loom/agents/**
        - .loom/templates/**
        - .loom/tools/**
        - .loom/.gitignore
        - .loomignore
        - README.md
        - AGENTS.md
        - notes/**
        - scripts/**
        - connectors/**
        - schedules/**
        - direct_events/**
        - modules/**
      exclude: []
`

const workerPolicyTemplate = `kind: loom.worker_policy
schema_version: worker.policy.v0.3

workers:
  enabled: false
  notes: Scaffolded policy only. Registration decides which workers apply.
`

const credentialsPolicyTemplate = `kind: loom.credentials_policy
schema_version: credentials.policy.v0.3

credentials:
  inline_secrets_allowed: false
  references: []
`

const testsReadmeTemplate = `# Tests

Use this folder for project validation and smoke-test helpers.

The default tests should be safe to run in a local project checkout. They should
not require credentials, mutate user data, or depend on external services.

## Default Check

Run:

` + "```sh" + `
./tests/validate_project.sh
` + "```" + `

The helper runs:

` + "```sh" + `
loom project validate <project-root>
loom project plan <project-root>
` + "```" + `

This verifies contract shape and the read-only registration plan.

## Test Layers

Use these layers as the project grows:

1. Contract validation: ` + "`loom project validate .`" + `
2. Registration preview: ` + "`loom project plan .`" + `
3. Watch policy preview: ` + "`loom project watch-plan .`" + `
4. Activation smoke: inspect backend records after activating a facet.
5. Runtime smoke: call low-risk capabilities or preview direct-event mappings.

Keep default tests at layers 1-3 unless the environment is explicitly prepared
for runtime testing.

## Runtime checks

Run scripts directly and use each service's native client for a bounded smoke
check with disposable inputs.

## Safety Rules

- Keep tests deterministic.
- Do not require real credentials in default tests.
- Do not call high-risk capabilities by default.
- Do not fire schedules or ingest direct events with external side effects
  without an explicit manual test path.
- Use project-relative paths.
- Keep shell scripts portable and fail loudly with ` + "`set -euo pipefail`" + `.
`

const testsAgentsTemplate = `# Test Agents

This folder contains project validation and smoke-test helpers.

Tests in this project should prove that the project contracts are coherent and
that exposed runtime surfaces still work after activation. Keep tests small,
portable, and explicit.

## Test Mental Model

The flow is:

` + "`" + `` + "`" + `` + "`" + `text
contract edit -> validate -> plan -> activate supported facet -> smoke-test runtime surface
` + "`" + `` + "`" + `` + "`" + `

Validation and planning are always the first checks. Runtime smoke tests should
come after the relevant facet is activated in a suitable LOOM environment.

## Current Test Surface

This template includes:

` + "`" + `` + "`" + `` + "`" + `text
tests/validate_project.sh
` + "`" + `` + "`" + `` + "`" + `

It runs:

` + "`" + `` + "`" + `` + "`" + `sh
loom project validate <project-root>
loom project plan <project-root>
` + "`" + `` + "`" + `` + "`" + `

That script is intentionally minimal. It should work from the project tree
without requiring credentials, network access, or destructive side effects.

## What Belongs Here

Use this folder for:

- validation scripts
- project plan checks
- smoke scripts for native entrypoints
- fixture comparison scripts
- direct-event mapping preview tests
- read-only checks through the service's own client

Facet-local tests may also live inside the facet package when that keeps
fixtures closer to the contract they verify.

## Test Rules

- Keep tests deterministic.
- Use disposable inputs and read-only service operations in smoke tests.
- Do not require real credentials unless the test is explicitly marked manual.
- Do not mutate user data in default tests.
- Do not assume the main node is clean unless the test says so.
- Keep scripts portable Bash when possible.
- Use project-relative paths.
- Fail loudly on errors with ` + "`" + `set -euo pipefail` + "`" + `.

## Recommended Test Layers

Use these layers as the project grows:

1. Contract validation:
   ` + "`" + `loom project validate .` + "`" + `
2. Read-only plan inspection:
   ` + "`" + `loom project plan .` + "`" + `
3. Watch policy inspection:
   ` + "`" + `loom project watch-plan .` + "`" + `
4. Activation smoke:
   activate the needed facet and inspect resulting backend records.
5. Runtime smoke:
   call safe capabilities, preview direct-event mappings, or fire safe schedules.

Do not put activation or runtime smoke checks into the default script unless the
test environment is expected to have a running LOOM node and the operation is
safe.

## Agent Workflow

When adding a test:

1. Decide whether it is default, optional, or manual.
2. Keep default tests credential-free and side-effect-light.
3. Add clear setup instructions for optional/manual tests.
4. Use real capability URLs from contracts.
5. Store small fixtures under the relevant facet or under ` + "`" + `tests/fixtures/` + "`" + `.
6. Run the default validation script before finishing.

## Common Mistakes

- Do not make default tests depend on private credentials.
- Do not call high-risk capabilities in default smoke tests.
- Do not hard-code machine-specific absolute paths.
- Do not test placeholder workflows as executable workflows.
- Do not fire schedules or ingest direct events that produce external side
  effects without explicit manual opt-in.
`

const validateProjectScriptTemplate = `#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd -- "$SCRIPT_DIR/../.." && pwd)"

loom project validate "$PROJECT_ROOT"
loom project plan "$PROJECT_ROOT"
`

const legacyValidateProjectScriptTemplate = `#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd -- "$SCRIPT_DIR/.." && pwd)"

loom project validate "$PROJECT_ROOT"
loom project plan "$PROJECT_ROOT"
`

const simpleFacetReadmeTemplate = `# {{.Title}}

This folder belongs to the {{.Project}} LOOM project.

It is scaffolded as authored project context. Later slices may add validation,
registration, sync, backup, or portal behavior for this facet.
`

const simpleFacetAgentsTemplate = `# {{.Title}} Agents

- Keep files under ` + "`{{.Folder}}/`" + ` project-relative.
- Do not store secret values.
- Run ` + "`loom project validate .`" + ` from the project root after edits.
`

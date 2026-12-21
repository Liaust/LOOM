---
name: use-loom-1password
description: Find, inject, create or rotate an authorized credential on Main with native op, or hand off a login change. Use existing signed-in tools and explicit OpenBao or Proton bindings as they are.
---

# Use 1Password on Main

Normal signed-in commands need no secret lookup. For new agent secrets use
`op` in your own enrolled runtime. `loom auth whoami --json` must report
`onepassword: [shared]` in permissions. No human sign-in, token export,
account switching, or fallback to another store on denial.

- **LOOM Access**: read only. The operator maintains these logins. Use the
  intended account; do not change its website password, recovery or 2FA.
- **LOOM Managed**: read/write for all enrolled agents. Save new automation
  keys, generated passwords and service logins here only when sharing with
  the whole group is appropriate. Never store personal-only, administrative
  or unauthorized company credentials here.

Permission to read a credential is not permission to act. Preserve Box,
external-action and account rules. Do not mix company and personal accounts.
The CLI is not a browser autofill session.

## Find and use

Use the known reference first. Otherwise identify the vault by name
(case-insensitive) from `op vault list --format=json` and use its ID.
Use non-sensitive titles like `Service - Purpose - Environment`. Search only
metadata, narrowing to your task. Resolve ambiguous matches before use.
Never print an entire item, secret, OTP, environment, session or debug trace.

```bash
set +x
set -euo pipefail
op item list --vault "$vault" --format=json |
  jq -r --arg q "$title" '.[] | select(.title == $q) | [.id,.category] | @tsv'
```

Pass the field by reference to the trusted consumer, not through the model.
For example, with the intended vault and item IDs and a password field:

```bash
SERVICE_PASSWORD="op://$vault/$item/password" op run -- service-client status
```

Use the real consumer and expected variable. Leave masking enabled.
Avoid bare `op read` or `op item get` in a tool transcript. Never put values in
arguments, files, shell history, chat, logs, project records or memory.

## Save and maintain

Check for an existing item first. Only write to the verified Managed vault.
Generate a password without displaying it, even over piped SSH:

```bash
set +x
set -euo pipefail
item=$(op item create --vault "$managed" --category Password --title "$title" \
  --generate-password --format=json </dev/null | jq -er '.id')
```

For an [issued API key](references/issued-keys.md), pipe a JSON item
directly from the trusted producer to `op item create`.
No temporary JSON or literal values. Check the original item before retrying
an uncertain write. Rotate in place with `op item edit` only as authorized;
coordinate the consuming service and verify the outcome without revealing data.

For a new login the operator should own, tag that item `review`. For an
existing Access login, put a non-secret change request in a `review` note in
Managed instead. Do not copy the password or OTP seed. Mention the handoff
in the normal reply. When moving an item, its references may need updating.

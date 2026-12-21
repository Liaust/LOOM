# Credentials

Use signed-in tools normally. For new agent credentials load
`use-loom-1password` and use native `op`. LOOM Access is read-only;
LOOM Managed is shared read/write. Never duplicate a password or OTP seed.
Never put personal-only or administrative credentials in either vault.

Keep the selected profile's OpenBao store for existing bindings. The
creating profile owns an entry by default. From an enrolled profile, use
`loom auth whoami` and `loom secrets status` if the binding is unclear;
`loom secrets list` lists that profile's existing aliases. For new credentials
use the enrolled 1Password profile and its approved vault. Pipe
`loom secrets read <alias>` directly to a trusted consumer for an existing
OpenBao binding. For an explicit
native OpenBao grant use `--from-entity <owner-entity-id>` on the read; never
copy the entry just to share it.

For several values, pipe `loom secrets read --bundle alias-a alias-b` to a
trusted consumer. One login returns all requested values as alias-to-base64
JSON or none. Treat the encoded output as secret.

Preserve existing native logins, approved Proton Pass items and managed
service references. No migration or browser integration is implied. Values
stay in approved stores or protected runtime state, never in arguments,
workspace files, Git, prompts, logs, Notes, Knowledge, Basecamp, handoffs or
agent memory.

Confirm the account, actor, scope and intended effect before using a credential.
Inject values through the supported protected runtime surface without printing
or copying them. Missing access stops that operation; never fall back to another
identity, widen scope or start an OAuth flow silently.

Provider authorization, messaging setup, account enrollment, credential
creation/rotation and grant changes need applicable operator authorization.
Repository scaffolding neither performs these operations nor supplies runtime
credentials. Record only redacted outcomes and approved source pointers.

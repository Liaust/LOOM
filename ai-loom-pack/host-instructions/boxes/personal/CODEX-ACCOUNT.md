# Personal Codex Basecamp Account

Only for ordinary Codex workers in Personal scope. Named agents use their own
trusted account protocol. Company tasks must not load or use this binding.

Use literal `basecamp --profile codex` on every Personal Basecamp command.
Never change the shared default, export `BASECAMP_PROFILE`, use a profile
variable or alias, or fall back to another identity. Before first task access,
after authentication/account changes and before writes if identity may have
changed, run:

```sh
basecamp --profile codex me --agent
```

Require successful structured output with global `identity.id` exactly
`90000001` and exactly one current account, whose `id` is `9000005` (ExampleOwner).
The authenticated email is `codex@example.invalid`. Missing fields, parse errors,
wrong identity/account or authentication failure means stop before task reads
or writes. Do not rebind expected IDs or authenticate as incidental repair.
New ExampleOwner recordings require account-scoped `creator.id` `90000009`, not the
global identity ID. An existing recording's original creator does not identify
the current updater; verify the event actor when exposed.

---
name: agent-browser
description: Browse and test websites in a task-owned Main Chromium CLI session. Use in CLI-only harnesses or as an explicit fallback for a native Hermes browser limitation. Select existing desktop tabs through their native desktop tools.
---

# Main Browser

An independent CLI session starts headless on Main. Chromium renders
JavaScript and images and can take screenshots. The session has its own browser
state. Mac browser handoff uses the existing Mac connector.

In Codex, use the harness's native browser and desktop tools when exposed for
the selected surface. CLI-only harnesses on Main can use `agent-browser` in a
separate owned session. In Hermes, `computer_use` owns the existing Bot Desktop
browser and `browser_exec` owns ordinary browsing outside Bot Desktop. Use this
CLI only as an explicit fallback for a concrete native limitation or a requested
CLI workflow. State the reason for switching.

Keep the requested device and profile. Preserve human takeover, authentication
and site restrictions. A separate CLI session starts with its own tabs and
logins. Attach to a Bot Desktop browser only after Operator explicitly selects
shared debugging mode. Never restart its browser with debug flags or copy its
profile or cookies. Use the existing Mac connector for Operator's Mac tabs.

## CLI Workflow

Choose a distinct session name for the task and use it on every command:

```sh
agent-browser --session research-1 open https://example.com
agent-browser --session research-1 snapshot -i
agent-browser --session research-1 click @e1
agent-browser --session research-1 snapshot -i
agent-browser --session research-1 screenshot /tmp/research-1.png
agent-browser --session research-1 close
```

Use only refs returned by the latest snapshot. Re-snapshot after navigation or
DOM changes. `fill @e1 "text"` replaces an input; `press Enter` submits where
appropriate. `get text @e1`, `get url` and `get title` inspect the current page.
Snapshots provide structure; use screenshots when layout or visual appearance
matters. Save durable task artifacts to the task's approved output directory.

Close your own session when finished; do not close every agent's sessions.
For less common operations, `agent-browser skills get core --full` and command
`--help` provide the installed version's reference. These are reference tools,
not a substitute for this normally installed skill.

## Managed Environment And Accounts

Chromium and the driver are installed through Nix. Do not run npm installation,
`agent-browser install`, or lazy browser downloads to repair them. Report the
exact launch failure rather than disabling Chromium's sandbox or changing host
permissions. No headed desktop or external CDP endpoint is needed for local use.

Use approved CLI/API integrations for Basecamp and GitHub when they fit the
task. Browser installation does not authorize account login, credential access,
profile copying, publishing or other unrelated external effects. When human
authentication is needed, provide the exact URL and explain that this Main
session is separate from the user's Mac browser; do not claim they are shared.

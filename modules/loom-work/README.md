# Machine workspaces in Herdr

The sidebar uses native spaces. Keep one named `~` per machine, created
with its actual home folder. The display name `loom-main` is not a new
terminal prefix: existing `main/…` addresses and all connection IDs stay
valid. Do not copy, rename or join accounts to produce a label.

Closing the last tab ends that native space. The Mac sidebar keeps its
entry dimmed, including its position and color. Select it to start a new
agent or terminal on that machine. Escape leaves it empty. Right-click
an empty space to remove just its sidebar entry. For a named space the
original folder wins; an automatically named one follows its first pane.
No live shell, chat, input or argv is saved for reopening. The new native
space has a new ID. Only the exact returned ID takes over the old slot.

- The tab + and Cmd+Shift+O use one menu. Only installed presets on the
  selected machine are offered. On Main they are grouped into General,
  Hermes and OpenClaw. The native `openclaw` CLI reads the roster from
  Main's Personal gateway. Refresh it in the menu after creating a
  specialist. Number keys or arrows and Return choose a row. Each selection
  opens the native TUI with a fresh session key and an empty input box.
- The pane + starts an agent in a foreground shell. A busy panel gets a
  new tab instead. Check the original shell again before sending, never
  force input. Preserve the existing profile launchers and working roots.
  Split right and down use the same choices, including their shortcuts.
- Independent specialists appear in Agents like any other active terminal.
  Use native OpenClaw for session history. No custom inbox or session store.
- Right-click a working agent and choose **Stop turn**, or select that
  command in the palette for the focused one. This is not Close. Check
  the original Core turn before sending one interrupt. If its result is
  uncertain, inspect the agent before intervening again.
- Usage above Settings and Cmd+Shift+U open one dialog on Codex & Claude.
  Hermes reuses the existing metadata cache and filters. OpenClaw requests
  all agents together through native `sessions.usage` when selected. The
  reader runs on Main and returns aggregates to the Mac. Counts do not
  allocate subscription limits.
  The supplied OpenClaw SVG comes from the installed control UI; see
  [its license](OpenClaw-LICENSE).

## Native OpenClaw specialists

After the Main cutover, ask MINA from her own conversation to give a
research specialist a native goal. Give it the actual source and output
paths, a question, and a stopping condition. MINA can delegate with Herdr
closed.

- The **specialist** owns its method. A new task gets its own conversation.
  Reuse the specialist; do not make a new profile for every task. For
  an ordinary question, just open it from the Main + menu or ask MINA
  for one turn. Refresh the menu after creating a specialist.
- Select the independent agent under **Agents** to see it work. Use
  `/goal` there to check progress. Give it a correction directly, use
  `/goal edit ...` to change the objective, or `/goal pause` and
  `/goal resume` to pause and continue. **Stop turn** interrupts
  the current response only. Do not start a second conversation merely
  because a terminal went idle. Use `/sessions` to return to a conversation.
- Project work uses the specialist's ordinary file and shell access.
  Supply the real path and have it save the result where the project needs
  it. OpenClaw discovers eligible skills through its own configuration.
- While the viewer is open, it receives the native session's progress.
  Closing it leaves the run with OpenClaw. To reopen a known session
  manually, use `openclaw tui --session SESSION_KEY`.

## Native Hermes stops

On the Main account that runs Herdr, install the two files from
`templates/` into `~/.config/herdr-core/templates/` after checking for
name conflicts and verifying the existing profile launchers in
`~/.local/bin`. Check `hc templates`. Direct CLI launches via
`hc run --bg loom-herdr-mina` or `hc run --bg loom-herdr-tyler` opt into
native Ctrl+C for `hc interrupt`. Never pass a folder argument to a template:
extra arguments are initial message text.

Core reads `stop: ctrl+c` only when creating a terminal from a template.
The desktop wraps even new tabs in a login shell. Keep the absolute
profile launcher; the Mac Stop action targets the live Hermes report
directly. The unmodified Core interrupt command still defaults to Escape
for shell-hosted sessions. For manual controls use Ctrl+C for a running
Hermes turn. Raw Escape and other programs' key handling stay unchanged.

## Public integration boundary

This directory contains LOOM's launcher and session helpers, not Herdr
itself or an operator's personal layout. The window chrome, menu placement
and shell bindings depend on the host. There is no patch to install over
a clean copy of Herdr. The examples describe an integrated installation.

Inspect `main.js` for the launcher, `model.js` for matching and command
construction, `saved.js` for space preferences and `usage/` for the optional
usage views. The OpenClaw icon must travel with its notice. For an offline
check of the independent helpers use `node --test modules/loom-work/*.test.mjs`.

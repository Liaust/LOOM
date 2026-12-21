# SSH-launched shells do not inherit the signed-in Mac session's agent.
# Repair only a missing/stale socket; never replace a valid forwarded agent.
if [[ -n "${SSH_CONNECTION:-}" && ( -z "${SSH_AUTH_SOCK:-}" || ! -S "$SSH_AUTH_SOCK" ) ]]; then
  _loom_gui_agent=$(/bin/launchctl print "gui/${UID}" 2>/dev/null |
    /usr/bin/awk '$1 == "SSH_AUTH_SOCK" && $2 == "=>" { print $3; exit }')
  if [[ -n "$_loom_gui_agent" && -S "$_loom_gui_agent" && -O "$_loom_gui_agent" ]]; then
    export SSH_AUTH_SOCK="$_loom_gui_agent"
  fi
  unset _loom_gui_agent
fi

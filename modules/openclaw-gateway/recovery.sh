#!/usr/bin/env bash
# Publish a private native capture for the existing encrypted Borg archive.
set -euo pipefail
umask 077
export LC_ALL=C
die() { printf 'OpenClaw recovery: %s\n' "$1" >&2; exit 1; }

runtime=$1
destination=$2
[[ $(stat -f -c %T "$RUNTIME_DIRECTORY") == tmpfs && $(realpath "$destination") == "$destination" &&
   $(stat -c '%u:%a:%F' "$destination") == "$EUID:700:directory" ]] ||
  die 'missing volatile scratch space or private destination'
[[ -d $OPENCLAW_STATE_DIR && ! -L $OPENCLAW_STATE_DIR &&
   -f $OPENCLAW_CONFIG_PATH && ! -L $OPENCLAW_CONFIG_PATH ]] || die 'gateway state missing'

export TMPDIR="$RUNTIME_DIRECTORY" XDG_CACHE_HOME="$RUNTIME_DIRECTORY/cache"
archive="$RUNTIME_DIRECTORY/backup.tar.gz"
report="$RUNTIME_DIRECTORY/backup.json"
"$runtime/bin/openclaw" backup create \
  --output "$archive" --verify --json > "$report" 2> "$RUNTIME_DIRECTORY/native.log" ||
  die 'native capture or verification failed'
# Require the selected Personal state and config, with all workspaces covered.
jq -e --arg state "$OPENCLAW_STATE_DIR" --arg config "$OPENCLAW_CONFIG_PATH" '
  .verified == true and .dryRun == false and .includeWorkspace == true and
  (.agentRoots | length > 0) and
  ([.assets[] | [.kind, .sourcePath]] | sort) == [["config", $config], ["state", $state]] and
  all(.skipped[] | select(.kind=="workspace" or .kind=="agent"); .reason=="covered")
' "$report" >/dev/null || die 'native archive scope changed'
[[ -s $archive && ! -L $archive ]] || die 'missing native archive'

# The archive includes login state. Only its owner and the privileged Borg
# reader need it. Never replace the last usable capture with a partial copy.
pending=$(mktemp "$destination/.pending.XXXXXXXX")
trap 'rm -f -- "$pending"' EXIT
cat "$archive" > "$pending"
[[ $(stat -c '%u:%a:%h' "$pending") == "$EUID:600:1" ]] || die 'unexpected archive permissions'
sync "$pending"
digest=$(sha256sum < "$pending" | cut -d' ' -f1)
mv -fT -- "$pending" "$destination/latest.tar.gz"
trap - EXIT
printf 'OpenClaw recovery: verified private capture ready; sha256=%s\n' "$digest"

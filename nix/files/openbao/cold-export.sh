# Invoked only by the fixed root commands in loom-openbao.nix.
set -euo pipefail
umask 077
export LC_ALL=C
unset TAR_OPTIONS

root=/srv/loom/application-data
dest=$root/openbao-recovery
state=/var/lib/private/openbao
stage=/srv/loom/.loom-openbao-export
pending=$stage/pending.tar
ready=$stage/state.tar
latest=$dest/latest.tar
max_state_entries=32768
max_state_bytes=$((64 * 1024 * 1024))
max_archive_kib=$((128 * 1024))

fail() { printf '<4>OpenBao cold export: %s\n' "$*" >&2; exit 1; }
absent() { [[ ! -e $1 && ! -L $1 ]]; }
physical() { [[ -d $1 && $(realpath -e -- "$1") == "$1" ]]; }
mount_ready() {
  physical "$root" && [[ $(stat -c '%u:%a' -- "$root") =~ ^0:(700|711|755)$ &&
    $(findmnt -rn -o TARGET,FSTYPE --target "$root") == '/srv/loom ext4' ]]
}
private_dir() {
  if absent "$1"; then mkdir -m 700 -- "$1"; fi
  physical "$1" && [[ $(stat -c '%u:%a' -- "$1") == 0:700 &&
    $(findmnt -rn -o TARGET,FSTYPE --target "$1") == '/srv/loom ext4' ]]
}
private_file() {
  [[ -f $1 && ! -L $1 && $(stat -c '%u:%a:%h' -- "$1") == 0:600:1 ]]
}
vault_ready() {
  curl --disable --fail --silent --max-time 1 --noproxy '*' \
    --unix-socket /run/openbao/openbao.sock http://localhost/v1/sys/seal-status |
    jq -e '.type == "static" and .initialized == true and .sealed == false' >/dev/null
}
check_state_budget() {
  local problem
  # Count apparent bytes and entries in a single walk without logging paths.
  if ! problem=$(find "$state" -xdev -printf '%y %n %s\n' 2>/dev/null |
      awk -v max_entries="$max_state_entries" -v max_bytes="$max_state_bytes" '
        $1 != "d" && ($1 != "f" || $2 != 1) {print "unsafe file type or hard link"; exit 1}
        ++entries > max_entries {print "state exceeds " max_entries " entries"; exit 1}
        (bytes += $3) > max_bytes {print "state exceeds " max_bytes " apparent bytes"; exit 1}
      '); then
    fail "${problem:-could not inspect vault state}; prior point kept"
  fi
}

[[ $EUID == 0 && $# == 1 ]] || fail 'invalid invocation'
case "$1" in
  request)
    mount_ready || fail 'application-data disk unavailable; vault kept running'
    vault_ready || fail 'vault not ready; no restart requested'
    # PID 1 owns both halves of the restart even if the wake exits early.
    exec systemctl --no-ask-password --no-block --job-mode=fail try-restart openbao.service
    ;;
  capture)
    trap 'fail "capture interrupted or timed out; prior point kept"' TERM
    mount_ready && private_dir "$stage" ||
      fail 'unsafe or unavailable staging disk; prior point kept'
    # Neither a partial copy nor a leftover ready copy can complete this attempt.
    for scratch in "$ready" "$pending"; do
      if ! absent "$scratch"; then
        private_file "$scratch" || fail 'unexpected staging file'
        unlink "$scratch"
      fi
    done
    [[ ${SERVICE_RESULT:-} == success && ${EXIT_CODE:-} == exited && ${EXIT_STATUS:-} == 0 ]] ||
      fail 'vault did not exit cleanly; prior point kept'
    physical "$state" && [[ $(realpath -e /var/lib/openbao) == "$state" &&
      -s $state/core/_keyring ]] || fail 'initialized vault state not found'
    findmnt -rn -o TARGET | awk -v prefix="$state/" 'index($0,prefix)==1 {bad=1} END {exit bad}' ||
      fail 'nested vault mount; prior point kept'
    check_state_budget
    # Outside application_data; a killed attempt cannot expose a partial tar.
    trap 'if ! absent "$pending"; then unlink "$pending"; fi' EXIT
    (ulimit -f "$max_archive_kib" && exec tar --format=posix --pax-option=delete=atime,delete=ctime \
      --one-file-system -C /var/lib/private -cf "$pending" -- openbao) >/dev/null 2>&1 ||
      fail 'could not write complete state archive (128 MiB limit); prior point kept'
    private_file "$pending" && [[ -s $pending && $(stat -c %s -- "$pending") -le $((max_archive_kib * 1024)) ]] ||
      fail 'state archive invalid or oversized; prior point kept'
    tar -tf "$pending" >/dev/null 2>&1 && sync -- "$pending" ||
      fail 'state archive validation failed; prior point kept'
    mv --no-copy -T -- "$pending" "$ready" ||
      fail 'state archive could not be staged'
    ;;
  publish)
    if absent "$ready"; then exit 0; fi
    mount_ready && private_dir "$stage" && private_dir "$dest" && private_file "$ready" ||
      fail 'unsafe or unavailable export disk; prior point kept'
    # READY=1 can precede completion of OpenBao's auto-unseal goroutine.
    unsealed=false
    for attempt in {1..8}; do
      if vault_ready; then unsealed=true; break; fi
      sleep 0.25
    done
    "$unsealed" || fail 'vault did not return unsealed; prior point kept'
    absent "$latest" || private_file "$latest" || fail 'unexpected archive already present'
    mv --no-copy -fT -- "$ready" "$latest" ||
      fail 'atomic publication failed; prior point kept'
    printf '%s\n' 'OpenBao cold export: sealed point published.'
    ;;
  *) fail 'invalid invocation' ;;
esac

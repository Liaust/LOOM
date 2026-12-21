#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/../.." && pwd)"

fail() {
  printf 'loom-main update wrapper smoke: %s\n' "$*" >&2
  exit 1
}

assert_contains() {
  local file="$1"
  local value="$2"
  grep -F -- "$value" "$file" >/dev/null || fail "missing expected value: $value"
}

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/loom-main-update-wrapper.XXXXXX")"
# macOS can supply TMPDIR with a trailing slash. Match the wrapper's pwd path.
TMP_DIR="$(cd -- "$TMP_DIR" && pwd)"
trap 'rm -rf "$TMP_DIR"' EXIT

FAKE_BIN="$TMP_DIR/bin"
SSH_LOG="$TMP_DIR/ssh.log"
RSYNC_LOG="$TMP_DIR/rsync.log"
mkdir -p "$FAKE_BIN"

cat >"$FAKE_BIN/ssh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
: "${LOOM_WRAPPER_SMOKE_SSH_LOG:?}"
{
  printf 'ssh'
  printf ' <%s>' "$@"
  printf '\n'
} >>"$LOOM_WRAPPER_SMOKE_SSH_LOG"

if [[ " $* " == *" acceptance-main bash -s "* ]]; then
  # Run the real remote check body; log its commands separately from SSH.
  if [[ $(grep -c '<bash> <-s>' "$LOOM_WRAPPER_SMOKE_SSH_LOG") == 1 ]]; then
    : >"$LOOM_WRAPPER_SMOKE_SSH_LOG.checks"
  fi
  export LOOM_WRAPPER_SMOKE_SSH_LOG="$LOOM_WRAPPER_SMOKE_SSH_LOG.checks"
  if [[ "${LOOM_WRAPPER_SMOKE_TRUNCATED:-0}" == 1 ]]; then exit 0; fi
  systemctl() { ssh systemctl "$@"; }
  loom() { ssh loom "$@"; }
  if [[ " $* " == *" bash -s -- "* ]]; then
    case "${LOOM_WRAPPER_SMOKE_RECEIPT:-ok}" in
      truncated) printf '/test/operational-%024d\tmaintenance_operation_%026d' 1 1; exit 0 ;;
      dropped) exit 0 ;;
      mixed) printf 'unrelated banner\n' ;;
      nul) printf '\000' ;;
    esac
    source /dev/stdin "${!#}"
    exit $?
  fi
  source /dev/stdin
  exit $?
fi

if [[ " $* " == *" sudo -n true "* && "${LOOM_WRAPPER_SMOKE_REQUIRE_PASSWORD:-0}" == "1" ]]; then
  exit 1
fi
remote_command="${!#}"
if [[ "${LOOM_WRAPPER_SMOKE_EXEC_SUDO:-0}" == "1" && "$remote_command" == 'sudo -n -- '* ]]; then
  bash -c "${remote_command#sudo -n -- }"
  exit $?
fi
if [[ " $* " == *" update apply --help "* ]]; then
  printf '%s\n' "${LOOM_WRAPPER_SMOKE_HELP_OUTPUT:-remote apply help}"
  exit "${LOOM_WRAPPER_SMOKE_HELP_STATUS:-0}"
fi
if [[ "$remote_command" == 'loom status --json | '* ]]; then
  printf '61\n'
  exit 0
fi
if [[ " $* " == *" update plan "* ]]; then
  release=
  flake=
  hint=
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --release-path) release="$2"; shift ;;
      --release-path=*) release="${1#*=}" ;;
      --flake) flake="$2"; shift ;;
      --flake=*) flake="${1#*=}" ;;
      --current-migration) hint="$2"; shift ;;
      --current-migration=*) hint="${1#*=}" ;;
    esac
    shift
  done
  plan_variant="${LOOM_WRAPPER_SMOKE_PLAN:-ready}"
  plan="$(jq -cn --arg release "$release" --arg flake "$flake" --arg hint "$hint" '
    {schema_version:"loom.update.v0.5.1", status:"ready", plan_hash:"synthetic-plan-hash",
     spec:{release_path:$release}, target:{path:$release, source:"release_manifest"},
     nix:{target_flake_output:$flake}, backup:{required:true},
     backup_scope:{declaration_status:"valid", declared_schema:"loom.release.backup_scope.v1",
       declared_class:"operational_only", required_backup:"operational_package",
       operational_package_allowed:true},
     migrations:{status:"ok", current_version:61, active_latest_version:61, target_latest_version:62,
       evidence:{current_version_known:true, recorded_versions_matched:true,
                 active_inventory_complete:true, pending_count_known:true, applied_history:"matched"}}}
    | if $hint == "" or $hint == "-1" then .
      else .spec.current_migration_version = ($hint | tonumber)
      | .migrations.current_version = ($hint | tonumber)
      | .migrations.evidence.recorded_versions_matched = false end')"
  case "$plan_variant" in
    ready) printf '%s\n' "$plan" ;;
    degraded|blocked|unrecognized)
      jq -c --arg status "$plan_variant" '.status = $status' <<<"$plan" ;;
    empty) ;;
    empty-status) jq -c '.status = ""' <<<"$plan" ;;
    missing-status) jq -c 'del(.status)' <<<"$plan" ;;
    non-string-status) jq -c '.status = ["ready"]' <<<"$plan" ;;
    newline-status) jq -c '.status = "ready\n"' <<<"$plan" ;;
    malformed) printf 'PRIVATE-PLAN-DIAGNOSTIC {\n' ;;
    nul-byte) printf '%s\000\n' "$plan" ;;
    trailing-garbage) printf '%s\nPRIVATE-PLAN-DIAGNOSTIC\n' "$plan" ;;
    multiple) printf '%s\n%s\n' "$plan" "$plan" ;;
    duplicate-status) printf '{"status":"blocked",%s\n' "${plan#\{}" ;;
    duplicate-spec) printf '{"spec":{"release_path":"/synthetic/stale"},%s\n' "${plan#\{}" ;;
    complete) jq -c '.backup_scope.required_backup = "complete_backup"
                      | .backup_scope.operational_package_allowed = false' <<<"$plan" ;;
    inferred) jq -c '.target.source = "inferred"' <<<"$plan" ;;
    hinted) jq -c '.spec.current_migration_version = 61' <<<"$plan" ;;
    unverified) jq -c '.migrations.evidence.recorded_versions_matched = false' <<<"$plan" ;;
    blocked-migrations) jq -c '.migrations.status = "blocked"' <<<"$plan" ;;
    divergent) jq -c '.migrations.evidence.applied_history = "divergent"' <<<"$plan" ;;
    wrong-target) jq -c '.target.path = "/synthetic/unrelated"' <<<"$plan" ;;
    wrong-flake) jq -c '.nix.target_flake_output = ".#unrelated"' <<<"$plan" ;;
    failed)
      printf '%s\n' "$plan"
      printf '%s\n' 'PRIVATE-PLAN-DIAGNOSTIC' >&2
      exit 42
      ;;
    *) exit 99 ;;
  esac
  exit 0
fi
if [[ " $* " == *" -tt "* && "${LOOM_WRAPPER_SMOKE_REFUSE_APPLY:-0}" == "1" ]]; then
  exit 77
fi
if [[ " $* " == *" systemctl show --property=ActiveState --value loom-notes-recovery.service "* ]]; then
  if [[ -n "${LOOM_WRAPPER_SMOKE_NOTES_SECOND_STATE:-}" && "$(grep -c 'loom-notes-recovery.service' "$LOOM_WRAPPER_SMOKE_SSH_LOG")" -gt 1 ]]; then
    printf '%s\n' "$LOOM_WRAPPER_SMOKE_NOTES_SECOND_STATE"
  else
    printf '%s\n' "${LOOM_WRAPPER_SMOKE_NOTES_STATE:-inactive}"
  fi
  exit 0
fi
if [[ " $* " == *" backup create "* ]]; then
  exit 88
fi
if [[ " $* " == *" backup status --json "* ]]; then
  case "${LOOM_WRAPPER_SMOKE_PROTECTION:-legacy}" in
    legacy) printf '%s\n' '{"ok":true,"data":{}}' ;;
    idle) printf '%s\n' '{"ok":true,"data":{"protection_active":false}}' ;;
    active) printf '%s\n' '{"ok":true,"data":{"protection_active":true}}' ;;
    *) exit 1 ;;
  esac
  exit 0
fi
if [[ " $* " == *" backup list "* ]]; then
  list="$(jq -cn '
    def operation($key; $schema; $time):
      ("maintenance_operation_" + ("0" * 25) + $key) as $ref
      | ("operational-" + ($key * 24)) as $package
      | ("/var/lib/loom/backups/main/operational/" + $package) as $path
      | ($path + "/manifest.json") as $manifest
      | ($key * 64) as $sha
      | {
        operation:{maintenance_operation_id:$ref, operation_kind:"main_backup", status:"succeeded",
          subject_kind:"node", started_at:$time, finished_at:"2026-01-15T10:05:00Z",
          result_json:{schema_version:"main_backup.result.v1", phase:"recovery_packages",
            status:"succeeded", phase_status:"succeeded", committed:true,
            verification_status:"succeeded", backup_operation_id:$ref, schema_head:$schema,
            package_id:$package, package_dir:$path, backup_dir:$path,
            manifest_path:$manifest, manifest_sha256:$sha}},
        artifacts:[{maintenance_operation_id:$ref, artifact_kind:"backup_manifest",
          uri:("file://" + $manifest), sha256:$sha,
          metadata:{schema_version:"main_backup.operational_package_artifact.v1", phase:"recovery_packages",
            package_id:$package, package_dir:$path, schema_head:$schema}},
          {maintenance_operation_id:$ref, artifact_kind:"backup_manifest",
           uri:"file:///synthetic/provenance/manifest.json",
           metadata:{schema_version:"main_backup.provenance_package_artifact.v1"}}]
      };
    {ok:true, data:[operation("3"; 62; "2026-01-15T10:04:00Z"),
                    operation("2"; 61; "2026-01-15T11:03:00.001+01:00"),
                    operation("1"; 61; "2026-01-15T10:03:00Z"),
                    (operation("4"; 61; "2026-01-15T10:02:00Z")
                     | .operation.result_json = {backup_dir:"/synthetic/legacy"})]}')"
  case "${LOOM_WRAPPER_SMOKE_BACKUP_LIST:-ready}" in
    ready) printf '%s\n' "$list" ;;
    stale) jq -c '.data = .data[:1]' <<<"$list" ;;
    empty) jq -c '.data = []' <<<"$list" ;;
    no-ok) jq -c 'del(.ok)' <<<"$list" ;;
    malformed) printf 'PRIVATE-RECOVERY-DIAGNOSTIC {\n' ;;
    failed) printf '%s\n' 'PRIVATE-RECOVERY-DIAGNOSTIC' >&2; exit 42 ;;
    duplicate-ok) printf '{"ok":false,%s\n' "${list#\{}" ;;
    duplicate-result-field)
      printf '%s\n' "${list/\"committed\":true/\"committed\":false,\"committed\":true}" ;;
    nul-byte) printf '%s\000\n' "$list" ;;
    multiple) printf '%s\n%s\n' "$list" "$list" ;;
    tied) jq -c '.data[2].operation.started_at = .data[1].operation.started_at' <<<"$list" ;;
    unordered) jq -c '.data |= reverse' <<<"$list" ;;
    wrong-id) jq -c '.data[1].operation.result_json.backup_operation_id = "other-op"' <<<"$list" ;;
    wrong-digest) jq -c '.data[1].artifacts[0].sha256 = ("0" * 64)' <<<"$list" ;;
    wrong-artifact) jq -c '.data[1].artifacts[0].metadata.schema_head = 62' <<<"$list" ;;
    no-artifacts) jq -c '.data[1].artifacts = []' <<<"$list" ;;
    duplicate-artifact) jq -c '.data[1].artifacts |= (. + .)' <<<"$list" ;;
    uncommitted) jq -c '.data[1].operation.result_json.committed = false' <<<"$list" ;;
    unverified) jq -c '.data[1].operation.result_json.verification_status = "failed"' <<<"$list" ;;
    unsafe-path) jq -c '.data[1] |= (
      ("/synthetic/../" + .operation.result_json.package_id) as $path
      | .operation.result_json |= (.package_dir = $path | .backup_dir = $path
                                   | .manifest_path = ($path + "/manifest.json"))
      | .artifacts[0].uri = ("file://" + $path + "/manifest.json")
      | .artifacts[0].metadata.package_dir = $path)' <<<"$list" ;;
    *) exit 99 ;;
  esac
  exit 0
fi
if [[ " $* " == *" jobs list --type application_build "* ]]; then
  printf '%s\n' '{"ok":true,"data":[]}'
elif [[ " $* " == *" worker inspect main.application_builder "* ]]; then
  printf '%s\n' '{"ok":false,"error":{"code":"workers.not_found"}}'
  exit 1
elif [[ " $* " == *" worker inspect "* ]]; then
  worker="main.main_backup"
  [[ " $* " != *" main.cloud_snapshot_upload "* ]] || worker="main.cloud_snapshot_upload"
  if [[ "${LOOM_WRAPPER_SMOKE_BAD_WORKER_STATUS:-0}" == "1" ]]; then
    printf '{}\n'
  elif [[ "${LOOM_WRAPPER_SMOKE_BUSY_WORKER:-}" == "$worker" ]] || \
    [[ "${LOOM_WRAPPER_SMOKE_LATE_BUSY_WORKER:-}" == "$worker" && "$(grep -c "<$worker>" "$LOOM_WRAPPER_SMOKE_SSH_LOG")" -gt 1 ]]; then
    printf '{"ok":true,"data":{"instance":{"worker_key":"%s","current_run_id":"running"},"current_run":{"run_status":"running"}}}\n' "$worker"
  else
    printf '{"ok":true,"data":{"instance":{"worker_key":"%s"}}}\n' "$worker"
  fi
fi
SH
chmod +x "$FAKE_BIN/ssh"
cat >"$FAKE_BIN/security" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'fake-keychain-password\n'
SH
chmod +x "$FAKE_BIN/security"
cat >"$FAKE_BIN/rsync" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
: "${LOOM_WRAPPER_SMOKE_RSYNC_LOG:?}"
{
  printf 'rsync'
  printf ' <%s>' "$@"
  printf '\n'
} >>"$LOOM_WRAPPER_SMOKE_RSYNC_LOG"
SH
chmod +x "$FAKE_BIN/rsync"

export PATH="$FAKE_BIN:$PATH"
export LOOM_MAIN_HOST="acceptance-main"
export LOOM_MAIN_USE_KEYCHAIN_SUDO=0
export LOOM_WRAPPER_SMOKE_SSH_LOG="$SSH_LOG"
export LOOM_WRAPPER_SMOKE_RSYNC_LOG="$RSYNC_LOG"
unset LOOM_MAIN_UPDATE_SOURCE LOOM_MAIN_UPDATE_RELEASE_PATH LOOM_MAIN_UPDATE_FLAKE_OUTPUT

RELEASE_PATH="/srv/loom/releases/canonical-slice-11-6"
BACKUP_PATH="/var/lib/loom/backups/main/accepted-v09"
BACKUP_REF="maintenance_operation_accepted_v09"

"$REPO_ROOT/scripts/loom-main" --help >"$TMP_DIR/help.log"
assert_contains "$TMP_DIR/help.log" 'An operational-only update can reuse a matching local package.'
assert_contains "$TMP_DIR/help.log" 'No backup is created. Missing evidence stops the update.'
assert_contains "$TMP_DIR/help.log" 'update apply --release-path RELEASE_PATH --backup-path BACKUP_DIRECTORY --backup-ref OPERATION_ID --yes'

export LOOM_WRAPPER_SMOKE_HELP_OUTPUT="remote apply help is read-only"
export LOOM_WRAPPER_SMOKE_HELP_STATUS=73
for help_arg in -h --help help; do
  : >"$SSH_LOG"
  : >"$RSYNC_LOG"
  set +e
  HELP_OUTPUT="$({
    LOOM_MAIN_UPDATE_SOURCE="$TMP_DIR/missing release source" \
      LOOM_MAIN_UPDATE_RELEASE_PATH= \
      "$REPO_ROOT/scripts/loom-main" update apply "$help_arg"
  } 2>&1)"
  HELP_STATUS=$?
  set -e
  [[ "$HELP_STATUS" == "$LOOM_WRAPPER_SMOKE_HELP_STATUS" ]] || fail "apply $help_arg did not preserve remote help status: $HELP_STATUS"
  [[ "$HELP_OUTPUT" == "$LOOM_WRAPPER_SMOKE_HELP_OUTPUT" ]] || fail "apply $help_arg did not preserve exact remote help output: $HELP_OUTPUT"
  [[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "1" ]] || fail "apply $help_arg should make exactly one read-only SSH call"
  assert_contains "$SSH_LOG" '<-o> <BatchMode=yes> <acceptance-main> <loom> <--config> </etc/loom/loom.env> <update> <apply> <--help>'
  [[ ! -s "$RSYNC_LOG" ]] || fail "apply $help_arg synced a release"
  if grep -F -e '<-tt>' -e '<sudo>' -e '<update> <plan>' -e '<backup> <create>' -e '<chmod>' "$SSH_LOG" >/dev/null; then
    fail "apply $help_arg crossed the read-only help boundary"
  fi
done
unset LOOM_WRAPPER_SMOKE_HELP_OUTPUT LOOM_WRAPPER_SMOKE_HELP_STATUS

: >"$SSH_LOG"
"$REPO_ROOT/scripts/loom-main" update plan \
  --release-path "$RELEASE_PATH" \
  --flake .#hardware-main \
  --current-migration 61 >/dev/null

[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "1" ]] || fail "plan should use exactly one SSH call"
assert_contains "$SSH_LOG" '<-o> <BatchMode=yes> <acceptance-main> <loom>'
if grep -F '<sudo>' "$SSH_LOG" >/dev/null; then
  fail "update plan must remain unprivileged"
fi

for mode in plan preview; do
  : >"$SSH_LOG"
  if [[ "$mode" == plan ]]; then
    "$REPO_ROOT/scripts/loom-main" update plan --release-path "$RELEASE_PATH" >/dev/null
  else
    "$REPO_ROOT/scripts/loom-main" update apply --dry-run --release-path "$RELEASE_PATH" >/dev/null
  fi
  [[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == 1 ]] || fail "$mode made extra calls"
  assert_contains "$SSH_LOG" '<update> <plan>'
  if grep -F '<--current-migration' "$SSH_LOG" >/dev/null; then
    fail "$mode replaced live ledger evidence with a status hint"
  fi
done

: >"$SSH_LOG"
"$REPO_ROOT/scripts/loom-main" sudo systemctl status loomd >/dev/null
[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "2" ]] || fail "sudo command should check passwordless sudo before running"
assert_contains "$SSH_LOG" '<-o> <BatchMode=yes> <acceptance-main> <sudo> <-n> <true>'
assert_contains "$SSH_LOG" '<-o> <BatchMode=yes> <acceptance-main> <sudo -n -- systemctl status loomd>'

: >"$SSH_LOG"
QUOTED_SENTINEL="$TMP_DIR/should-not-be-created-by-ssh"
QUOTED_OUTPUT="$(LOOM_WRAPPER_SMOKE_EXEC_SUDO=1 "$REPO_ROOT/scripts/loom-main" sudo \
  sh -c 'printf "%s\n" "$1" "$2" "$3"' sh \
  'argument with spaces' 'semi;colon' "\$(touch $QUOTED_SENTINEL)")"
EXPECTED_QUOTED_OUTPUT="$(printf '%s\n' 'argument with spaces' 'semi;colon' "\$(touch $QUOTED_SENTINEL)")"
[[ "$QUOTED_OUTPUT" == "$EXPECTED_QUOTED_OUTPUT" ]] || fail "passwordless sudo lost literal argument boundaries"
[[ ! -e "$QUOTED_SENTINEL" ]] || fail "passwordless sudo evaluated a literal argument"

: >"$SSH_LOG"
export LOOM_WRAPPER_SMOKE_REQUIRE_PASSWORD=1
"$REPO_ROOT/scripts/loom-main" sudo systemctl status loomd >/dev/null
unset LOOM_WRAPPER_SMOKE_REQUIRE_PASSWORD
[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "2" ]] || fail "sudo command should use Keychain only after passwordless sudo is refused"
assert_contains "$SSH_LOG" "<-o> <BatchMode=yes> <acceptance-main> <sudo -S -p '' systemctl status loomd>"

: >"$SSH_LOG"
LOOM_WRAPPER_SMOKE_PLAN=complete "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" \
  --backup-path "$BACKUP_PATH" \
  --backup-ref "$BACKUP_REF" \
  --flake .#hardware-main \
  --current-migration 61 \
  --yes \
  --no-pause-schedules \
  --no-pause-direct-events \
  --no-pause-workers >/dev/null

[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "5" ]] || fail "apply should check recovery and build activity twice, plan once, check sudo once and invoke one transaction"
[[ "$(wc -l <"$SSH_LOG.checks" | tr -d ' ')" == "14" ]] || fail "each legacy idle check should run seven commands on Main"
assert_contains "$SSH_LOG" "<--json> <update> <plan> <--release-path> <$RELEASE_PATH> <--flake> <.#hardware-main> <--current-migration> <61>"
assert_contains "$SSH_LOG" '<-o> <BatchMode=yes> <acceptance-main> <sudo> <-n> <true>'
assert_contains "$SSH_LOG" '<-tt> <acceptance-main> <loom> <--config> </etc/loom/loom.env> <update> <apply>'
assert_contains "$SSH_LOG" "<--release-path> <$RELEASE_PATH>"
assert_contains "$SSH_LOG" "<--backup-path> <$BACKUP_PATH>"
assert_contains "$SSH_LOG" "<--backup-ref> <$BACKUP_REF>"
assert_contains "$SSH_LOG" '<--flake> <.#hardware-main>'
assert_contains "$SSH_LOG" '<--yes>'
assert_contains "$SSH_LOG" '<--no-pause-schedules>'
assert_contains "$SSH_LOG" '<--no-pause-direct-events>'
assert_contains "$SSH_LOG" '<--no-pause-workers>'
if grep -F '<backup> <list>' "$SSH_LOG" "$SSH_LOG.checks" >/dev/null; then
  fail "a supplied backup triggered recovery selection"
fi
printf '[smoke] help, explicit plan, quoting and supplied backup passed\n'

: >"$SSH_LOG"
: >"$RSYNC_LOG"
LOOM_MAIN_UPDATE_RELEASE_PATH="/srv/loom/releases/default" LOOM_MAIN_UPDATE_FLAKE_OUTPUT=".#default" \
  "$REPO_ROOT/scripts/loom-main" update apply --release-path="$RELEASE_PATH" --flake=.#custom \
  --manifest /synthetic/install --active-path=/synthetic/active --state-dir /synthetic/state \
  --active-migrations-dir=/synthetic/current-sql --target-migrations-dir sql \
  --backup-path="$BACKUP_PATH" --backup-ref "$BACKUP_REF" --yes=True >/dev/null
SHARED_FLAGS="<--release-path=$RELEASE_PATH> <--flake=.#custom> <--manifest> </synthetic/install> <--active-path=/synthetic/active> <--state-dir> </synthetic/state> <--active-migrations-dir=/synthetic/current-sql> <--target-migrations-dir> <sql>"
assert_contains "$SSH_LOG" "<--json> <update> <plan> $SHARED_FLAGS"
assert_contains "$SSH_LOG" "<update> <apply> $SHARED_FLAGS <--backup-path=$BACKUP_PATH> <--backup-ref> <$BACKUP_REF> <--yes=True>"
[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "5" ]] || fail "explicit pair should use the existing plan, without another status query"
if grep -F '<--current-migration' "$SSH_LOG" >/dev/null; then
  fail "a supplied backup replaced live ledger evidence with a status hint"
fi

: >"$SSH_LOG"
DRY_RUN_OUTPUT="$(LOOM_MAIN_UPDATE_SOURCE="$TMP_DIR/missing source" LOOM_MAIN_UPDATE_RELEASE_PATH="$RELEASE_PATH" \
  "$REPO_ROOT/scripts/loom-main" update apply --dry-run=1 --yes=false --current-migration=61)"
[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "1" ]] || fail "dry run should only request its plan"
assert_contains "$SSH_LOG" "<--json> <update> <plan> <--current-migration=61> <--release-path> <$RELEASE_PATH>"
[[ "$(jq -r '.status' <<<"$DRY_RUN_OUTPUT")" == ready ]] || fail "dry run did not show the plan"
[[ ! -s "$RSYNC_LOG" ]] || fail "dry run staged a release"
DRY_RUN_HASH="$("$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" --dry-run --plain --current-migration=61)"
[[ "$DRY_RUN_HASH" == synthetic-plan-hash ]] || fail "plain dry run did not print the plan hash"

assert_invalid_apply() {
  : >"$SSH_LOG"
  : >"$RSYNC_LOG"
  if "$REPO_ROOT/scripts/loom-main" update apply "$@" >"$TMP_DIR/invalid.log" 2>&1; then
    fail "invalid apply reached the update workflow"
  fi
  [[ ! -s "$SSH_LOG" && ! -s "$RSYNC_LOG" ]] || fail "invalid apply reached SSH or rsync"
}
assert_invalid_apply --release-path "$RELEASE_PATH"
assert_invalid_apply --release-path "$RELEASE_PATH" --yes=false --dry-run=false
assert_invalid_apply --release-path "$RELEASE_PATH" --yes --yes=true
assert_invalid_apply --release-path "$RELEASE_PATH" --release-path=/srv/loom/releases/other --yes
assert_invalid_apply --release-path /srv/loom/releases/../other --yes
assert_invalid_apply --release-path=/ --yes
assert_invalid_apply --release-path "$RELEASE_PATH" --current-migration=not-a-number --yes
assert_invalid_apply --release-path "$RELEASE_PATH" --current-migration=9223372036854775808 --yes
assert_invalid_apply --release-path "$RELEASE_PATH" --config /synthetic/config --yes
assert_invalid_apply --release-path "$RELEASE_PATH" --skip-rebuild --yes
assert_invalid_apply --release-path "$RELEASE_PATH" --json --plain --yes
assert_invalid_apply --release-path "$RELEASE_PATH" --target-migrations-dir --yes
assert_invalid_apply --release-path "$RELEASE_PATH" --flake '#shell-comment' --yes
assert_invalid_apply --release-path "$RELEASE_PATH" -- --yes
LOOM_MAIN_UPDATE_SOURCE="$TMP_DIR" LOOM_MAIN_UPDATE_RELEASE_PATH="/srv/loom/releases/other" \
  assert_invalid_apply --release-path="$RELEASE_PATH" --yes
LOOM_MAIN_UPDATE_SOURCE=/ assert_invalid_apply --release-path="$RELEASE_PATH" --yes
printf '[smoke] matching plan inputs, consent, staging destination and read-only dry run passed\n'

assert_no_apply_effects() {
  if grep -F -e '<backup> <create>' -e '<sudo>' -e '<-tt>' -e '<update> <apply>' -e '<nixos-rebuild>' "$SSH_LOG" >/dev/null; then
    fail "$1 reached backup, sudo, apply or rebuild"
  fi
}

for plan_variant in blocked empty empty-status missing-status non-string-status newline-status \
    malformed nul-byte trailing-garbage multiple duplicate-status duplicate-spec wrong-target wrong-flake unrecognized failed; do
  : >"$SSH_LOG"
  if LOOM_WRAPPER_SMOKE_PLAN="$plan_variant" "$REPO_ROOT/scripts/loom-main" update apply \
    --release-path "$RELEASE_PATH" --current-migration 61 --yes >"$TMP_DIR/plan-refusal.log" 2>&1; then
    fail "$plan_variant plan was accepted"
  fi
  assert_contains "$SSH_LOG" '<--json> <update> <plan>'
  assert_no_apply_effects "$plan_variant plan"
  if grep -F '<backup> <list>' "$SSH_LOG" >/dev/null; then
    fail "$plan_variant plan reached backup selection"
  fi
  case "$plan_variant" in
    blocked) assert_contains "$TMP_DIR/plan-refusal.log" 'update plan is blocked' ;;
    failed) assert_contains "$TMP_DIR/plan-refusal.log" 'could not run the read-only JSON update plan' ;;
    *) assert_contains "$TMP_DIR/plan-refusal.log" 'invalid' ;;
  esac
  if grep -F -e 'PRIVATE-PLAN-DIAGNOSTIC' -e "$RELEASE_PATH" "$TMP_DIR/plan-refusal.log" >/dev/null; then
    fail "$plan_variant leaked a plan response or release path"
  fi
done

: >"$SSH_LOG"
if LOOM_WRAPPER_SMOKE_PLAN=blocked "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" --current-migration 61 \
  --backup-path "$BACKUP_PATH" --backup-ref "$BACKUP_REF" --yes >"$TMP_DIR/plan-refusal.log" 2>&1; then
  fail "a supplied backup bypassed a blocked plan"
fi
assert_contains "$TMP_DIR/plan-refusal.log" 'update plan is blocked'
assert_no_apply_effects "blocked plan with supplied backup"
printf '[smoke] blocked, malformed, ambiguous, failed and wrong-target plans refused before effects\n'

: >"$SSH_LOG"
if LOOM_WRAPPER_SMOKE_TRUNCATED=1 "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" --yes >"$TMP_DIR/check-truncated.log" 2>&1; then
  fail "a silent connection reached apply"
fi
assert_contains "$TMP_DIR/check-truncated.log" 'could not confirm idle'
assert_no_apply_effects "truncated idle check"

for state in active unknown; do
  : >"$SSH_LOG"
  if LOOM_WRAPPER_SMOKE_PROTECTION="$state" "$REPO_ROOT/scripts/loom-main" update apply \
    --release-path "$RELEASE_PATH" --yes >"$TMP_DIR/protection.log" 2>&1; then
    fail "protection state $state reached apply"
  fi
  assert_no_apply_effects "protection $state"
done
for capture_state in active activating deactivating unknown; do
  : >"$SSH_LOG"
  if LOOM_WRAPPER_SMOKE_NOTES_STATE="$capture_state" "$REPO_ROOT/scripts/loom-main" update apply \
    --release-path "$RELEASE_PATH" --backup-path "$BACKUP_PATH" --backup-ref "$BACKUP_REF" \
    --current-migration 61 --yes >"$TMP_DIR/capture-refusal.log" 2>&1; then
    fail "capture state $capture_state reached apply"
  fi
  if grep -F -e '<update> <apply>' -e '<backup> <create>' "$SSH_LOG" >/dev/null; then
    fail "capture refusal started a transaction or backup"
  fi
done
: >"$SSH_LOG"
if LOOM_WRAPPER_SMOKE_NOTES_SECOND_STATE=activating "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" --backup-path "$BACKUP_PATH" --backup-ref "$BACKUP_REF" \
  --current-migration 61 --yes >"$TMP_DIR/capture-race.log" 2>&1; then
  fail "capture starting after planning reached apply"
fi
if grep -F '<update> <apply>' "$SSH_LOG" >/dev/null; then
  fail "late capture reached the update transaction"
fi

for worker in main.main_backup main.cloud_snapshot_upload; do
  for timing in BUSY LATE_BUSY; do
    : >"$SSH_LOG"
    if env "LOOM_WRAPPER_SMOKE_${timing}_WORKER=$worker" "$REPO_ROOT/scripts/loom-main" update apply \
      --release-path "$RELEASE_PATH" --backup-path "$BACKUP_PATH" --backup-ref "$BACKUP_REF" \
      --current-migration 61 --yes >"$TMP_DIR/worker-refusal.log" 2>&1; then
      fail "$timing $worker reached apply"
    fi
    if grep -F -e '<update> <apply>' -e '<backup> <create>' "$SSH_LOG" >/dev/null; then
      fail "internal worker refusal started a transaction or backup"
    fi
  done
done
: >"$SSH_LOG"
if LOOM_WRAPPER_SMOKE_BAD_WORKER_STATUS=1 "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" --backup-path "$BACKUP_PATH" --backup-ref "$BACKUP_REF" \
  --current-migration 61 --yes >"$TMP_DIR/worker-invalid.log" 2>&1; then
  fail "invalid internal worker status reached apply"
fi

SOURCE_ROOT="$TMP_DIR/release source"
mkdir -p "$SOURCE_ROOT"
: >"$SSH_LOG"
: >"$RSYNC_LOG"
LOOM_MAIN_UPDATE_SOURCE="$SOURCE_ROOT" LOOM_MAIN_UPDATE_RELEASE_PATH="$RELEASE_PATH" \
  "$REPO_ROOT/scripts/loom-main" update apply \
    --release-path="$RELEASE_PATH" \
    --backup-path "$BACKUP_PATH" \
    --backup-ref "$BACKUP_REF" \
    --flake .#hardware-main \
    --current-migration 61 \
    --yes >/dev/null
[[ "$(wc -l <"$RSYNC_LOG" | tr -d ' ')" == "1" ]] || fail "release source should be synced once"
assert_contains "$RSYNC_LOG" "<$SOURCE_ROOT/>"
assert_contains "$RSYNC_LOG" "<acceptance-main:$RELEASE_PATH/>"
[[ "$(grep -c '<chmod> <0755>' "$SSH_LOG" || true)" == "1" ]] || fail "synced release root should be normalized once"
assert_contains "$SSH_LOG" "<chmod> <0755> <$RELEASE_PATH>"
[[ "$(grep -c '<update> <plan>' "$SSH_LOG" || true)" == "1" ]] || fail "synced update should be planned once"
assert_contains "$SSH_LOG" "<update> <plan> <--release-path=$RELEASE_PATH>"
[[ "$(grep -c '<update> <apply>' "$SSH_LOG" || true)" == "1" ]] || fail "synced update should be applied once"
assert_contains "$SSH_LOG" "<update> <apply> <--release-path=$RELEASE_PATH>"

REUSED_PATH="/var/lib/loom/backups/main/operational/operational-222222222222222222222222"
REUSED_REF="maintenance_operation_00000000000000000000000002"
: >"$SSH_LOG"
LOOM_WRAPPER_SMOKE_PLAN=degraded "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" \
  --flake .#hardware-main \
  --current-migration 61 \
  --skip-backup=false --yes >/dev/null
[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "5" ]] || fail "reuse should combine backup selection and the second idle check"
assert_contains "$SSH_LOG" '<bash> <-s> <--> <61>'
assert_contains "$SSH_LOG.checks" '<loom> <--config> </etc/loom/loom.env> <--json> <backup> <list> <--status> <succeeded> <--limit> <100>'
[[ "$(wc -l <"$SSH_LOG.checks" | tr -d ' ')" == "15" ]] || fail "reuse must still run both idle checks and one list"
assert_contains "$SSH_LOG" "<--backup-path> <$REUSED_PATH> <--backup-ref> <$REUSED_REF>"
[[ "$(grep -c '<update> <apply>' "$SSH_LOG")" == "1" ]] || fail "permitted degraded plan did not reach apply once"
if grep -F '<update> <plan>' "$SSH_LOG" | grep -F '<--current-migration>' >/dev/null; then
  fail "reuse sent a caller hint to the read-only plan"
fi

for hint in none implicit; do
  : >"$SSH_LOG"
  set -- --release-path "$RELEASE_PATH" --yes
  if [[ "$hint" == implicit ]]; then set -- "$@" --current-migration=-1; fi
  "$REPO_ROOT/scripts/loom-main" update apply "$@" >/dev/null
  assert_contains "$SSH_LOG" "<update> <apply> <--release-path> <$RELEASE_PATH> <--yes> <--flake> <.#hardware-main> <--current-migration> <61> <--backup-path> <$REUSED_PATH>"
  if grep -F '<loom status --json | ' "$SSH_LOG" >/dev/null; then
    fail "reuse took a legacy status hint instead of the unhinted plan"
  fi
done

: >"$SSH_LOG"
if LOOM_WRAPPER_SMOKE_NOTES_SECOND_STATE=activating "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" --current-migration 61 --yes >"$TMP_DIR/late-capture.log" 2>&1; then
  fail "capture starting after recovery selection reached apply"
fi
assert_contains "$SSH_LOG.checks" '<backup> <list>'
assert_contains "$TMP_DIR/late-capture.log" 'Main Notes recovery is activating'
assert_no_apply_effects "late capture after recovery selection"
printf '[smoke] newest matching pre-switch recovery package and recovery rechecks passed\n'

for receipt in dropped truncated mixed nul; do
  : >"$SSH_LOG"
  if LOOM_WRAPPER_SMOKE_RECEIPT="$receipt" "$REPO_ROOT/scripts/loom-main" update apply \
    --release-path "$RELEASE_PATH" --yes >"$TMP_DIR/receipt-refusal.log" 2>&1; then
    fail "$receipt recovery selection reached apply"
  fi
  assert_contains "$TMP_DIR/receipt-refusal.log" 'incomplete recovery selection or idle receipt'
  assert_no_apply_effects "$receipt recovery selection"
done

for plan_variant in complete inferred hinted unverified divergent blocked-migrations; do
  : >"$SSH_LOG"
  if LOOM_WRAPPER_SMOKE_PLAN="$plan_variant" "$REPO_ROOT/scripts/loom-main" update apply \
    --release-path "$RELEASE_PATH" --current-migration=61 --yes >"$TMP_DIR/plan-reuse.log" 2>&1; then
    fail "$plan_variant plan reached reuse"
  fi
  assert_no_apply_effects "$plan_variant reuse plan"
  if grep -F '<backup> <list>' "$SSH_LOG" "$SSH_LOG.checks" >/dev/null; then
    fail "$plan_variant plan reached backup selection"
  fi
  case "$plan_variant" in
    complete|inferred) assert_contains "$TMP_DIR/plan-reuse.log" 'verify a complete backup and supply its --backup-ref and --backup-path' ;;
    *) assert_contains "$TMP_DIR/plan-reuse.log" 'cannot establish the live pre-update migration version' ;;
  esac
done

: >"$SSH_LOG"
if "$REPO_ROOT/scripts/loom-main" update apply --release-path "$RELEASE_PATH" \
  --current-migration 62 --yes >"$TMP_DIR/stale-hint.log" 2>&1; then
  fail "mismatched caller hint reached apply"
fi
assert_contains "$TMP_DIR/stale-hint.log" 'disagrees with the verified live pre-update migration version'
assert_no_apply_effects "mismatched caller hint"
if grep -F '<backup> <list>' "$SSH_LOG" "$SSH_LOG.checks" >/dev/null; then
  fail "mismatched caller hint reached backup selection"
fi

for list_variant in stale empty no-ok malformed failed duplicate-ok duplicate-result-field \
    nul-byte multiple tied unordered wrong-id wrong-digest wrong-artifact no-artifacts \
    duplicate-artifact uncommitted unverified unsafe-path; do
  : >"$SSH_LOG"
  if LOOM_WRAPPER_SMOKE_BACKUP_LIST="$list_variant" "$REPO_ROOT/scripts/loom-main" update apply \
    --release-path "$RELEASE_PATH" --yes >"$TMP_DIR/list-refusal.log" 2>&1; then
    fail "$list_variant backup list was accepted"
  fi
  [[ "$(grep -c '<backup> <list>' "$SSH_LOG.checks")" == "1" ]] || fail "$list_variant list was retried"
  assert_no_apply_effects "$list_variant backup list"
  case "$list_variant" in
    stale|empty) assert_contains "$TMP_DIR/list-refusal.log" 'no registered operational recovery package matches the live pre-update schema' ;;
    failed) assert_contains "$TMP_DIR/list-refusal.log" 'could not list registered backups' ;;
    *) assert_contains "$TMP_DIR/list-refusal.log" 'invalid, incomplete or ambiguous recovery evidence' ;;
  esac
  if grep -F 'PRIVATE-RECOVERY-DIAGNOSTIC' "$TMP_DIR/list-refusal.log" >/dev/null; then
    fail "$list_variant leaked diagnostic data"
  fi
done

: >"$SSH_LOG"
set +e
LOOM_WRAPPER_SMOKE_REFUSE_APPLY=1 "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" --yes >/dev/null 2>&1
REUSE_REFUSED_RC=$?
set -e
[[ "$REUSE_REFUSED_RC" == "77" ]] || fail "reuse did not preserve the verifier refusal exit status"
[[ "$(grep -c '<backup> <list>' "$SSH_LOG.checks")" == "1" ]] || fail "reuse retried backup selection after refusal"
[[ "$(grep -c '<update> <apply>' "$SSH_LOG")" == "1" ]] || fail "reuse retried apply after refusal"
if grep -F '<backup> <create>' "$SSH_LOG" "$SSH_LOG.checks" >/dev/null; then
  fail "reuse started a backup after refusal"
fi
printf '[smoke] missing, untrusted, ambiguous and stale recovery evidence refused without retry\n'

BEFORE_MISSING_REF_CALLS="$(wc -l <"$SSH_LOG" | tr -d ' ')"
if "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" \
  --backup-path "$BACKUP_PATH" \
  --current-migration 61 \
  --yes >/dev/null 2>&1; then
  fail "operator-supplied backup path without backup ref was accepted"
fi
[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "$BEFORE_MISSING_REF_CALLS" ]] || fail "missing backup ref reached SSH"

BEFORE_CALLS="$(wc -l <"$SSH_LOG" | tr -d ' ')"
SENTINEL="$TMP_DIR/should-not-exist"
if "$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH;touch $SENTINEL" \
  --backup-path "$BACKUP_PATH" \
  --backup-ref "$BACKUP_REF" \
  --current-migration 61 \
  --yes >/dev/null 2>&1; then
  fail "unsafe remote argument was accepted"
fi
[[ ! -e "$SENTINEL" ]] || fail "unsafe argument executed a second command"
[[ "$(wc -l <"$SSH_LOG" | tr -d ' ')" == "$BEFORE_CALLS" ]] || fail "unsafe argument reached SSH"

export LOOM_WRAPPER_SMOKE_REFUSE_APPLY=1
set +e
"$REPO_ROOT/scripts/loom-main" update apply \
  --release-path "$RELEASE_PATH" \
  --backup-path "$BACKUP_PATH" \
  --backup-ref "$BACKUP_REF" \
  --current-migration 61 \
  --yes >/dev/null 2>&1
REFUSED_RC=$?
set -e
[[ "$REFUSED_RC" == "77" ]] || fail "remote apply refusal exit status was not preserved: $REFUSED_RC"

if command -v expect >/dev/null 2>&1; then
  export LOOM_MAIN_USE_KEYCHAIN_SUDO=1
  export LOOM_WRAPPER_SMOKE_REQUIRE_PASSWORD=1
  set +e
  "$REPO_ROOT/scripts/loom-main" update apply \
    --release-path "$RELEASE_PATH" \
    --backup-path "$BACKUP_PATH" \
    --backup-ref "$BACKUP_REF" \
    --current-migration 61 \
    --yes >/dev/null 2>&1
  KEYCHAIN_REFUSED_RC=$?
  set -e
  [[ "$KEYCHAIN_REFUSED_RC" == "77" ]] || fail "Keychain/Expect remote exit status was not preserved: $KEYCHAIN_REFUSED_RC"
  unset LOOM_WRAPPER_SMOKE_REQUIRE_PASSWORD
fi

printf '[smoke] loom-main update wrapper smoke passed\n'

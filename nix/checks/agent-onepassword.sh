#!/usr/bin/env bash
# Pass absolute paths to the built loom and the unwrapped upstream op.
# No account, vault, Linux host or network request is needed.
set -euo pipefail
umask 077
loom=${1:?path to loom}
native=${2:?path to native op}
env_bin=${3:-$(command -v env)}
jq=$(command -v jq)
script=$(cd "$(dirname "$0")/../files" && pwd)/agent-op.sh
bindings=$(mktemp -d)
trap 'rm -rf -- "$bindings"' EXIT
export HOME=$bindings HERMES_HOME=$bindings LOOM_RUNTIME_PROFILE=pilot
unset OPENCLAW_SHELL OPENCLAW_STATE_DIR
profile() {
  export LOOM_RUNTIME_PROFILE=$1
  printf 'profile_context: {environment: {LOOM_RUNTIME_PROFILE: %s}, loom: {permissions: %s}}\n' "$1" "$2" >"$bindings/config.yaml"
}
profile pilot '{onepassword: [shared]}'

# Only replace the systemd socket: use Loom for identity and op for execution.
creds=marker
marker() {
  [[ $* == "decrypt --user --name=loom-op-shared $bindings/shared.cred -" ]] || return 1
  printf '%s' test-only
}
invoke() (
  export OP_CONNECT_HOST=invalid OP_SERVICE_ACCOUNT_TOKEN=invalid OP_SESSION_example=invalid
  # shellcheck source=nix/files/agent-op.sh
  source "$script"
)

cd "$bindings"
LOOM_RUNTIME_PROFILE='' invoke item create --help >/dev/null
# shellcheck disable=SC2016 # Expanded by the consumer, not the launcher.
invoke run --env-file=/dev/stdin -- sh -c '
  test -z "${OP_SERVICE_ACCOUNT_TOKEN+x}" && test -z "${OP_CONNECT_HOST+x}" &&
    test -z "${OP_SESSION_example+x}" && test "$1" = "argument with spaces" &&
    test "$2" = "--help" && test "$PILOT_VALUE" = "passed-through"
' child 'argument with spaces' --help <<< 'PILOT_VALUE=passed-through'

reject() {
  local error
  if error=$(invoke run -- "$2" 2>&1); then exit 1; fi
  [[ $error == *"$1"* ]]
}
reject "Expected an executable" "NOT_A_PROGRAM=1"
LOOM_RUNTIME_PROFILE=other reject "No active Loom profile" true
LOOM_RUNTIME_PROFILE='' reject "No active Loom profile" true
profile other '{}'
reject "1Password is not enabled" true
profile other '{onepassword: [shared]}'
# shellcheck disable=SC2016 # Expanded by the second profile's consumer.
invoke run -- sh -c 'test -z "${OP_SERVICE_ACCOUNT_TOKEN+x}" && test "$OP_CONFIG_DIR" = "$HOME/.config/loom-op/other"'
creds=false reject "No usable 1Password enrolment" true
creds=false reject "No usable 1Password enrolment" --help

# Check the installed reader on both sides of the CLI rollout, independently
# of the upstream op binary. Any rejected shape must fail before decryption.
fixture_identity() { printf '%s\n' "$identity_fixture"; }
identity_case() (
  loom=fixture_identity
  identity_fixture=$1
  native=$(type -P true)
  if [[ $2 == accept ]]; then
    creds=marker
    invoke vault list
  else
    creds=false
    reject "No active Loom profile" true
  fi
)
identity_case '{"profile":"pilot","permissions":{"onepassword":["shared"]}}' accept
identity_case '{"ok":true,"data":{"profile":"pilot","permissions":{"onepassword":["shared"]}}}' accept
identity_case '{"ok":true,"profile":"other","data":{"profile":"pilot","permissions":{"onepassword":["shared"]}}}' reject
identity_case '{"ok":true,"permissions":{},"data":{"profile":"pilot","permissions":{"onepassword":["shared"]}}}' reject
identity_case '{"ok":false,"data":{"profile":"pilot","permissions":{"onepassword":["shared"]}}}' reject
identity_case '{"ok":true,"data":{"profile":"unbound","permissions":{"onepassword":["shared"]}}}' reject
identity_case '{"profile":"pilot"} {"profile":"other"}' reject

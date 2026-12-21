# The Nix package supplies absolute executable paths. Never use a token
# inherited from the gateway, a desktop sign-in or a Connect server.
set +x
umask 077
unset "${!OP_@}"
export OP_CACHE=false OP_BIOMETRIC_UNLOCK_ENABLED=false

fail() { printf 'op: %s\n' "$1" >&2; exit 1; }

# Command help needs no binding. Stop before flags or the child command.
for arg; do
  case $arg in
    -h|--help) exec "$native" "$@" ;;
    -*) break ;;
  esac
done
case ${1-} in
  ""|help|--version|-v) exec "$native" "$@" ;;
  -*) fail "Put the command first, for example: op vault list --format=json" ;;
  plugin) fail "Use op run -- command instead of shell plugins in an agent profile." ;;
esac

identity=$("$loom" auth whoami --json) || fail "No active Loom profile."
identity=$("$jq" -ces '
  if length != 1 then error("expected one identity") else .[0] end
  | if has("ok") or has("data") then
      if .ok == true and (.data | type == "object") then . else error("invalid identity") end
      | if (has("profile") and .profile != .data.profile)
           or (has("permissions") and .permissions != .data.permissions)
        then error("conflicting identity") else .data end
    else . end
  | select(.profile | type == "string")
' <<<"$identity" 2>/dev/null) || fail "No active Loom profile."
profile=$("$jq" -er '.profile' <<<"$identity") || fail "No active Loom profile."
[[ $profile =~ ^[a-z0-9][a-z0-9_-]{0,63}$ && $profile != unbound && $profile != owner ]] ||
  fail "No active Loom profile."
"$jq" -e '.permissions.onepassword == ["shared"]' <<<"$identity" >/dev/null ||
  fail "1Password is not enabled for $profile."

# Native op run passes its service token to its child. Put env at the
# command boundary so the application receives just its secret references.
if [[ $1 == run ]]; then
  flags=()
  while (( $# )) && [[ $1 != -- ]]; do
    flags+=("$1")
    shift
  done
  (( $# >= 2 )) || fail "Use op run [flags] -- command [arguments]."
  shift
  # GNU env treats NAME=value as an assignment, even after --, and
  # without a command would print the entire application environment.
  [[ -n $1 && $1 != *=* ]] || fail "Expected an executable after --."
  set -- "${flags[@]}" -- "$env_bin" -u OP_SERVICE_ACCOUNT_TOKEN -- "$@"
fi

export OP_CONFIG_DIR="${HOME:?}/.config/loom-op/$profile"
OP_SERVICE_ACCOUNT_TOKEN=$("$creds" decrypt --user --name=loom-op-shared "$bindings/shared.cred" - 2>/dev/null) ||
  fail "No usable 1Password enrolment for $profile."
[[ -n $OP_SERVICE_ACCOUNT_TOKEN ]] || fail "Empty 1Password enrolment for $profile."
export OP_SERVICE_ACCOUNT_TOKEN
exec "$native" "$@"

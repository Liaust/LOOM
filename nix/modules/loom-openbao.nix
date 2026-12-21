{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.loom.openbao;
  openbao = config.services.openbao;
  unit = config.systemd.services.openbao;

  runtimePath = "/run/openbao";
  socketPath = "${runtimePath}/openbao.sock";
  staticSeal = cfg.staticSealKeyId != null;
  sealCredential = "loom-openbao-seal-key";
  encryptedSealFile = "/etc/credstore.encrypted/${sealCredential}";
  runtimeSealFile = "/run/credentials/openbao.service/${sealCredential}";
  sealAccess = lib.optionalAttrs staticSeal {
    LoadCredentialEncrypted = [ "${sealCredential}:${encryptedSealFile}" ];
  };
  recoveryWake = lib.attrByPath [ "loom" "codexRuntime" "enable" ] false config
    && lib.attrByPath [ "loom" "codexRuntime" "recoveryEnable" ] false config;
  # The installed host also emits this setting but predates the standalone option.
  archiveRoot = "/srv/loom/application-data";
  configuredRoot = config.loom.service.applicationDataBackupRoot or null;
  hasArchiveRoot = if configuredRoot != null then configuredRoot == archiveRoot else
    lib.any (line: lib.trim line == "LOOM_APPLICATION_DATA_BACKUP_ROOT=${archiveRoot}")
      (lib.splitString "\n" (config.environment.etc."loom/loom.env".text or ""));
  canColdExport = staticSeal && recoveryWake && hasArchiveRoot;
  coldExport = cfg.nightlyColdExport && canColdExport;
  coldHelper = pkgs.writeShellScript "loom-openbao-cold-export" ''
    export PATH=${lib.makeBinPath (with pkgs; [ coreutils curl findutils gawk jq gnutar systemd util-linux ])}
    exec timeout --kill-after=2s 15s ${lib.getExe pkgs.bash} ${../files/openbao/cold-export.sh} "$@"
  '';
  coldStop = lib.optionalAttrs coldExport { ExecStopPost = "-+${coldHelper} capture"; };
  coldWake = "-+${coldHelper} request";
  wakeUnit = config.systemd.services.loom-codex-recovery.serviceConfig or { };
  settings = {
    ui = false;
    # A Unix listener provides no cluster address. Without this, unseal fails.
    disable_clustering = true;
    api_addr = "unix://${socketPath}";
    listener.unix = {
      type = "unix";
      address = socketPath;
    };
    storage.file.path = "/var/lib/openbao";
  } // lib.optionalAttrs staticSeal {
    seal.static = {
      current_key_id = cfg.staticSealKeyId;
      current_key = "file://${runtimeSealFile}";
    };
  };

  # In 2.6.4, socket_mode is applied only with an explicit user and group.
  # Keep the DynamicUser's ownership and restrict access with its umask and directory.
  localAccess = {
    RuntimeDirectoryMode = "0700";
    RestrictAddressFamilies = [ "AF_UNIX" ];
  };
  grantClientAccess = pkgs.writeShellScript "openbao-grant-local-client" ''
    set -euo pipefail

    if ! initialized=$(${lib.getExe pkgs.curl} --disable --fail --silent --show-error --max-time 10 \
      --noproxy '*' --unix-socket ${socketPath} http://localhost/v1/sys/init \
      | ${lib.getExe pkgs.jq} --raw-output --exit-status '
          .initialized | if type == "boolean" then tostring else empty end
        '); then
      echo 'OpenBao local client access requires a valid initialization status.' >&2
      exit 1
    fi

    ${lib.optionalString staticSeal ''
      # Start a fresh static vault with its Unix directory still private.
      # The first restart after operator initialization admits the client.
      if [[ $initialized == false ]]; then
        exit 0
      fi
    ''}
    if [[ $initialized != true ]]; then
      echo 'OpenBao local client access requires confirmed operator initialization.' >&2
      exit 1
    fi

    if ! client_entry=$(${lib.getExe' pkgs.getent "getent"} -s files passwd ${lib.escapeShellArg cfg.localClientUser}); then
      echo 'OpenBao local client must be an existing local account.' >&2
      exit 1
    fi
    IFS=: read -r _ _ client_uid _ <<< "$client_entry"
    # PrivateUsers=identity maps only the first 65536 IDs. Exclude root,
    # the service UID and the overflow UID (nobody).
    if (( client_uid == 0 || client_uid == EUID || client_uid >= 65534 )); then
      echo 'OpenBao local client must have a distinct, mapped, non-privileged UID.' >&2
      exit 1
    fi

    # A Linux Unix socket needs write permission to connect. Open only
    # traversal on the directory, after the socket ACL has succeeded.
    ${lib.getExe' pkgs.acl "setfacl"} --set "u::rwx,u:$client_uid:-w-,g::---,o::---" -- ${socketPath}
    ${lib.getExe' pkgs.acl "setfacl"} --set "u::rwx,u:$client_uid:--x,g::---,o::---" -- ${runtimePath}
  '';
  clientAccess = lib.optionalAttrs (cfg.localClientUser != null) {
    ExecStartPost = toString grantClientAccess;
    RuntimeDirectoryPreserve = false;
  };
  coldStart = lib.optionalAttrs coldExport {
    # systemd reapplies RuntimeDirectoryMode between commands; grant the ACL last.
    ExecStartPost = [ "-+${coldHelper} publish" ]
      ++ lib.optional (cfg.localClientUser != null) (toString grantClientAccess);
  };
  configFile = (pkgs.formats.json { }).generate "openbao.hcl.json" settings;
  expectedUnit = localAccess // clientAccess // coldStart // sealAccess // coldStop // {
    DynamicUser = true;
    User = "openbao";
    Group = "openbao";
    StateDirectory = "openbao";
    StateDirectoryMode = "0700";
    RuntimeDirectory = "openbao";
    UMask = "0077";
    ExecStart = lib.escapeShellArgs [ (lib.getExe pkgs.openbao) "server" "-config" configFile ];
    ExecReload = "${lib.getExe' pkgs.coreutils "kill"} -SIGHUP $MAINPID";
  } // lib.optionalAttrs (cfg.localClientUser != null || staticSeal) {
    Type = "notify";
    PrivateUsers = "identity";
  };
  extraUnitDirectives = [
    "BindPaths"
    "BindReadOnlyPaths"
    "MountImages"
    "RootDirectory"
    "RootImage"
    "TemporaryFileSystem"
    "Environment"
    "EnvironmentFile"
    "PassEnvironment"
    "ImportCredential"
    "LoadCredential"
    "SetCredential"
    "SetCredentialEncrypted"
    "ExecCondition"
    "ExecStartPre"
    "ExecStop"
  ] ++ lib.optional (!coldExport) "ExecStopPost"
    ++ lib.optional (cfg.localClientUser == null && !coldExport) "ExecStartPost"
    ++ lib.optional (!staticSeal) "LoadCredentialEncrypted";
  unitEnvironment = config.systemd.globalEnvironment // unit.environment;
in
{
  options.loom.openbao.enable = lib.mkEnableOption "the private, Unix-socket-only LOOM OpenBao service";
  options.loom.openbao.localClientUser = lib.mkOption {
    type = lib.types.nullOr (lib.types.strMatching "[a-zA-Z_][a-zA-Z0-9_-]*");
    default = null;
    description = ''
      One existing local account that may connect to the Unix socket after
      operator initialization. OpenBao authentication is still required for
      protected API operations. The first start of a fresh static vault stays
      operator-only; restart it after initialization to grant socket access.
    '';
  };

  options.loom.openbao.staticSealKeyId = lib.mkOption {
    type = lib.types.nullOr (lib.types.strMatching "[a-z0-9][a-z0-9_-]{0,63}");
    default = null;
    description = ''
      Non-secret ID of the paired OpenBao static seal key. Set only for a
      fresh vault or recovery with the original seal. The key is loaded
      by systemd from the fixed encrypted service credential. The default
      uses Shamir. Keep an initialized vault on its original seal.
    '';
  };
  options.loom.openbao.nightlyColdExport = lib.mkEnableOption ''
    bounded cold export for the existing application-data Borg category.
    The existing Codex recovery wake queues one restart of a healthy static
    vault. A clean stop stages one sealed tar (at most 128 MiB); a healthy restart
    publishes it to /srv/loom/application-data/openbao-recovery/latest.tar.
    Failure leaves the prior point intact. This is not a storage snapshot
    and does briefly interrupt vault use. Only enable after approving the
    pause and verifying the wake precedes the existing Borg capture
  '';

  # Reject added configuration before the upstream module can serialize it.
  options.services.openbao.settings = lib.mkOption {
    apply =
      value:
      if !cfg.enable || value == settings then
        value
      else
        throw "loom.openbao requires the fixed local OpenBao settings.";
  };

  config = lib.mkIf cfg.enable {
    services.openbao = {
      enable = true;
      package = pkgs.openbao;
      inherit settings;
    };

    # Narrow the pinned NixOS unit's ordinary defaults and check the merged unit below.
    systemd.services.openbao.serviceConfig =
      lib.mapAttrs (_: lib.mkOverride 90) (localAccess // clientAccess // coldStart) // sealAccess // coldStop;
    systemd.services.loom-codex-recovery = lib.mkIf coldExport {
      serviceConfig.ExecStartPost = lib.mkAfter [ coldWake ];
    };

    assertions = [
      {
        assertion = !cfg.nightlyColdExport || canColdExport;
        message = "loom.openbao nightly cold export requires the static seal, existing Codex recovery wake, and mounted application-data archive root.";
      }
      {
        assertion = !coldExport
          || ((unit.serviceConfig.KillMode or "control-group") == "control-group"
            && (wakeUnit.Type or "") == "oneshot" && wakeUnit ? ExecStart
            && (config.systemd.timers.loom-codex-recovery.enable or false)
            && lib.elem coldWake (wakeUnit.ExecStartPost or [ ]));
        message = "loom.openbao nightly cold export requires control-group shutdown and the existing recovery wake hook.";
      }
      {
        assertion = openbao.enable && openbao.package == pkgs.openbao && openbao.extraArgs == [ ];
        message = "loom.openbao requires the pinned OpenBao service without extra arguments.";
      }
      {
        assertion =
          unit.enable
          && !unit.restartIfChanged
          && builtins.intersectAttrs expectedUnit unit.serviceConfig == expectedUnit;
        message = "loom.openbao requires the pinned OpenBao unit, private directories and Unix-only access.";
      }
      {
        assertion =
          lib.all (name: !builtins.hasAttr name unit.serviceConfig) extraUnitDirectives
          && removeAttrs unit.environment [ "PATH" ] == { }
          && lib.all (
            name: unitEnvironment.${name} == null || !(lib.hasPrefix "BAO_" name || lib.hasPrefix "VAULT_" name)
          ) (builtins.attrNames unitEnvironment);
        message = "loom.openbao forbids added unit mounts, environment, credentials and lifecycle commands.";
      }
    ];
  };
}

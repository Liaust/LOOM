{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.loom.agentgateway;
  package = pkgs.callPackage ../packages/agentgateway.nix { };
  hasRoute = cfg.managedReadRouteFile != null;
  configFile = if hasRoute then "%d/managed-read.json" else pkgs.writeText "loom-agentgateway.json" cfg.configText;
  emptyConfig = {
    config = {
      storage.mode = "readOnly";
      adminAddr = "127.0.0.1:15000";
      statsAddr = "127.0.0.1:15020";
      readinessAddr = "127.0.0.1:15021";
    };
    binds = [ ];
  };
  # v1.8.1 accepts environment overrides for its listener addresses. Give both
  # invocations the reviewed file and an empty environment.
  command = [
    (lib.getExe' pkgs.coreutils "env")
    "--ignore-environment"
    (lib.getExe package)
  ];
  configArgs = [ "-f" configFile ];
in
{
  options.loom.agentgateway = {
    enable = lib.mkEnableOption "the standalone LOOM agentgateway";
    managedReadRouteFile = lib.mkOption {
      type = lib.types.nullOr (lib.types.addCheck lib.types.str (value:
        !builtins.hasContext value && builtins.match "(/[A-Za-z0-9._-]+)+" value != null
        && builtins.match ".*/[.]{1,2}(/.*)?" value == null
        && value != "/nix/store" && !lib.hasPrefix "/nix/store/" value
      ));
      default = null;
      description = ''
        Local path to the protected JSON from the reviewed single-account
        route renderer. Systemd reads it for the manual unit. Null selects the
        empty configuration.
      '';
    };
    configText = lib.mkOption {
      type = lib.types.str;
      internal = true;
      readOnly = true;
      description = "Exact JSON written to the immutable empty gateway configuration file.";
    };
  };

  config = {
    loom.agentgateway.configText = builtins.toJSON emptyConfig;

    # Define a manual unit only. Its loopback belongs to its own network
    # namespace, including the admin, metrics and readiness listeners.
    systemd.services = lib.mkIf cfg.enable {
      loom-agentgateway = {
        description = "Standalone LOOM agentgateway";
        restartIfChanged = false;
        serviceConfig = {
          Type = "exec";
          ExecStartPre = lib.escapeShellArgs (command ++ [ "--validate-only" ] ++ configArgs);
          ExecStart = lib.escapeShellArgs (command ++ configArgs);
          Restart = "no";
          TimeoutStartSec = "30s";

          DynamicUser = true;
          User = "loom-agentgateway";
          Group = "loom-agentgateway";
          NoNewPrivileges = true;
          CapabilityBoundingSet = "";
          UMask = "0077";
          ProtectSystem = "strict";
          ProtectHome = true;
          PrivateTmp = true;
          PrivateDevices = true;

          PrivateNetwork = true;
          RestrictAddressFamilies = [ "AF_INET" ];
          RestrictNamespaces = true;

          # Route bindings are operator-owned data. Keep their contents out of
          # the Nix store and give both commands the same protected snapshot.
          LoadCredential = lib.mkIf hasRoute [ "managed-read.json:${cfg.managedReadRouteFile}" ];
        };
      };
    };
  };
}

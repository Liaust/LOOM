let
  nixpkgsSource = builtins.getEnv "NIXPKGS_SOURCE";
  nixpkgs =
    if nixpkgsSource == "" then
      throw "Set NIXPKGS_SOURCE to the local pinned nixpkgs source."
    else
      builtins.toPath nixpkgsSource;
  evaluate =
    extraModules:
    import (nixpkgs + "/nixos/lib/eval-config.nix") {
      system = "x86_64-linux";
      modules = [
        ../modules/loom-agentgateway.nix
        {
          boot.isContainer = true;
          system.stateVersion = "26.05";
        }
      ] ++ extraModules;
    };

  serviceName = "loom-agentgateway";
  enable = { loom.agentgateway.enable = true; };
  disabled = (evaluate [ ]).config;
  enabled = evaluate [ enable ];
  inherit (enabled) config pkgs;
  inherit (pkgs) lib;
  inherit (config.loom.agentgateway) configText;
  unit = config.systemd.services.${serviceName};
  unitLines = lib.splitString "\n" config.systemd.units."${serviceName}.service".text;
  settings = unit.serviceConfig;
  configFile = pkgs.writeText "loom-agentgateway.json" configText;
  executable = lib.getExe (pkgs.callPackage ../packages/agentgateway.nix { });
  expectedArgs = [ (lib.getExe' pkgs.coreutils "env") "--ignore-environment" executable ];
  repeatedConfig = (evaluate [
    enable
    { loom.agentgateway.configText = "{}"; }
  ]).config.loom.agentgateway.configText;
  routeFile = "/test-fixtures/loom/managed-read.json";
  withRoute = (evaluate [
    enable
    { loom.agentgateway.managedReadRouteFile = routeFile; }
  ]).config;
  explicitRouteUnit = withRoute.systemd.services.${serviceName};
  explicitRouteLines = lib.splitString "\n" withRoute.systemd.units."${serviceName}.service".text;
  routeArgs = [ "-f" "%d/managed-read.json" ];
  refusesRoutePath = value:
    !(builtins.tryEval ((evaluate [ enable { loom.agentgateway.managedReadRouteFile = value; } ])
      .config.systemd.services.${serviceName}.serviceConfig.ExecStart)).success;
  checks = {
    disabledByDefault =
      !disabled.loom.agentgateway.enable
      && !(disabled.systemd.services ? ${serviceName})
      && !(disabled.systemd.units ? "${serviceName}.service");
    enabledManually =
      unit.enable
      && unit.wantedBy == [ ]
      && unit.requiredBy == [ ]
      && unit.upheldBy == [ ]
      && !(config.systemd.sockets ? ${serviceName})
      && !unit.restartIfChanged
      && settings.Restart == "no";
    immutableInputForBothCommands =
      settings.ExecStartPre == lib.escapeShellArgs (expectedArgs ++ [ "--validate-only" "-f" configFile ])
      && settings.ExecStart == lib.escapeShellArgs (expectedArgs ++ [ "-f" configFile ])
      && lib.elem "ExecStartPre=${settings.ExecStartPre}" unitLines
      && lib.elem "ExecStart=${settings.ExecStart}" unitLines
      && !(settings ? LoadCredential)
      && !(builtins.tryEval repeatedConfig).success;
    loopbackOnlyInPrivateNamespace =
      settings.PrivateNetwork
      && settings.RestrictNamespaces
      && settings.RestrictAddressFamilies == [ "AF_INET" ]
      && lib.elem "PrivateNetwork=true" unitLines;
    dynamicUnprivilegedUser =
      settings.DynamicUser
      && settings.User == serviceName
      && settings.Group == serviceName
      && settings.NoNewPrivileges
      && settings.CapabilityBoundingSet == ""
      && !(config.users.users ? ${serviceName})
      && !(config.users.groups ? ${serviceName});
    protectedFilesystem =
      settings.ProtectSystem == "strict"
      && settings.ProtectHome
      && settings.PrivateTmp
      && settings.PrivateDevices
      && settings.UMask == "0077"
      && !(settings ? StateDirectory)
      && !(settings ? ReadWritePaths);
    readOnlyWithNoRoutes =
      builtins.getContext configText == { }
      && builtins.fromJSON configText == {
        config = {
          storage.mode = "readOnly";
          adminAddr = "127.0.0.1:15000";
          statsAddr = "127.0.0.1:15020";
          readinessAddr = "127.0.0.1:15021";
        };
        binds = [ ];
      };
    explicitRouteUsesPrivateConfigSnapshot =
      withRoute.loom.agentgateway.configText == configText
      && explicitRouteUnit.serviceConfig.LoadCredential == [ "managed-read.json:${routeFile}" ]
      && lib.elem "LoadCredential=managed-read.json:${routeFile}" explicitRouteLines
      && explicitRouteUnit.serviceConfig.ExecStartPre ==
        lib.escapeShellArgs (expectedArgs ++ [ "--validate-only" ] ++ routeArgs)
      && explicitRouteUnit.serviceConfig.ExecStart ==
        lib.escapeShellArgs (expectedArgs ++ routeArgs)
      && lib.elem "ExecStartPre=${explicitRouteUnit.serviceConfig.ExecStartPre}" explicitRouteLines
      && lib.elem "ExecStart=${explicitRouteUnit.serviceConfig.ExecStart}" explicitRouteLines
      && explicitRouteUnit.serviceConfig.PrivateNetwork
      && explicitRouteUnit.wantedBy == [ ]
      && builtins.all refusesRoutePath [ "relative.json" "/test-fixtures/../route.json" "/nix/store/example-route.json" ];
  };
in
{
  inherit configText;
  checks = builtins.mapAttrs (name: passed: if passed then true else throw "agentgateway service check failed: ${name}") checks;
}

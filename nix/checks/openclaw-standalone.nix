let
  nixpkgsSource = builtins.getEnv "NIXPKGS_SOURCE";
  nixpkgs =
    if nixpkgsSource == "" then
      throw "Set NIXPKGS_SOURCE to the local pinned nixpkgs source."
    else
      builtins.toPath nixpkgsSource;
  evaluate = enable: import (nixpkgs + "/nixos/lib/eval-config.nix") {
    system = "x86_64-linux";
    modules = [
      ../modules/loom-openclaw-standalone.nix
      {
        boot.isContainer = true;
        system.stateVersion = "26.05";
      }
    ] ++ (if enable then [ { loom.standaloneOpenclaw.enable = true; } ] else [ ]);
  };

  name = "loom-openclaw-v2";
  disabled = (evaluate false).config;
  enabled = evaluate true;
  inherit (enabled) config;
  inherit (enabled.pkgs) lib;
  unit = config.systemd.services.${name};
  settings = unit.serviceConfig;
  unitLines = lib.splitString "\n" config.systemd.units."${name}.service".text;
  gatewayDigest = "c2363b039994c1403366b236af4493517518df2c32783218fc8411c68658fb83";
  nodeDigest = "379a2d829d041ab291db86ee124787c9ed5b4865c5db890b5409da10c84dd751";
  launcherDigest = "91bb86b735a8804f7e713ce15c4a56b0f7d48b3bc055562f3bb16904fa84ad47";
  verifies = file: mode: digest:
    lib.hasInfix "require_artifact /var/lib/loom-v2-releases/${digest}/${file} ${mode} ${digest}" unit.script;

  checks = {
    disabledByDefault =
      !disabled.loom.standaloneOpenclaw.enable
      && !(disabled.systemd.services ? ${name})
      && !(disabled.systemd.units ? "${name}.service");
    optionalLateBoot =
      unit.enable
      && unit.wantedBy == [ "multi-user.target" ]
      && unit.after == [ "local-fs.target" "systemd-user-sessions.service" ]
      && unit.wants == [ ]
      && unit.requires == [ ]
      && unit.requiredBy == [ ]
      && !(config.systemd.sockets ? ${name})
      && !unit.restartIfChanged
      && lib.elem "X-RestartIfChanged=false" unitLines
      && settings.Slice == "system.slice"
      && settings.Type == "exec"
      && settings.Restart == "no";
    preservesIsolation =
      settings.DynamicUser
      && settings.PrivateNetwork
      && settings.RestrictAddressFamilies == [ "AF_UNIX" "AF_INET" "AF_INET6" "AF_NETLINK" ]
      && settings.PrivateTmp
      && settings.PrivateDevices
      && settings.ProtectSystem == "strict"
      && settings.ProtectHome
      && settings.ProtectKernelTunables
      && settings.ProtectKernelModules
      && settings.ProtectControlGroups
      && settings.ProtectProc == "invisible"
      && settings.NoNewPrivileges
      && settings.CapabilityBoundingSet == ""
      && settings.InaccessiblePaths == [ "-/srv/loom" "-/etc/loom" "-/var/lib/loom" "-/run/loom" ]
      && lib.elem "PrivateNetwork=true" unitLines
      && !(settings ? LoadCredential)
      && !(config.users.users ? ${name});
    dedicatedDirectoriesAndLimits =
      settings.StateDirectory == "loom-openclaw-v2-runtime"
      && settings.CacheDirectory == name
      && settings.RuntimeDirectory == name
      && settings.StateDirectoryMode == "0700"
      && settings.CacheDirectoryMode == "0700"
      && settings.RuntimeDirectoryMode == "0700"
      && settings.UMask == "0077"
      && settings.MemoryMax == "1536M"
      && settings.CPUQuota == "50%"
      && settings.TasksMax == 96
      && settings.Nice == 19
      && settings.IOWeight == 10
      && settings.LimitCORE == 0;
    frozenArtifactsAndPrivateStartup =
      builtins.hashFile "sha256" ../../modules/openclaw-gateway/start == launcherDigest
      && verifies "gateway.tgz" "444" gatewayDigest
      && verifies "node" "555" nodeDigest
      && verifies "start" "444" launcherDigest
      && lib.hasInfix "require_metadata \"$dir\" '0:755:directory'" unit.script
      && lib.hasInfix "sha256sum --check --status" unit.script
      && lib.hasInfix "24.24.0:3.54.1:3.54.1" unit.script
      && lib.hasInfix "app=/var/tmp/loom-openclaw-r005-app" unit.script
      && lib.hasInfix "exec env -i PATH=" unit.script;
  };
in
builtins.mapAttrs (name: passed: if passed then true else throw "OpenClaw boot unit check failed: ${name}") checks

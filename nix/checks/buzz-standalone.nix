let
  source = builtins.getEnv "NIXPKGS_SOURCE";
  nixpkgs =
    if source == "" then
      throw "Set NIXPKGS_SOURCE to the local pinned nixpkgs source."
    else
      builtins.toPath source;
  evaluate = extra: import (nixpkgs + "/nixos/lib/eval-config.nix") {
    system = "x86_64-linux";
    modules = [
      ../modules/loom-buzz-standalone.nix
      { boot.isContainer = true; system.stateVersion = "26.05"; }
    ] ++ extra;
  };
  name = "loom-buzz-v2";
  enable = { loom.standaloneBuzz.enable = true; };
  withOwner = ownerUid: { loom.standaloneBuzz = { enable = true; inherit ownerUid; }; };
  disabled = (evaluate [ ]).config;
  missingOwner = (evaluate [ enable ]).config;
  sampleUid = 23456;
  enabled = evaluate [ (withOwner sampleUid) ];
  inherit (enabled) config pkgs;
  inherit (pkgs) lib;
  unit = config.systemd.services.${name};
  settings = unit.serviceConfig;
  unitLines = lib.splitString "\n" config.systemd.units."${name}.service".text;
  context = builtins.getContext settings.ExecStart;
  podmanDerivations = builtins.attrNames (builtins.getContext (lib.getExe' pkgs.podman "podman"));
  invalidOwner = owner: !(builtins.tryEval ((evaluate [ (withOwner owner) ]).config.loom.standaloneBuzz.ownerUid)).success;
  checks = {
    disabledByDefault =
      !disabled.loom.standaloneBuzz.enable && !(disabled.systemd.units ? "${name}.service");
    requiresExistingOwner =
      lib.any (check: !check.assertion && check.message == "Standalone Buzz requires the existing R009 owner UID.")
        missingOwner.assertions
      && !(missingOwner.systemd.units ? "${name}.service")
      && lib.all invalidOwner [ 0 (-1) "23456" ]
      && settings.User == toString sampleUid;
    bootAndStop =
      unit.wantedBy == [ "multi-user.target" ]
      && lib.elem "systemd-user-sessions.service" unit.after
      && !unit.restartIfChanged && !unit.stopIfChanged
      && settings.Slice == "system.slice"
      && settings.KillMode == "mixed" && settings.TimeoutStopSec == 45 && settings.Restart == "no";
    exactPodmanClosure =
      pkgs.podman.version == "5.8.8"
      && lib.hasInfix (builtins.unsafeDiscardStringContext (lib.getExe' pkgs.podman "podman")) settings.ExecStart
      && podmanDerivations != [ ]
      && lib.all (drv: builtins.hasAttr drv context) podmanDerivations
      && lib.elem "ExecStart=${settings.ExecStart}" unitLines;
    privateStoreAndRootOnlyCheck =
      lib.hasPrefix "+" settings.ExecStartPre
      && lib.hasSuffix " ${toString sampleUid}" settings.ExecStartPre
      && lib.elem "ExecStartPre=${settings.ExecStartPre}" unitLines
      && settings.PrivateNetwork
      && settings.ProtectSystem == "strict"
      && settings.ProtectHome && settings.PrivateTmp
      && settings.ReadWritePaths == [ "/var/lib/loom-buzz-v2" ]
      && !(settings ? StateDirectory)
      && settings.RuntimeDirectory == name
      && settings.RuntimeDirectoryMode == "0700"
      && builtins.attrNames config.users.users == builtins.attrNames disabled.users.users;
    limits =
      settings.CPUQuota == "50%" && settings.MemoryMax == "1536M" && settings.TasksMax == 200;
  };
in
builtins.mapAttrs (name: ok: if ok then true else throw "Buzz standalone check failed: ${name}") checks

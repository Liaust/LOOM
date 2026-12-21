flake:
let
  inherit (flake.inputs.nixpkgs) lib;
  host = flake.nixosConfigurations.hardware-main.extendModules {
    # Keep evaluation independent of Hermes source preparation.
    modules = [ { loom.hermesPlatform.enable = lib.mkForce false; } ];
  };
  inherit (host) config;
  inherit (config.systemd) services;
  inherit (config.loom.service) applicationDataBackupRoot;
  caddy = config.services.caddy;
  archiveEnv = "LOOM_APPLICATION_DATA_BACKUP_ROOT=";
  builderPath = "/var/lib/loom/application-builds";
  legacyApplication = name: builtins.match "loom-(project-applications.*|project-application-directories.*|application@.*)" name != null;
  withBackupRoot = root: (host.extendModules {
    modules = [ { loom.service.applicationDataBackupRoot = lib.mkForce root; } ];
  }).config;
  noBackup = withBackupRoot "";
  forwarderRule = "-i wg0 -s 10.44.0.1/32 -d 10.44.0.2/32 -p tcp -m multiport --dports 80,443 -j nixos-fw-accept";
  check = name: passed: if passed then true else throw "Installer boot retirement check failed: ${name}";
in builtins.mapAttrs check {
  installerAbsent =
    !(host.options.loom ? projectApplications)
    && !(flake.nixosModules ? loom-project-applications)
    && !(lib.any legacyApplication (builtins.attrNames config.systemd.units))
    && !(config.environment.etc ? "loom/project-applications.json")
    && !(config.environment.etc ? "loom/project-applications-helper.json")
    && !(lib.any (lib.hasPrefix "LOOM_APPLICATION_BUILD_") (builtins.attrNames services.loomd.environment))
    && !(lib.elem builderPath services.loomd.serviceConfig.ReadWritePaths)
    && lib.elem "-${builderPath}" services.loomd.serviceConfig.InaccessiblePaths;
  backupAndNotes =
    applicationDataBackupRoot == "/srv/loom/application-data"
    && lib.hasInfix "${archiveEnv}${applicationDataBackupRoot}\n" config.environment.etc."loom/loom.env".text
    && lib.hasInfix "${archiveEnv}\n" noBackup.environment.etc."loom/loom.env".text
    && noBackup.systemd.services.loomd.serviceConfig.AmbientCapabilities == []
    && lib.all (name: let service = services.${name}; in
      service.serviceConfig.AmbientCapabilities == [ "CAP_DAC_READ_SEARCH" ]
      && lib.elem applicationDataBackupRoot service.unitConfig.RequiresMountsFor
      && lib.elem "srv-loom.mount" service.bindsTo
    ) [ "loomd" "loom-node-agent" ]
    && lib.any (result: !result.assertion && lib.hasPrefix "loom.service.applicationDataBackupRoot" result.message)
      (withBackupRoot "/").assertions;
  hostIngress =
    caddy.dataDir == "${applicationDataBackupRoot}/.caddy"
    && lib.hasInfix "default_bind 10.44.0.2" caddy.globalConfig
    && lib.hasInfix "storage file_system ${caddy.dataDir}/.local/share/caddy" caddy.globalConfig
    && !(lib.hasInfix "loom-project-applications-edge" caddy.extraConfig)
    && lib.any (site: lib.hasInfix "@workspace path /v1/workspace-client/*" site.extraConfig) (builtins.attrValues caddy.virtualHosts)
    && lib.hasInfix "iptables -I nixos-fw ${forwarderRule}" config.networking.firewall.extraCommands
    && lib.hasInfix "iptables -D nixos-fw ${forwarderRule}" config.networking.firewall.extraStopCommands
    && !(lib.elem 80 config.networking.firewall.allowedTCPPorts)
    && !(lib.elem 443 config.networking.firewall.allowedTCPPorts)
    && config.systemd.sockets.loom-goodnotes-private.socketConfig.ListenStream == "10.44.0.2:18081"
    && lib.all (unit: lib.elem unit services.caddy.requires && lib.elem unit services.caddy.after)
      [ "wireguard-wg0.service" "loom-application-data-directories.service" ]
    && services.caddy.unitConfig.RequiresMountsFor == [ applicationDataBackupRoot ]
    && services.loom-application-data-directories.unitConfig.RequiresMountsFor == [ applicationDataBackupRoot ]
    && lib.hasInfix "install -d -o root -g root -m 0711" services.loom-application-data-directories.script
    && lib.hasInfix "install -d -o caddy -g caddy -m 0700" services.loom-application-data-directories.script;
}

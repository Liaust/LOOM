{ config, lib, pkgs, ... }:

let
  cfg = config.loom.standaloneBuzz;
  state = "/var/lib/loom-buzz-v2";
  podman = lib.getExe' pkgs.podman "podman";
  containersConf = pkgs.writeText "loom-buzz-containers.conf" ''
    [engine]
    helper_binaries_dir = ["${pkgs.podman}/libexec/podman"]
  '';
  storageConf = pkgs.writeText "loom-buzz-storage.conf" ''
    [storage]
    driver = "overlay"
    graphroot = "${state}/overlay"
    rootless_storage_path = "${state}/overlay"
    runroot = "/run/loom-buzz-v2/layers"
  '';
  verify = pkgs.writeShellScript "loom-buzz-verify" ''
    exec ${pkgs.coreutils}/bin/env -i PATH=${lib.makeBinPath [ pkgs.coreutils pkgs.diffutils ]} \
      ${pkgs.bash}/bin/bash ${../../scripts/loom-buzz-continuity} verify "$@"
  '';
  restart = pkgs.writeShellScript "loom-buzz-restart" ''
    exec ${pkgs.coreutils}/bin/env -i RUNTIME_DIRECTORY="$RUNTIME_DIRECTORY" \
      PATH=${lib.makeBinPath [ pkgs.bash pkgs.coreutils pkgs.gnutar pkgs.gnugrep pkgs.jq pkgs.openssl ]}:/run/wrappers/bin \
      CONTAINERS_CONF=${containersConf} CONTAINERS_STORAGE_CONF=${storageConf} \
      ${pkgs.bash}/bin/bash ${../../modules/buzz-relay/restart} "$@"
  '';
in
{
  imports = [ ./loom-buzz-private-edge.nix ];
  options.loom.standaloneBuzz = {
    enable = lib.mkEnableOption "the restart-only unit for the isolated Buzz R009 relay";
    ownerUid = lib.mkOption {
      type = lib.types.nullOr lib.types.ints.positive;
      default = null;
      description = "UID of the existing R009 rootless Podman owner from private host configuration.";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = cfg.ownerUid != null;
        message = "Standalone Buzz requires the existing R009 owner UID.";
      }
      {
        assertion = pkgs.stdenv.hostPlatform.system == "x86_64-linux" && pkgs.podman.version == "5.8.8";
        message = "Standalone Buzz requires the pinned Linux x86_64 Podman 5.8.8 package.";
      }
    ];

    systemd.services.loom-buzz-v2 = lib.mkIf (cfg.ownerUid != null) {
      description = "Restart the existing isolated Buzz preview";
      after = [ "local-fs.target" "systemd-user-sessions.service" ];
      wantedBy = [ "multi-user.target" ];
      restartIfChanged = false;
      stopIfChanged = false;
      serviceConfig = {
        Type = "exec";
        Slice = "system.slice";
        User = toString cfg.ownerUid;
        # Root can read the retained sub-UID-owned data and root-only receipt.
        # Only the read-only verification step runs as root.
        ExecStartPre = "+${verify} ${toString cfg.ownerUid}";
        ExecStart = lib.escapeShellArgs [
          restart
          podman
          (lib.getExe' pkgs.conmon "conmon")
          (lib.getExe' pkgs.crun "crun")
        ];
        RuntimeDirectory = "loom-buzz-v2";
        RuntimeDirectoryMode = "0700";
        ReadWritePaths = [ state ];
        ProtectHome = true;
        ProtectSystem = "strict";
        PrivateNetwork = true;
        PrivateTmp = true;
        TemporaryFileSystem = "/dev/shm:rw,nosuid,nodev,noexec,size=32M,mode=1777";
        InaccessiblePaths = [ "-/srv/loom" "-/etc/loom" "-/var/lib/loom" "-/run/loom" ];
        UMask = "0077";
        CPUQuota = "50%";
        MemoryMax = "1536M";
        TasksMax = 200;
        Nice = 19;
        IOWeight = 10;
        LimitCORE = 0;
        KillMode = "mixed";
        TimeoutStopSec = 45;
        Restart = "no";
      };
    };
  };
}

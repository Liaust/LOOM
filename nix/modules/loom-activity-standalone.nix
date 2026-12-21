{ config, lib, pkgs, ... }:

let
  cfg = config.loom.standaloneActivity;
  root = "/var/lib/loom-v2-releases";
  artifact = "${root}/${cfg.sha256}";
  recorder = "${artifact}/loom-activity";
in
{
  options.loom.standaloneActivity = {
    enable = lib.mkEnableOption "the independently packaged host-only Activity recorder";
    privateServices = lib.mkEnableOption "CPU samples for the standalone OpenClaw and Buzz service groups";
    sha256 = lib.mkOption {
      type = lib.types.strMatching "[a-f0-9]{64}";
      description = "Digest of the reviewed, locally installed Linux recorder.";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = !(config.loom.service.activityObservation or false);
        message = "Only one Activity recorder may own the host counters.";
      }
      {
        assertion = pkgs.stdenv.hostPlatform.system == "x86_64-linux";
        message = "The standalone Activity artifact requires x86_64 Linux.";
      }
    ];

    users.groups.loom-activity-trends = { };
    systemd.services.loomd = lib.mkIf
      ((config.loom.enable or false) && (config.loom.service.enable or false)) {
        serviceConfig.SupplementaryGroups = [ "loom-activity-trends" ];
      };

    # Do not pull in any observed service or block a required boot unit.
    # This is the same unit name, cgroup and private state as the live preview.
    systemd.services.loom-activity-v2 = {
      description = "Local host and service CPU history";
      wantedBy = [ "multi-user.target" ];
      restartIfChanged = false;
      startLimitIntervalSec = 300;
      startLimitBurst = 2;
      environment = {
        GOMAXPROCS = "1";
        GOMEMLIMIT = "64MiB";
      } // lib.optionalAttrs cfg.privateServices {
        LOOM_ACTIVITY_PRIVATE_SERVICES = "1";
      };
      path = [ pkgs.coreutils pkgs.systemd ];
      script = ''
        set -euo pipefail
        export LC_ALL=C
        [[ $(stat -c '%u:%a:%F' ${root}) == '0:755:directory' ]]
        [[ $(stat -c '%u:%a:%F' ${artifact}) == '0:755:directory' ]]
        [[ $(stat -c '%u:%a:%F' ${recorder}) == '0:555:regular file' ]]
        [[ $(sha256sum ${recorder} | cut -d' ' -f1) == ${cfg.sha256} ]]
        node=$(cat "$CREDENTIALS_DIRECTORY/node-id")
        [[ $node =~ ^node_[0-9A-Z]{26}$ ]]
        export LOOM_ACTIVITY_NODE_ID="$node"
        exec ${recorder}
      '';
      serviceConfig = {
        Type = "exec";
        DynamicUser = true;
        LoadCredential = "node-id:${root}/activity-node-id";
        StateDirectory = "loom-activity-v2";
        StateDirectoryMode = "0700";
        RuntimeDirectory = [ "loom-activity-v2" "loom-activity-trends" ];
        SupplementaryGroups = [ "loom-activity-trends" ];
        RuntimeDirectoryMode = "0700";
        UMask = "0077";
        ProtectSystem = "strict";
        ProtectHome = true;
        NoNewPrivileges = true;
        PrivateNetwork = true;
        RestrictAddressFamilies = [ "AF_UNIX" ];
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = true;
        CapabilityBoundingSet = "";
        InaccessiblePaths = [ "-/srv/loom" "-/etc/loom" "-/var/lib/loom" ];
        MemoryMax = "128M";
        # A two-second read needs more than 100 ms of CPU on a busy history.
        # Bound bursts, while keeping the collector behind interactive work.
        CPUQuota = "35%";
        CPUWeight = 10;
        IOWeight = 10;
        TasksMax = 24;
        Nice = 15;
        Restart = "on-failure";
        RestartSec = "30s";
      };
    };
  };
}

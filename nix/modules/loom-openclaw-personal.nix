{ config, lib, pkgs, ... }:
let
  src = ../../modules/openclaw-gateway/herdr;
  # Keep the logical path used by existing workspaces and session files.
  nativeEnvironment = config.loom.standaloneOpenclaw.personalEnvironment;
  home = nativeEnvironment.OPENCLAW_HOME;
  access = "/var/lib/loom-oc-herdr";
  recoveryEnabled = config.loom.standaloneOpenclaw.recoveryEnable;
  recoveryMount = "/srv/loom";
  recovery = "/srv/loom/application-data/openclaw-recovery";
  runtime = config.loom.standaloneOpenclaw.runtime;
  cli = "${runtime}/bin/openclaw";
  # The pinned OpenClaw release ships this provider separately. No npm
  # installation at startup, API key, or paid fallback.
  parallelArchive = pkgs.fetchurl {
    url = "https://registry.npmjs.org/@openclaw/parallel-plugin/-/parallel-plugin-2026.12.12.tgz";
    hash = "sha512-slj/YqsJvWbY/WeEOAlBtmKbZkVgq7A5FiB9L1mf9R3LJs/B9/Q2Innn7pCNDM0FiY2wQ1ebP7TXb87ZvXykFQ==";
  };
  parallel = pkgs.runCommand "openclaw-parallel-2026.12.12" { } ''
    mkdir -p "$out/node_modules"
    tar -xzf ${parallelArchive} -C "$out" --strip-components=1 --no-same-owner
    ln -s ${runtime}/node_modules/openclaw "$out/node_modules/openclaw"
    test -s "$out/dist/index.js"
    ${pkgs.jq}/bin/jq -e '.name=="@openclaw/parallel-plugin" and .version=="2026.12.12"' "$out/package.json" >/dev/null
  '';
  loom = config.loom.service.cliPackage;
in {
  imports = [ ./loom-openclaw-client.nix ];

  options.loom.standaloneOpenclaw.recoveryEnable =
    lib.mkEnableOption "private native OpenClaw capture for the existing encrypted Borg archive";

  config = lib.mkIf config.loom.standaloneOpenclaw.enable {
    # Keep the older preview module available for frozen releases, but
    # installing Personal replaces its boot-time gateway.
    systemd.services.loom-openclaw-v2.enable = false;

    environment.etc."loom-herdr/openclaw-skill.md".source = src + "/SKILL.md";
    environment.etc."loom-herdr/openclaw-researcher.md".source = src + "/researcher.md";
    environment.etc."loom-herdr/parallel".source = parallel;
    environment.etc."loom-herdr/skills".source = "${loom}/share/loom/ai-loom-pack/skills";
    environment.etc."loom-herdr/gateway.seed.json".source = src + "/gateway.json";

    # Share the existing pre-Borg wake, not a timer or a success condition.
    # Losing either native export must not suppress the other.
    assertions = lib.optional recoveryEnabled {
      assertion = config.loom.codexRuntime.recoveryEnable;
      message = "OpenClaw recovery requires the existing nightly Codex recovery timer.";
    };
    systemd.services.loom-codex-recovery = lib.mkIf recoveryEnabled {
      wants = [ "loom-openclaw-recovery.service" ];
    };
    # ReadWritePaths bind-mounts the leaf inside the exporter. Check the
    # actual disk and prepare the directory before entering that namespace.
    systemd.services.loom-openclaw-recovery-directory = lib.mkIf recoveryEnabled {
      description = "Prepare the private OpenClaw recovery directory";
      after = [ "loom-application-data-directories.service" ];
      restartIfChanged = false;
      unitConfig = {
        RequiresMountsFor = [ recoveryMount ];
        AssertPathIsMountPoint = recoveryMount;
      };
      serviceConfig = {
        Type = "oneshot";
        UMask = "0077";
        ExecStart = "${pkgs.coreutils}/bin/env PATH=${pkgs.acl}/bin ${pkgs.python3}/bin/python3 ${../../scripts/loom-recovery-directory.py} ${recoveryMount} agents agents ${recovery}";
      };
    };
    systemd.services.loom-openclaw-recovery = lib.mkIf recoveryEnabled {
      description = "Verified private OpenClaw state for the existing encrypted Borg archive";
      requires = [ "loom-openclaw-recovery-directory.service" ];
      after = [ "loom-codex-recovery.service" "loom-openclaw-recovery-directory.service" ];
      restartIfChanged = false;
      unitConfig = {
        RequiresMountsFor = [ recovery home ];
        AssertPathIsMountPoint = recoveryMount;
      };
      path = with pkgs; [ coreutils jq ];
      environment = nativeEnvironment // { HOME = home; };
      serviceConfig = {
        Type = "oneshot";
        User = "agents";
        Group = "agents";
        WorkingDirectory = home;
        RuntimeDirectory = "loom-openclaw-recovery";
        RuntimeDirectoryMode = "0700";
        UMask = "0077";
        ExecStart = "${pkgs.bash}/bin/bash ${../../modules/openclaw-gateway/recovery.sh} ${runtime} ${recovery}";
        PrivateNetwork = true;
        PrivateTmp = true;
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        ReadWritePaths = [ recovery ];
        LimitCORE = 0;
        TimeoutStartSec = 300;
      };
    };

    systemd.services.loom-openclaw-personal = {
      description = "Personal OpenClaw gateway (local, no channel adapters)";
      after = [ "network.target" ];
      wantedBy = [ "multi-user.target" ];
      restartIfChanged = false;
      unitConfig = {
        ConditionPathExists = "${access}/enabled";
        StartLimitIntervalSec = 180;
        StartLimitBurst = 3;
      };
      path = [ runtime loom ] ++ (with pkgs; [ bash coreutils findutils git jq python3 ripgrep util-linux ]);
      environment = nativeEnvironment // {
        HOME = home;
        LC_ALL = "C.UTF-8";
        XDG_CACHE_HOME = "${home}/.cache";
        NODE_COMPILE_CACHE = "${home}/.cache/node";
      };
      script = ''
        set -euo pipefail
        # The operator prepares the same logical path as a real directory
        # while the old writer is stopped. Startup never migrates state.
        if [[ $(stat -c '%u:%a:%F' -- "$HOME") != "$EUID:700:directory" ||
              ! -d $OPENCLAW_STATE_DIR || -L $OPENCLAW_STATE_DIR ]]; then
          echo 'OpenClaw state handover or initial setup is required' >&2
          exit 1
        fi
        exec 9>>"$HOME/.account.lock"
        flock -n 9 || { echo 'OpenClaw account already in use' >&2; exit 1; }
        test "$(stat -c '%u:%a:%h:%F' -- "$OPENCLAW_CONFIG_PATH")" = "$EUID:600:1:regular file"
        # Keep the existing service enrollment across config and release changes.
        OPENCLAW_GATEWAY_TOKEN=$(< "$CREDENTIALS_DIRECTORY/gateway")
        [[ $OPENCLAW_GATEWAY_TOKEN =~ ^[0-9a-f]{64}$ ]]
        export OPENCLAW_GATEWAY_TOKEN
        exec ${cli} gateway run --bind loopback --port 18891 --auth token --tailscale off
      '';
      serviceConfig = {
        User = "agents";
        Group = "agents";
        WorkingDirectory = home;
        LoadCredential = "gateway:${access}/gateway";
        UMask = "0077";
        NoNewPrivileges = true;
        PrivateTmp = true;
        PrivateDevices = true;
        # Project access follows the agents account's ordinary permissions.
        ProtectSystem = "full";
        ProtectKernelTunables = true;
        ProtectControlGroups = true;
        CapabilityBoundingSet = "";
        RestrictAddressFamilies = [ "AF_UNIX" "AF_INET" "AF_INET6" "AF_NETLINK" ];
        Nice = 5;
        CPUQuota = "200%";
        TasksMax = 192;
        MemoryMax = "3584M";
        LimitCORE = 0;
        Restart = "on-failure";
        RestartSec = 10;
        TimeoutStopSec = 90;
      };
    };
  };
}

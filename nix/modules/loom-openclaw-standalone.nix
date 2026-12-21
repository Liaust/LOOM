{ config, lib, pkgs, ... }:

let
  releaseRoot = "/var/lib/loom-v2-releases";
  gatewayDigest = "c2363b039994c1403366b236af4493517518df2c32783218fc8411c68658fb83";
  nodeDigest = "379a2d829d041ab291db86ee124787c9ed5b4865c5db890b5409da10c84dd751";
  launcherDigest = "91bb86b735a8804f7e713ce15c4a56b0f7d48b3bc055562f3bb16904fa84ad47";
  gateway = "${releaseRoot}/${gatewayDigest}/gateway.tgz";
  node = "${releaseRoot}/${nodeDigest}/node";
  launcher = "${releaseRoot}/${launcherDigest}/start";
  tools = with pkgs; [ bash coreutils curl gzip gnutar jq openssl ];
in
{
  options.loom.standaloneOpenclaw.enable = lib.mkEnableOption "the isolated OpenClaw Gateway boot unit";

  config = lib.mkIf config.loom.standaloneOpenclaw.enable {
    assertions = [
      {
        assertion = pkgs.stdenv.hostPlatform.system == "x86_64-linux";
        message = "The R005 OpenClaw Gateway artifacts require x86_64 Linux.";
      }
    ];

    systemd.services.loom-openclaw-v2 = {
      description = "Isolated OpenClaw Gateway";
      wantedBy = [ "multi-user.target" ];
      after = [ "local-fs.target" "systemd-user-sessions.service" ];
      restartIfChanged = false;
      path = tools;

      script = ''
        set -euo pipefail
        export LC_ALL=C

        require_metadata() {
          local actual
          if ! actual=$(stat -c '%u:%a:%F' -- "$1") || [[ $actual != "$2" ]]; then
            printf 'Unexpected OpenClaw artifact metadata at %s\n' "$1" >&2
            exit 1
          fi
        }

        require_artifact() {
          require_metadata "$1" "0:$2:regular file"
          if ! sha256sum --check --status <<< "$3  $1"; then
            printf 'OpenClaw artifact failed SHA-256 verification at %s\n' "$1" >&2
            exit 1
          fi
        }

        for dir in / /var /var/lib ${releaseRoot} \
          ${releaseRoot}/${gatewayDigest} ${releaseRoot}/${nodeDigest} ${releaseRoot}/${launcherDigest}; do
          require_metadata "$dir" '0:755:directory'
        done
        require_artifact ${gateway} 444 ${gatewayDigest}
        require_artifact ${node} 555 ${nodeDigest}
        require_artifact ${launcher} 444 ${launcherDigest}

        probe='const db = new (require("node:sqlite").DatabaseSync)(":memory:");
          console.log([process.versions.node, process.versions.sqlite, db.prepare("SELECT sqlite_version() AS v").get().v].join(":"));'
        if ! runtime=$(env -i ${node} -e "$probe") || [[ $runtime != 24.24.0:3.54.1:3.54.1 ]]; then
          echo 'The R005 Node and SQLite runtime probe failed' >&2
          exit 1
        fi

        # PrivateTmp gives each service start one scratch tree with service-lifetime cleanup.
        # Keep the application tree outside /run so it does not fill the runtime tmpfs.
        app=/var/tmp/loom-openclaw-r005-app
        mkdir -m 0700 -- "$app"
        cd "$app"
        env -i PATH="${lib.makeBinPath [ pkgs.gnutar pkgs.gzip ]}" \
          tar -xzf ${gateway} --no-same-owner --no-same-permissions

        # The frozen launcher publishes startup.json only after native authenticated health.
        exec env -i PATH="${lib.makeBinPath tools}:${releaseRoot}/${nodeDigest}" \
          STATE_DIRECTORY="$STATE_DIRECTORY" CACHE_DIRECTORY="$CACHE_DIRECTORY" \
          RUNTIME_DIRECTORY="$RUNTIME_DIRECTORY" ${pkgs.bash}/bin/bash ${launcher}
      '';

      serviceConfig = {
        Type = "exec";
        Slice = "system.slice";
        DynamicUser = true;
        StateDirectory = "loom-openclaw-v2-runtime";
        CacheDirectory = "loom-openclaw-v2";
        RuntimeDirectory = "loom-openclaw-v2";
        StateDirectoryMode = "0700";
        CacheDirectoryMode = "0700";
        RuntimeDirectoryMode = "0700";
        UMask = "0077";
        ProtectSystem = "strict";
        ProtectHome = true;
        NoNewPrivileges = true;
        PrivateNetwork = true;
        RestrictAddressFamilies = [ "AF_UNIX" "AF_INET" "AF_INET6" "AF_NETLINK" ];
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = true;
        ProtectProc = "invisible";
        CapabilityBoundingSet = "";
        InaccessiblePaths = [ "-/srv/loom" "-/etc/loom" "-/var/lib/loom" "-/run/loom" ];
        # The transient R005 unit approached 1 GiB during startup.
        MemoryMax = "1536M";
        CPUQuota = "50%";
        TasksMax = 96;
        Nice = 19;
        IOWeight = 10;
        LimitCORE = 0;
        Restart = "no";
        TimeoutStopSec = "30s";
      };
    };
  };
}

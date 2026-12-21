{ config, lib, pkgs, replaceLegacy ? false }:
let
  cfg = config.loom.notesWorkspace;
  retiredInventory = cfg.recovery.retiredInventory or null;
  scheduledPackage = config.loom.service.enable && (config.loom.service.nativeProtection or false) && config.loom.nodeRole == "main";
  recoveryTimeoutSeconds = 2700;
  switchLock = "/run/nixos/switch-to-configuration.lock";
  recoveryMount = "/srv/loom";
  staging = "${recoveryMount}/.notes-recovery-staging";
  destination = "${recoveryMount}/application-data/notes-recovery";
  heldStaging = "${recoveryMount}/application-data/notes-recovery-held";
  prepare = "${pkgs.util-linux}/bin/flock --shared --no-fork ${switchLock} ${pkgs.python3}/bin/python3 ${../../scripts/loom-recovery-directory.py}";
  # Resolve the recovery program and its settings after acquiring the lock:
  # the calendar may have queued this job before systemd reloaded the units.
  recovery = "${pkgs.util-linux}/bin/flock --shared --no-fork ${switchLock} /etc/loom/notes-recovery";
  configPath = "/etc/loom/notes-recovery.json";
  recoveryConfig = pkgs.writeText "loom-notes-recovery.json" (builtins.toJSON ({
    runtime_config = cfg.runtimeConfigPath;
    cloud_config = config.loom.cloud.configPath;
    state_dir = cfg.stateDir;
    enrollment_inventory = "${cfg.stateDir}/enrollment.json";
    collections = cfg.recovery.collections;
    source_writers = cfg.recovery.sourceWriters;
    couch_dir = "/var/lib/couchdb";
    secrets_dir = "/var/lib/loom-notes-workspace-secrets";
    database = config.loom.postgres.database;
    operational_root = "${config.loom.dataDir}/backups/operational";
    capture_format = cfg.recovery.captureFormat;
    service_timeout_seconds = recoveryTimeoutSeconds;
    capacity = {
      mode = cfg.recovery.capacity.mode;
      operational_budget_bytes = cfg.recovery.capacity.operationalBudgetGiB * 1024 * 1024 * 1024;
      notes_budget_bytes = cfg.recovery.capacity.notesBudgetGiB * 1024 * 1024 * 1024;
      operational_free_floor_bytes = cfg.recovery.capacity.operationalFreeFloorGiB * 1024 * 1024 * 1024;
      notes_free_floor_bytes = cfg.recovery.capacity.notesFreeFloorGiB * 1024 * 1024 * 1024;
      max_pending = cfg.recovery.capacity.maxPending;
    };
    inherit destination staging;
    held_staging = heldStaging;
    loom = "${config.loom.service.cliPackage}/bin/loom";
    client = cfg.recovery.client;
    client_script = "${../../scripts/loom-notes-client-snapshot.py}";
  } // lib.optionalAttrs (retiredInventory != null) {
    retired_inventory = retiredInventory;
  }));
  program = pkgs.writeScript "loom-notes-recovery" ''
    #!${pkgs.python3}/bin/python3
    ${builtins.readFile ../../scripts/loom-notes-recovery.py}
  '';
  serviceConfig = {
    ExecStartPre = [
      "${pkgs.coreutils}/bin/mkdir -p /run/nixos"
      "${prepare} ${recoveryMount} root root ${staging} ${heldStaging}"
      "${prepare} --reader loom ${recoveryMount} root root ${destination}"
    ];
    # Includes the switch wait and leaves headroom before the next backup.
    TimeoutStartSec = recoveryTimeoutSeconds;
    ExecStart = "${recovery} ${configPath}${lib.optionalString scheduledPackage " --scheduled"}";
    # Cleanup runs after the capture cgroup exits, including timeout/SIGKILL.
    ExecStopPost = "${recovery} --cleanup ${configPath}";
  };
in {
  environment.etc."loom/notes-recovery".source = program;
  environment.etc."loom/notes-recovery.json" = {
    source = recoveryConfig;
    mode = "0600";
  };
  # On the first switch the old generation's recovery job does not yet
  # participate in the NixOS lock. Do not interrupt an old active job.
  system.preSwitchChecks.loomNotesRecovery = ''
    case "$2" in
      switch|test)
        if [ ! -x /etc/loom/notes-recovery ]; then
          state=$(${pkgs.systemd}/bin/systemctl show --property=ActiveState --value loom-notes-recovery.service)
          case "$state" in
            inactive|failed) ;;
            *) echo "Wait for the existing Notes recovery run before switching." >&2; exit 1 ;;
          esac
          for receipt in ${lib.escapeShellArg cfg.stateDir}/recovery.request ${lib.escapeShellArg cfg.stateDir}/recovery.writers.json; do
            if [ -e "$receipt" ] || [ -L "$receipt" ]; then
              echo "Resolve the existing Notes recovery pause before switching." >&2
              exit 1
            fi
          done
        fi
        ;;
    esac
  '';
  systemd.services.loom-notes-recovery = {
    after = [ "loomd.service" ] ++ lib.optional (retiredInventory == null) "couchdb.service"
      ++ lib.optionals scheduledPackage [
        "loom-openclaw-recovery.service" "loom-codex-recovery.service" "loom-hermes-native-recovery.service"
        "loom-morathustra-recovery-publish.service" "loom-mina-recovery-publish.service"
      ]
      ++ [ "systemd-tmpfiles-setup.service" "loom-application-data-directories.service" ];
    restartIfChanged = false;
    environment.PYTHONTZPATH = lib.mkIf scheduledPackage "${pkgs.tzdata}/share/zoneinfo";
    unitConfig.AssertPathIsMountPoint = recoveryMount;
    unitConfig.RequiresMountsFor = [ cfg.stateDir "${config.loom.dataDir}/backups/operational" "/srv/loom/application-data" ]
      ++ lib.optionals (retiredInventory != null) [ "/var/lib/couchdb" "/var/lib/loom-notes-workspace-secrets" ];
    # A private upgrade keeps the host's older Notes module for every other
    # setting. Remove its start dependency and replace only its commands.
    requires = lib.mkIf replaceLegacy (lib.mkForce []);
    serviceConfig = if replaceLegacy then lib.mapAttrs (_: lib.mkForce) serviceConfig else serviceConfig;
  };
  systemd.timers.loom-notes-recovery.timerConfig.OnCalendar = lib.mkIf scheduledPackage
    (lib.mkForce "*-*-* 03:00:00 Europe/Amsterdam");
}

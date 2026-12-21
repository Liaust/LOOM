{ config, lib, ... }:

let
  serviceCfg = config.loom.service;
  notesOwnsPackage = config.loom.notesWorkspace.recovery.enable or false;
  protectionUnit = action: timeout: {
    description = "Run the scheduled Main protection ${action}";
    after = [ "loomd.service" ] ++ lib.optional (action == "archive")
      (if notesOwnsPackage then "loom-notes-recovery.service" else "loom-protection-package.service");
    requisite = [ "loomd.service" ];
    inherit (config.systemd.services.loomd) path;
    # NixOS derives PATH for each unit from path; inheriting both defines it twice.
    environment = builtins.removeAttrs config.systemd.services.loomd.environment [ "PATH" ];
    # Retained Main generations do not set every optional hardening directive.
    serviceConfig = lib.filterAttrs (name: _: builtins.elem name [
      "User" "Group" "WorkingDirectory" "Environment" "EnvironmentFile" "UMask"
      "NoNewPrivileges" "PrivateTmp" "ProtectSystem" "ProtectHome" "RestrictSUIDSGID"
      "LockPersonality" "SystemCallArchitectures" "AmbientCapabilities" "InaccessiblePaths"
      "ReadWritePaths"
    ]) config.systemd.services.loomd.serviceConfig // {
      Type = "oneshot";
      ExecStart = "${serviceCfg.package}/bin/loomd protect ${action}";
      TimeoutStartSec = timeout;
    };
  };
  protectionTimer = slot: {
    wantedBy = [ "timers.target" ];
    timerConfig = {
      OnCalendar = "*-*-* ${slot}:00 Europe/Amsterdam";
      Persistent = true;
    };
  };
in
{
  options.loom.service.nativeProtection =
    lib.mkEnableOption "Main-owned protection timers after draining the former worker triggers";

  config = lib.mkIf (serviceCfg.enable && serviceCfg.nativeProtection && config.loom.nodeRole == "main") {
    systemd.services.loomd.environment.LOOM_NATIVE_PROTECTION = "true";
    systemd.services.loomd.environment.LOOM_NOTES_OWNS_PROTECTION_PACKAGE = lib.mkIf notesOwnsPackage "true";
    systemd.services.loom-protection-package = protectionUnit "package" "32min";
    systemd.services.loom-protection-archive = protectionUnit "archive" "3h5min";
    systemd.timers.loom-protection-package = lib.mkIf (!notesOwnsPackage) (protectionTimer "03:00");
    systemd.timers.loom-protection-archive = protectionTimer "03:15";
  };
}

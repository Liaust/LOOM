{ nixpkgs ? <nixpkgs> }:

let
  evaluate = enabled: integrated: privateServices: (import (nixpkgs + "/nixos/lib/eval-config.nix") {
    system = "x86_64-linux";
    modules = [
      ../modules/loom-activity-standalone.nix
      ({ lib, ... }: {
        options.loom.service.activityObservation = lib.mkEnableOption "integrated recording";
        config = {
          system.stateVersion = "26.05";
          loom.service.activityObservation = integrated;
          loom.standaloneActivity = lib.mkIf enabled {
            enable = true;
            inherit privateServices;
            sha256 = "b907eef35d83c1d1b0db8accc44fbd07950907e9877cd7636d80a85a3cce370d";
          };
        };
      })
    ];
  }).config;
  off = evaluate false false false;
  enabled = evaluate true false false;
  extended = (evaluate true false true).systemd.services.loom-activity-v2;
  unit = enabled.systemd.services.loom-activity-v2;
  svc = unit.serviceConfig;
  conflicts = config: builtins.any (a:
    !a.assertion && a.message == "Only one Activity recorder may own the host counters."
  ) config.assertions;
in
assert !(off.systemd.services ? loom-activity-v2);
assert !conflicts enabled;
assert conflicts (evaluate true true false);
assert conflicts (evaluate true true true);
assert !(unit.environment ? LOOM_ACTIVITY_PRIVATE_SERVICES);
assert extended.environment.LOOM_ACTIVITY_PRIVATE_SERVICES == "1";
assert extended.requires == [ ] && extended.wants == [ ];
assert extended.serviceConfig.StateDirectory == svc.StateDirectory;
assert unit.wantedBy == [ "multi-user.target" ];
assert unit.requires == [ ] && unit.wants == [ ];
assert svc.DynamicUser && svc.PrivateNetwork && svc.NoNewPrivileges;
assert svc.RestrictAddressFamilies == [ "AF_UNIX" ];
assert svc.StateDirectory == "loom-activity-v2" && svc.RuntimeDirectory == svc.StateDirectory;
assert svc.LoadCredential == "node-id:/var/lib/loom-v2-releases/activity-node-id";
assert svc.MemoryMax == "128M" && svc.CPUQuota == "35%";
assert svc.CPUWeight == 10 && svc.IOWeight == 10;
assert unit.startLimitBurst == 2 && unit.startLimitIntervalSec == 300;
assert builtins.stringLength enabled.systemd.units."loom-activity-v2.service".text > 0;
"standalone Activity: disabled by default, bounded, one owner"

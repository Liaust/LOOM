flake:
let
  inherit (flake.inputs.nixpkgs) lib;
  host = flake.nixosConfigurations.hardware-main.extendModules {
    # Avoid Hermes source preparation when evaluating the host on the Mac.
    modules = [ { loom.hermesPlatform.enable = lib.mkForce false; } ];
  };
  inherit (host) config;
  inherit (config.systemd) services timers units;
  notes = services.loom-notes-recovery;
  timer = timers.loom-notes-recovery;
  recoveryJSON = c: toString c.environment.etc."loom/notes-recovery.json".source;
  openclawHost = (host.extendModules {
    modules = [ {
      imports = [ ../modules/loom-openclaw-standalone.nix ../modules/loom-openclaw-personal.nix ];
      loom.standaloneOpenclaw.enable = true;
      loom.standaloneOpenclaw.recoveryEnable = true;
      loom.codexRuntime.recoveryEnable = true;
    } ];
  }).config;
  openclaw = openclawHost.systemd.services.loom-openclaw-recovery;
  prep = openclawHost.systemd.services.loom-openclaw-recovery-directory;
  main = flake.nixosConfigurations.hardware-main;
  hermesHost = main.extendModules {
    # Check the real unit with a fixture package to avoid building Hermes source.
    specialArgs.self = flake // {
      packages = flake.packages // {
        x86_64-linux = flake.packages.x86_64-linux // {
          hermes-native-agent = main.pkgs.hello // {
            hermesVenv = main.pkgs.python3;
            upstreamRevision = "fixture";
          };
        };
      };
    };
  };
  hermes = hermesHost.config.systemd.services.loom-hermes-native-recovery;
  hasRuleFor = c: path: lib.any (lib.hasInfix " ${path} ") c.systemd.tmpfiles.rules;
  lock = "--shared --no-fork /run/nixos/switch-to-configuration.lock /etc/loom/notes-recovery";
  noRecovery = (host.extendModules {
    modules = [ { loom.notesWorkspace.recovery.enable = lib.mkForce false; } ];
  }).config;
  retiredConfig = worker: inventory: (host.extendModules {
    modules = [ {
      loom.notesWorkspace = {
        enable = lib.mkForce worker;
        couchDB.enable = lib.mkForce false;
        recovery.retiredInventory = inventory;
      };
    } ];
  }).config;
  pinned = { path = "/etc/loom/fixture-recovery-data.json"; sha256 = lib.concatStrings (lib.replicate 64 "a"); };
  retired = retiredConfig false pinned;
  recoveryAdmitted = c: (lib.findFirst (a: lib.hasPrefix "Notes recovery requires active delivery" a.message)
    (throw "Missing recovery assertion") c.assertions).assertion;
  check = name: passed: if passed then true else throw "Service recovery check failed: ${name}";
in builtins.mapAttrs check {
  calendar =
    timer.timerConfig == { OnCalendar = "*-*-* 02:00:00 Europe/Amsterdam"; Persistent = false; }
    && timer.wantedBy == [ "timers.target" ] && notes.wantedBy == []
    && !(noRecovery.systemd.timers ? loom-notes-recovery)
    && !(noRecovery.systemd.services ? loom-notes-recovery);
  switchInterlock =
    lib.hasInfix "X-RestartIfChanged=false" units."loom-notes-recovery.service".text
    && lib.hasSuffix "mkdir -p /run/nixos" (builtins.head notes.serviceConfig.ExecStartPre)
    && lib.hasSuffix "${lock} /etc/loom/notes-recovery.json" notes.serviceConfig.ExecStart
    && lib.hasSuffix "${lock} --cleanup /etc/loom/notes-recovery.json" notes.serviceConfig.ExecStopPost
    && config.environment.etc."loom/notes-recovery".enable
    && config.environment.etc."loom/notes-recovery.json".mode == "0600";
  dependencyAndRetryPolicy =
    notes.serviceConfig.Type == "oneshot" && notes.serviceConfig.Restart == "no"
    && notes.serviceConfig.TimeoutStartSec == 2700
    && lib.all (name: lib.elem name notes.after && !(lib.elem name notes.requires))
      [ "loomd.service" "couchdb.service" ]
    && lib.elem "/srv/loom/application-data" notes.unitConfig.RequiresMountsFor
    && lib.all (name: let unit = services.${name}; in
      unit.serviceConfig.Restart == "on-failure" && unit.startLimitBurst == 5
      && unit.startLimitIntervalSec == 60 && lib.elem "srv-loom.mount" unit.bindsTo
    ) [ "loomd" "loom-node-agent" ];
  bootOrder =
    lib.all (name: lib.hasInfix "After=loom-early-boot-delay.service" config.boot.initrd.systemd.units.${name}.text)
      [ "systemd-fsck-root.service" "sysroot.mount" "sysroot-srv-loom.mount" ]
    && config.boot.initrd.systemd.services.loom-early-boot-delay.serviceConfig.TimeoutStartSec == "150s";
  retiredSchedule =
    recoveryAdmitted config && recoveryAdmitted retired
    && lib.hasSuffix "-loom-notes-recovery.json" (recoveryJSON config)
    && lib.hasSuffix "-loom-notes-recovery.json" (recoveryJSON retired)
    && recoveryJSON config != recoveryJSON retired
    && !(recoveryAdmitted (retiredConfig false null))
    && !(recoveryAdmitted (retiredConfig true pinned))
    && !(retired.systemd.services ? couchdb)
    && !(retired.systemd.services.loomd.environment ? LOOM_NOTES_WORKSPACE_CONFIG)
    && !(lib.elem "couchdb.service" retired.systemd.services.loom-notes-recovery.after)
    && retired.systemd.units."loom-notes-recovery.timer".text == units."loom-notes-recovery.timer".text;
  mountedRecoveryLeaves =
    notes.unitConfig.AssertPathIsMountPoint == "/srv/loom"
    && lib.elem "loom-application-data-directories.service" notes.after
    && lib.any (lib.hasSuffix "/srv/loom root root /srv/loom/.notes-recovery-staging /srv/loom/application-data/notes-recovery-held") notes.serviceConfig.ExecStartPre
    && lib.any (lib.hasSuffix "--reader loom /srv/loom root root /srv/loom/application-data/notes-recovery") notes.serviceConfig.ExecStartPre
    && lib.all (path: !(hasRuleFor config path)) [ "/srv/loom/.notes-recovery-staging" "/srv/loom/application-data/notes-recovery-held" "/srv/loom/application-data/notes-recovery" ]
    && openclaw.unitConfig.AssertPathIsMountPoint == "/srv/loom"
    && prep.unitConfig.AssertPathIsMountPoint == "/srv/loom"
    && prep.serviceConfig.Type == "oneshot" && !prep.restartIfChanged
    && lib.elem "loom-application-data-directories.service" prep.after
    && lib.hasSuffix "/srv/loom agents agents /srv/loom/application-data/openclaw-recovery" prep.serviceConfig.ExecStart
    && !(prep.serviceConfig ? ReadWritePaths)
    && lib.elem "loom-openclaw-recovery-directory.service" openclaw.requires
    && openclaw.serviceConfig.User == "agents" && openclaw.serviceConfig.ProtectSystem == "strict"
    && openclaw.serviceConfig.ReadWritePaths == [ "/srv/loom/application-data/openclaw-recovery" ]
    && lib.all (name: lib.elem name openclaw.after) [ "loom-codex-recovery.service" "loom-openclaw-recovery-directory.service" ]
    && lib.elem "loom-openclaw-recovery.service" openclawHost.systemd.services.loom-codex-recovery.wants
    && !(hasRuleFor openclawHost "/srv/loom/application-data/openclaw-recovery")
    && hermes.unitConfig.AssertPathIsMountPoint == "/srv/loom"
    && hermes.serviceConfig.User == "agents" && hermes.serviceConfig.Group == "loom"
    && lib.hasSuffix "--group-reader --reader loom /srv/loom agents loom /srv/loom/agents/mina/recovery-hermes-native" hermes.serviceConfig.ExecStartPre
    && !(hasRuleFor hermesHost.config "/srv/loom/agents/mina/recovery-hermes-native")
    && !openclaw.restartIfChanged && !notes.restartIfChanged && !hermes.restartIfChanged;
}

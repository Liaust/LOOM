let
  source = builtins.getEnv "NIXPKGS_SOURCE";
  nixpkgs =
    if source == "" then
      throw "Set NIXPKGS_SOURCE to the local pinned nixpkgs source."
    else
      builtins.toPath source;
  evaluate = modules: (import (nixpkgs + "/nixos/lib/eval-config.nix") {
    system = "x86_64-linux";
    modules = [ { boot.isContainer = true; system.stateVersion = "26.05"; } ] ++ modules;
  }).config;

  core = [
    ../modules/loom-base.nix
    ../modules/loom-storage.nix
    ../modules/loom-postgres.nix
    ../modules/loom-embeddings.nix
    ../modules/loom-notes-ai.nix
    ../modules/loom-service.nix
    ../modules/loom-activity-standalone.nix
    ({ pkgs, ... }: {
      loom = {
        enable = true;
        user = "fixture-daemon";
        group = "fixture-service";
        storage.enable = true;
        postgres.enable = true;
        service = {
          enable = true;
          package = pkgs.emptyDirectory;
          cliPackage = pkgs.emptyDirectory;
        };
        nodeAgent = {
          enable = true;
          package = pkgs.emptyDirectory;
          mainURL = "http://127.0.0.1:8080";
        };
        standaloneActivity = {
          enable = true;
          privateServices = true;
          sha256 = builtins.hashString "sha256" "standalone Activity fixture";
        };
      };
    })
  ];
  jobModule = ../modules/loom-activity-job-only.nix;
  enable = { loom.jobActivity.enable = true; };
  baseline = evaluate core;
  disabled = evaluate (core ++ [ jobModule ]);
  enabled = evaluate (core ++ [ jobModule enable ]);
  protection = evaluate (core ++ [ jobModule enable {
    loom.nodeRole = "main";
    loom.service.nativeProtection = true;
  } ]);
  notesProtection = evaluate (core ++ [
    ../modules/loom-notes-workspace.nix
    ({ pkgs, ... }: {
      loom.nodeRole = "main";
      loom.service.nativeProtection = true;
      loom.notesWorkspace = {
        enable = true;
        package = pkgs.emptyDirectory;
        couchDB.enable = true;
        recovery.enable = true;
      };
    })
  ]);
  missingService = evaluate [ jobModule enable ];
  conflict = evaluate (core ++ [
    jobModule
    enable
    ({ lib, ... }: {
      loom.standaloneActivity.enable = lib.mkForce false;
      loom.service.activityObservation = true;
    })
  ]);
  lib = import (nixpkgs + "/lib");
  unit = cfg: name: cfg.systemd.units."${name}.service".text;
  failedAssertion = cfg: message: lib.any (check: check.message == message && !check.assertion) cfg.assertions;

  jobEnvironment = {
    LOOM_ACTIVITY_MODE = "job-only";
    LOOM_ACTIVITY_JOB_STATE_DIRECTORY = "/var/lib/loom-activity-jobs";
  };
  jobLines = lib.mapAttrsToList (key: value: ''Environment="${key}=${value}"'') jobEnvironment;
  daemonLines = lib.splitString "\n" (unit enabled "loomd");
  directoryRule = "d /var/lib/loom-activity-jobs 0700 fixture-daemon fixture-service - -";
  tmpfiles = cfg: cfg.systemd.tmpfiles.rules;
  sharedEnv = cfg: cfg.environment.etc."loom/loom.env".text;

  checks = {
    oneFencedNightlyPackage =
      !(notesProtection.systemd.timers ? loom-protection-package)
      && notesProtection.systemd.timers.loom-notes-recovery.timerConfig.OnCalendar == "*-*-* 03:00:00 Europe/Amsterdam"
      && notesProtection.systemd.timers.loom-protection-archive.timerConfig.OnCalendar == "*-*-* 03:15:00 Europe/Amsterdam"
      && lib.elem "loom-notes-recovery.service" notesProtection.systemd.services.loom-protection-archive.after
      && lib.elem "loom-openclaw-recovery.service" notesProtection.systemd.services.loom-notes-recovery.after
      && lib.hasInfix "/etc/loom/notes-recovery.json --scheduled" (unit notesProtection "loom-notes-recovery")
      && notesProtection.systemd.services.loomd.environment.LOOM_NOTES_OWNS_PROTECTION_PACKAGE == "true";
    nativeProtectionWithJobActivity =
      !(enabled.systemd.timers ? loom-protection-archive)
      && !(enabled.systemd.services.loomd.environment ? LOOM_NATIVE_PROTECTION)
      && protection.systemd.services.loomd.environment.LOOM_NATIVE_PROTECTION == "true"
      && lib.all (action:
        lib.hasInfix "/bin/loomd protect ${action}" (unit protection "loom-protection-${action}")
        && protection.systemd.services."loom-protection-${action}".environment.LOOM_NATIVE_PROTECTION == "true"
        && protection.systemd.services."loom-protection-${action}".serviceConfig.EnvironmentFile
          == protection.systemd.services.loomd.serviceConfig.EnvironmentFile
        && protection.systemd.timers."loom-protection-${action}".timerConfig.Persistent
      ) [ "package" "archive" ];
    disabledByDefault =
      !disabled.loom.jobActivity.enable
      && unit disabled "loomd" == unit baseline "loomd"
      && tmpfiles disabled == tmpfiles baseline;
    requiresDaemon =
      failedAssertion missingService "Job-only Activity requires the LOOM daemon service."
      && !(missingService.systemd.units ? "loomd.service")
      && !(lib.elem directoryRule (tmpfiles missingService));
    rejectsCombinedRecorder =
      failedAssertion conflict "Job-only Activity cannot run with the combined LOOM Activity recorder.";
    onlyTwoDaemonEnvironmentEntries =
      enabled.loom.jobActivity.enable
      && enabled.systemd.services.loomd.environment
        == (baseline.systemd.services.loomd.environment // jobEnvironment)
      && lib.filter (line: lib.elem line jobLines) daemonLines == jobLines
      && lib.filter (line: !(lib.elem line jobLines)) daemonLines
        == lib.splitString "\n" (unit baseline "loomd");
    privateOptionalDirectory =
      lib.filter (rule: rule == directoryRule) (tmpfiles enabled) == [ directoryRule ]
      && lib.filter (rule: rule != directoryRule) (tmpfiles enabled) == tmpfiles baseline;
    preservesStandaloneAndNodeAgent =
      lib.all (check: check.assertion) enabled.assertions
      && builtins.attrNames enabled.systemd.services == builtins.attrNames baseline.systemd.services
      && unit enabled "loom-activity-v2" == unit baseline "loom-activity-v2"
      && unit enabled "loom-node-agent" == unit baseline "loom-node-agent";
    sharedEnvironmentDoesNotShadow =
      enabled.systemd.services.loomd.serviceConfig.EnvironmentFile == "/etc/loom/loom.env"
      && sharedEnv enabled == sharedEnv baseline
      && lib.all (line: builtins.match "[[:space:]]*LOOM_ACTIVITY_[A-Z0-9_]+[[:space:]]*=.*" line == null)
        (lib.splitString "\n" (sharedEnv enabled));
  };
in
builtins.mapAttrs (name: passed: if passed then true else throw "Job-only Activity check failed: ${name}") checks

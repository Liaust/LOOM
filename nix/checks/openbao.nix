{ nixpkgs }:

let
  serviceModule = ../modules/loom-openbao.nix;
  evaluate = modules: import (nixpkgs + "/nixos/lib/eval-config.nix") {
    system = "x86_64-linux";
    modules = [
      {
        boot.isContainer = true;
        system.stateVersion = "26.05";
      }
    ] ++ modules;
  };
  enable = { loom.openbao.enable = true; };
  baseline = (evaluate [ ]).config;
  disabled = (evaluate [ serviceModule ]).config;
  independentlyConfigured = (evaluate [ serviceModule { services.openbao.settings.ui = true; } ]).config;
  enabled = evaluate [ serviceModule enable ];
  cfg = enabled.config;
  inherit (enabled.pkgs) lib;
  unit = cfg.systemd.services.openbao;
  unitText = cfg.systemd.units."openbao.service".text;
  client = { loom.openbao.localClientUser = "socket-client"; };
  clientConfig = (evaluate [ serviceModule enable client ]).config;
  clientUnit = clientConfig.systemd.services.openbao.serviceConfig;
  clientUnitText = clientConfig.systemd.units."openbao.service".text;
  autoSeal = { loom.openbao.staticSealKeyId = "fixture-seal"; };
  autoConfig = (evaluate [ serviceModule enable autoSeal ]).config;
  autoService = autoConfig.systemd.services.openbao;
  autoUnit = autoService.serviceConfig;
  autoText = autoConfig.systemd.units."openbao.service".text;
  autoClientConfig = (evaluate [ serviceModule enable autoSeal client ]).config;
  autoClientUnit = autoClientConfig.systemd.services.openbao.serviceConfig;
  dormantAuto = (evaluate [ serviceModule autoSeal ]).config;
  codexRecoveryModule = ../modules/loom-codex-runtime.nix;
  backupBinding = { lib, ... }: {
    options.loom.agents.enable = lib.mkEnableOption "fixture agents";
    options.loom.service.applicationDataBackupRoot = lib.mkOption {
      type = lib.types.str;
      default = "";
    };
  };
  backupWake = {
    loom.agents.enable = true;
    loom.codexRuntime = { enable = true; recoveryEnable = true; };
    loom.service.applicationDataBackupRoot = "/srv/loom/application-data";
    users.users.agents.isNormalUser = true;
  };
  optIn = { loom.openbao.nightlyColdExport = true; };
  wakeModules = [ serviceModule codexRecoveryModule backupBinding backupWake enable ];
  uncaptured = (evaluate (wakeModules ++ [ autoSeal ])).config;
  coldWith = overrides: (evaluate (wakeModules ++ [ optIn ] ++ overrides)).config;
  captured = coldWith [ autoSeal ];
  capturedClient = coldWith [ autoSeal client ];
  coldUnit = captured.systemd.services.openbao;
  wakeBefore = uncaptured.systemd.services.loom-codex-recovery.serviceConfig;
  wakeAfter = captured.systemd.services.loom-codex-recovery.serviceConfig;
  coldRejected = config: lib.any (lib.hasPrefix "loom.openbao nightly cold export") (failures config);
  sealCredential = "loom-openbao-seal-key:/etc/credstore.encrypted/loom-openbao-seal-key";
  autoSettings = settings // {
    seal.static = {
      current_key_id = "fixture-seal";
      current_key = "file:///run/credentials/openbao.service/loom-openbao-seal-key";
    };
  };

  settings = {
    api_addr = "unix:///run/openbao/openbao.sock";
    disable_clustering = true;
    listener.unix = {
      address = "/run/openbao/openbao.sock";
      type = "unix";
    };
    storage.file.path = "/var/lib/openbao";
    ui = false;
  };
  json = builtins.toJSON cfg.services.openbao.settings;
  configFile = (enabled.pkgs.formats.json { }).generate "openbao.hcl.json" settings;

  failures = config: map (entry: entry.message) (builtins.filter (entry: !entry.assertion) config.assertions);
  withOverride = override: (evaluate [ serviceModule enable override ]).config;
  evaluatedSettingsReject = modules: override:
    let
      config = (evaluate ([ serviceModule enable ] ++ modules ++ [
        { services.openbao.settings = override; }
      ])).config;
      result = builtins.tryEval (builtins.deepSeq config.services.openbao.settings true);
    in !result.success;
  rejectsSettings = evaluatedSettingsReject [ ];
  rejectsAutoSettings = evaluatedSettingsReject [ autoSeal ];
  rejectsUnit = prefix: override:
    lib.any (lib.hasPrefix prefix) (failures (withOverride override));
  requiresPinnedUnit = rejectsUnit "loom.openbao requires the pinned OpenBao unit";
  rejectsAddedDirectives = rejectsUnit "loom.openbao forbids added unit mounts";
  rejectsClientUnit = override:
    lib.any (lib.hasPrefix "loom.openbao requires the pinned OpenBao unit")
      (failures (evaluate [ serviceModule enable client override ]).config);
  rejectsAutoUnit = prefix: override:
    lib.any (lib.hasPrefix prefix) (failures (evaluate [ serviceModule enable autoSeal override ]).config);

  checks = {
    unimported = !((baseline.loom or { }) ? openbao)
      && !(baseline.systemd.services ? openbao);
    disabled = !disabled.loom.openbao.enable && !disabled.services.openbao.enable
      && !(disabled.systemd.units ? "openbao.service")
      && !(lib.elem enabled.pkgs.openbao disabled.environment.systemPackages)
      && failures disabled == [ ];
    disabledLeavesUpstreamSettingsAlone = independentlyConfigured.services.openbao.settings.ui;
    enabled = cfg.services.openbao.enable && unit.enable
      && cfg.services.openbao.package == enabled.pkgs.openbao
      && lib.elem cfg.services.openbao.package cfg.environment.systemPackages
      && failures cfg == [ ];
    startsPinnedServer = unit.serviceConfig.ExecStart == lib.escapeShellArgs [
      (lib.getExe enabled.pkgs.openbao) "server" "-config" configFile
    ] && cfg.services.openbao.extraArgs == [ ] && !unit.restartIfChanged;
    closedJson = builtins.fromJSON json == settings && builtins.getContext json == { };
    unixOnly = unit.serviceConfig.RestrictAddressFamilies == [ "AF_UNIX" ]
      && lib.hasInfix "RestrictAddressFamilies=AF_UNIX\n" unitText
      && !(cfg.systemd.sockets ? openbao);
    operatorOnly = unit.serviceConfig.DynamicUser && unit.serviceConfig.User == "openbao"
      && unit.serviceConfig.Group == "openbao" && unit.serviceConfig.UMask == "0077"
      && unit.serviceConfig.RuntimeDirectory == "openbao"
      && cfg.loom.openbao.localClientUser == null
      && !(unit.serviceConfig ? ExecStartPost)
      && lib.hasInfix "RuntimeDirectoryMode=0700\n" unitText;
    privateState = unit.serviceConfig.StateDirectory == "openbao"
      && lib.hasInfix "StateDirectoryMode=0700\n" unitText;
    clientUsesSameListenerAndIsolation = clientConfig.services.openbao.settings == settings
      && removeAttrs clientUnit [ "ExecStartPost" "RuntimeDirectoryPreserve" ] == unit.serviceConfig
      && !(clientConfig.systemd.sockets ? openbao);
    clientRunsAccessCheckAfterNotify = failures clientConfig == [ ]
      && clientUnit.Type == "notify" && clientUnit.PrivateUsers == "identity"
      && lib.hasSuffix "-openbao-grant-local-client" clientUnit.ExecStartPost
      && lib.elem "ExecStartPost=${clientUnit.ExecStartPost}" (lib.splitString "\n" clientUnitText);
    clientDiscardsRuntimeDirectory = clientUnit.RuntimeDirectoryPreserve == false;
    rejectsEarlyClientHook = rejectsClientUnit {
      systemd.services.openbao.serviceConfig.Type = lib.mkForce "simple";
    };
    rejectsBypassedClientHook = rejectsClientUnit {
      systemd.services.openbao.serviceConfig.ExecStartPost = lib.mkForce "/bin/true";
    };
    rejectsRetainedClientAcl = rejectsClientUnit {
      systemd.services.openbao.serviceConfig.RuntimeDirectoryPreserve = lib.mkForce "restart";
    };

    defaultOmitsSealCredential = cfg.loom.openbao.staticSealKeyId == null
      && !(cfg.services.openbao.settings ? seal)
      && !(unit.serviceConfig ? LoadCredentialEncrypted)
      && !(lib.hasInfix "LoadCredentialEncrypted=" unitText);
    autoSealDoesNotEnableService = !dormantAuto.services.openbao.enable
      && !(dormantAuto.systemd.units ? "openbao.service");
    autoSealUsesOneFixedCredential = failures autoConfig == [ ]
      && autoConfig.services.openbao.settings == autoSettings
      && builtins.getContext (builtins.toJSON autoConfig.services.openbao.settings) == { }
      && autoUnit.LoadCredentialEncrypted == [ sealCredential ]
      && lib.elem "LoadCredentialEncrypted=${sealCredential}" (lib.splitString "\n" autoText)
      && removeAttrs autoUnit [ "LoadCredentialEncrypted" "ExecStart" ] == removeAttrs unit.serviceConfig [ "ExecStart" ]
      && !autoService.restartIfChanged;
    autoSealPreservesBootOrdering =
      let dependencies = [ "wantedBy" "requiredBy" "wants" "requires" "before" "after" ];
      in lib.getAttrs dependencies autoService == lib.getAttrs dependencies unit;
    autoSealPreservesLocalClient = failures autoClientConfig == [ ]
      && autoClientConfig.services.openbao.settings == autoSettings
      && removeAttrs autoClientUnit [ "LoadCredentialEncrypted" "ExecStart" "ExecStartPost" ]
        == removeAttrs clientUnit [ "ExecStart" "ExecStartPost" ]
      && autoClientUnit.ExecStartPost != clientUnit.ExecStartPost;
    coldIsOptIn = !cfg.loom.openbao.nightlyColdExport
      && !(unit.serviceConfig ? ExecStopPost)
      && !(cfg.systemd.services ? loom-codex-recovery)
      && !(wakeBefore ? ExecStartPost);
    coldReusesExistingRecoveryWake = failures captured == [ ]
      && builtins.attrNames captured.systemd.services == builtins.attrNames uncaptured.systemd.services
      && captured.systemd.timers.loom-codex-recovery.timerConfig == uncaptured.systemd.timers.loom-codex-recovery.timerConfig
      && removeAttrs wakeAfter [ "ExecStartPost" ] == wakeBefore
      && builtins.length wakeAfter.ExecStartPost == 1
      && lib.hasPrefix "-+" (builtins.head wakeAfter.ExecStartPost)
      && lib.hasSuffix " request" (builtins.head wakeAfter.ExecStartPost);
    coldLeavesVaultStartupAndIsolationUnchanged =
      removeAttrs coldUnit.serviceConfig [ "ExecStopPost" "ExecStartPost" ] == autoUnit
      && captured.services.openbao.settings == autoSettings
      && coldUnit.wantedBy == autoService.wantedBy
      && coldUnit.requires == autoService.requires
      && coldUnit.after == autoService.after
      && !coldUnit.restartIfChanged
      && lib.hasPrefix "-+" coldUnit.serviceConfig.ExecStopPost
      && lib.hasSuffix " capture" coldUnit.serviceConfig.ExecStopPost
      && builtins.length coldUnit.serviceConfig.ExecStartPost == 1
      && lib.hasSuffix " publish" (builtins.head coldUnit.serviceConfig.ExecStartPost);
    coldGrantsSocketAccessAfterPublishing = failures capturedClient == [ ]
      && capturedClient.systemd.services.openbao.serviceConfig.ExecStartPost
        == coldUnit.serviceConfig.ExecStartPost ++ [ autoClientUnit.ExecStartPost ];
    coldRejectsShamir = coldRejected (coldWith [ ]);
    coldRejectsMissingWake = coldRejected (evaluate [ serviceModule enable autoSeal optIn ]).config;
    coldRejectsWrongArchiveRoot = coldRejected (coldWith [
      autoSeal { loom.service.applicationDataBackupRoot = lib.mkForce "/srv/wrong"; }
    ]);
    coldRejectsPartialShutdown = coldRejected (coldWith [
      autoSeal { systemd.services.openbao.serviceConfig.KillMode = "process"; }
    ]);
    coldRejectsDisabledWake = coldRejected (coldWith [
      autoSeal { systemd.timers.loom-codex-recovery.enable = false; }
    ]);
    coldRejectsHookOverride = lib.any (lib.hasPrefix "loom.openbao requires the pinned OpenBao unit")
      (failures (coldWith [
        autoSeal { systemd.services.openbao.serviceConfig.ExecStopPost = lib.mkForce "/bin/true"; }
      ]));
    rejectsInlineSealKey = rejectsAutoSettings { seal.static.current_key = lib.mkForce "fixture-inline"; };
    rejectsExtraSeal = rejectsAutoSettings { seal.transit.address = "http://localhost"; };
    rejectsSealCredentialByDefault = rejectsAddedDirectives {
      systemd.services.openbao.serviceConfig.LoadCredentialEncrypted = [ sealCredential ];
    };
    rejectsExtraEncryptedCredential = rejectsAutoUnit "loom.openbao requires the pinned OpenBao unit" {
      systemd.services.openbao.serviceConfig.LoadCredentialEncrypted = [ "extra:/etc/extra.cred" ];
    };
    rejectsReplacementEncryptedCredential = rejectsAutoUnit "loom.openbao requires the pinned OpenBao unit" {
      systemd.services.openbao.serviceConfig.LoadCredentialEncrypted = lib.mkForce [ "loom-openbao-seal-key:/etc/other.cred" ];
    };
    rejectsAutoSealPlainCredential = rejectsAutoUnit "loom.openbao forbids added unit mounts" {
      systemd.services.openbao.serviceConfig.LoadCredential = [ "loom-openbao-seal-key:/etc/plain" ];
    };

    rejectsWebUI = rejectsSettings { ui = lib.mkForce true; };
    rejectsClustering = rejectsSettings { disable_clustering = lib.mkForce false; };
    rejectsExtraTcpListener = rejectsSettings { listener.extra.type = "tcp"; };
    rejectsChangedSocket = rejectsSettings { listener.unix.address = lib.mkForce "/run/openbao.sock"; };
    rejectsNonSocketApiAddress = rejectsSettings { api_addr = lib.mkForce "http://127.0.0.1:8200"; };
    rejectsExtraStorage = rejectsSettings { storage.inmem = { }; };
    rejectsChangedStoragePath = rejectsSettings { storage.file.path = lib.mkForce "/tmp/openbao"; };
    rejectsInitialization = rejectsSettings { initialize = [ ]; };
    rejectsAutomaticSeal = rejectsSettings { seal = { }; };
    rejectsUpgradeToNetwork = requiresPinnedUnit {
      systemd.services.openbao.serviceConfig.RestrictAddressFamilies = lib.mkForce [ "AF_INET" "AF_UNIX" ];
    };
    rejectsLooseRuntimeDirectory = requiresPinnedUnit {
      systemd.services.openbao.serviceConfig.RuntimeDirectoryMode = lib.mkForce "0755";
    };
    rejectsLooseStateDirectory = requiresPinnedUnit {
      systemd.services.openbao.serviceConfig.StateDirectoryMode = lib.mkForce "0755";
    };
    rejectsAlternateCommand = requiresPinnedUnit {
      systemd.services.openbao.serviceConfig.ExecStart = lib.mkForce "/bin/false";
    };
    rejectsExtraArgs = rejectsUnit "loom.openbao requires the pinned OpenBao service" {
      services.openbao.extraArgs = [ "-dev" ];
    };
    rejectsServiceEnvironment = rejectsAddedDirectives {
      systemd.services.openbao.environment.BAO_UI = "true";
    };
    rejectsGlobalEnvironmentForOpenBao = rejectsAddedDirectives {
      systemd.globalEnvironment.VAULT_UI = "true";
    };
    rejectsServiceCredentialFiles = rejectsAddedDirectives {
      systemd.services.openbao.serviceConfig.LoadCredential = [ "bootstrap:/run/openbao/bootstrap" ];
    };
    rejectsPostStartDuringBootstrap = rejectsAddedDirectives {
      systemd.services.openbao.serviceConfig.ExecStartPost = "/bin/true";
    };
    rejectsReplacementStorageMount = rejectsAddedDirectives {
      systemd.services.openbao.serviceConfig.BindPaths = [ "/tmp/openbao:/var/lib/openbao" ];
    };
  };
in
lib.mapAttrs (name: passed: if passed then true else throw "OpenBao evaluation failed: ${name}") checks

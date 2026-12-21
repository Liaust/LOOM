{ config, lib, ... }:

# Evaluation-only reference for the Nix contract tests. Its labels, bindings
# and policy describe a synthetic host, not an installable configuration.
let
  appData = config.loom.service.applicationDataBackupRoot;
  wireguard = "wireguard-wg0.service";
  listenAddress = lib.removeSuffix "/24" (builtins.head config.networking.wireguard.interfaces.wg0.ips);
in
{
  imports = [
    ./hardware-configuration.nix
    ../../profiles/main-hardware-desktop.nix
    ../../modules/loom-codex-jobs.nix
    ../../modules/loom-codex-runtime.nix
    ../../modules/loom-hermes-platform.nix
    ../../modules/loom-agent-desktop.nix
    ../../modules/loom-tyler-mail.nix
    ./early-boot-delay.nix
    ./goodnotes-private.nix
    ./wireguard-main-production.nix
  ];

  assertions = [{
    assertion = false;
    message = "Development snapshot only: reconcile private host bindings before activation.";
  }];

  networking.hostName = "loom-main";

  # Operator-provisioned key bytes stay outside Nix and release sources.
  loom.workspaceArchive = {
    enable = true;
    manifestKeySource = "/var/lib/loom-workspace-archive-secrets/manifest-key";
  };

  loom.boxes.company = { label = "Example Company"; rootPath = "/srv/loom/boxes/company"; };
  loom.service.applicationDataBackupRoot = "/srv/loom/application-data";
  loom.caddy = {
    inherit listenAddress;
    workspaceTLS.enable = true;
  };
  services.caddy = {
    dataDir = "/srv/loom/application-data/.caddy";
    globalConfig = "default_bind ${listenAddress}";
  };
  # Example WireGuard forwarding only: no ingress on the LAN or public interface.
  networking.firewall = let
    rule = "-i wg0 -s 10.44.0.1/32 -d ${listenAddress}/32 -p tcp -m multiport --dports 80,443 -j nixos-fw-accept";
  in {
    extraCommands = "iptables -I nixos-fw ${rule}";
    extraStopCommands = "iptables -D nixos-fw ${rule}";
  };

  # Keep Box and archive custody on one filesystem for atomic workspace moves.
  fileSystems."/srv/loom" = {
    device = "/dev/disk/by-label/loom-data";
    fsType = "ext4";
    neededForBoot = true;
    options = [ "defaults" ];
  };

  # Mount failure must not expose the retained original tree to service writers.
  systemd.services = lib.recursiveUpdate (lib.genAttrs ([
    "loomd" "loom-node-agent" "loom-box-layout-preflight"
    "samba-smbd" "samba-nmbd" "samba-winbindd"
    "systemd-tmpfiles-setup" "systemd-tmpfiles-resetup"
  ] ++ lib.optional config.loom.orca.enable "orca-serve"
    ++ lib.optional config.loom.miniDashboard.enable "loom-mini-dashboard"
    ++ lib.optional config.loom.mina.enable "loom-mina"
    ++ lib.optional config.loom.mina.recoveryEnabled "loom-mina-recovery-publish"
    ++ lib.optionals config.loom.hermesPlatform.enable [
      "loom-hermes-platform" "loom-hermes-scheduler" "loom-hermes-native-recovery"
      "loom-hermes-platform-activate" "loom-mina-schedules@" "loom-mina-project-schedules@"
    ]
    ++ lib.optional config.loom.codexRuntime.recoveryEnable "loom-codex-recovery") (_: {
    requires = lib.mkAfter [ "srv-loom.mount" ];
    after = lib.mkAfter [ "srv-loom.mount" ];
    bindsTo = [ "srv-loom.mount" ];
  })) {
    caddy = {
      requires = [ wireguard "loom-application-data-directories.service" ];
      after = [ wireguard "loom-application-data-directories.service" ];
      unitConfig.RequiresMountsFor = [ "/srv/loom/application-data" ];
    };
    loom-application-data-directories = {
      description = "Prepare the application data and Caddy directories";
      unitConfig.RequiresMountsFor = [ "/srv/loom/application-data" ];
      serviceConfig.Type = "oneshot";
      script = ''
        install -d -o root -g root -m 0711 /srv/loom/application-data
        install -d -o caddy -g caddy -m 0700 ${config.services.caddy.dataDir}
      '';
    };
    # Model the declared Notes source reader independently of the retired installer.
    loom-node-agent = lib.optionalAttrs (appData != "") {
      unitConfig.RequiresMountsFor = [ appData ];
      serviceConfig.AmbientCapabilities = [ "CAP_DAC_READ_SEARCH" ];
    };
  };

  # Example runtime options; authentication and recovery keys are not included.
  loom.codexRuntime.enable = true;
  loom.codexJobs.enable = true;
  loom.hermesPlatform.enable = true;
  loom.mina = {
    selected = true;
    enable = false;
    externalAccountsEnabled = true;
    externalAccountBinding = {
      githubLogin = "example-operator";
      githubID = 100001;
      basecampIdentityID = 200001;
      basecampAccountID = 300001;
      basecampPersonID = 400001;
      basecampEmail = "agent@example.test";
    };
    browserEnabled = true;
    macComputerUseEnabled = true;
    macComputerUseBindingSHA256 = "0000000000000000000000000000000000000000000000000000000000000000";
    recoveryEnabled = false;
    recoveryPublicKey = "0000000000000000000000000000000000000000000000000000000000000000";
    retainedMorathustra = [];
    model = "gpt-6-astra";
    modelProvider = "openai-codex";
  };

  loom.miniDashboard = {
    enable = false;
    kiosk.enable = false;
  };

  boot.loader.systemd-boot.enable = lib.mkDefault true;
  boot.loader.efi.canTouchEfiVariables = lib.mkDefault true;
  boot.initrd.systemd = {
    enable = true;
    root = "fstab";
  };
  boot.resumeDevice = "";

  users.users.loomadmin = {
    isNormalUser = true;
    extraGroups = [ "wheel" ];
    openssh.authorizedKeys.keys = [];
  };

  security.sudo.wheelNeedsPassword = lib.mkForce true;

  system.stateVersion = "25.11";
}

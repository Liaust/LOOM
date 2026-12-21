{ config, lib, pkgs, ... }:

let
  dir = "/var/lib/loom-buzz-edge";
  relay = "loom-buzz-v2.service";
  sock = "loom-buzz-upstream.socket";
  edge = "loom-buzz-edge.service";
  guard = { ConditionPathExists = "${dir}/ready"; };
  private = {
    EnvironmentFile = "${dir}/client.env";
    ProtectHome = true;
    ProtectSystem = "strict";
    PrivateTmp = true;
    NoNewPrivileges = true;
    LimitCORE = 0;
    UMask = "0077";
    TimeoutStopSec = 20;
  };
  # Separate, short-lived root helpers. Neither the proxy nor Caddy retain
  # access to the namespace selector, the host firewall or the account store.
  route = action: pkgs.writeShellScript "buzz-route-${action}" ''
    exec ${pkgs.bash}/bin/bash ${../../scripts/loom-buzz-edge-route} ${action} \
      "$LOOM_BUZZ_MAIN" "$LOOM_BUZZ_MAC" "$LOOM_BUZZ_PHONE"
  '';
in {
  config = lib.mkIf config.loom.standaloneBuzz.enable {
    systemd.sockets.loom-buzz-upstream = {
      description = "Private Buzz HTTP socket";
      unitConfig = guard;
      partOf = [ edge ];
      socketConfig = {
        ListenStream = "/run/loom-buzz-upstream.sock";
        SocketMode = "0600";
        RemoveOnStop = true;
      };
    };

    systemd.services.loom-buzz-upstream = {
      description = "Proxy the private socket into the verified relay namespace";
      unitConfig = guard;
      bindsTo = [ relay ];
      after = [ relay sock ];
      requires = [ sock ];
      partOf = [ edge ];
      path = [ pkgs.coreutils pkgs.util-linux pkgs.gawk pkgs.iproute2 ];
      serviceConfig = private // {
        ExecStart = lib.escapeShellArgs [
          "${pkgs.bash}/bin/bash" "${../../scripts/loom-buzz-edge-upstream}"
          "${config.systemd.package}/lib/systemd/systemd-socket-proxyd"
        ];
        Restart = "on-failure";
        RestartSec = 2;
        MemoryMax = "64M";
      };
    };

    systemd.services.loom-buzz-edge = {
      description = "Two-peer private Buzz HTTPS, independent of the public web edge";
      unitConfig = guard;
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      requires = [ sock ];
      bindsTo = [ relay ];
      after = [ relay sock "network-online.target" "firewall.service" ];
      partOf = [ relay "firewall.service" ];
      path = [
        pkgs.coreutils pkgs.jq pkgs.gawk pkgs.gnugrep pkgs.util-linux
        pkgs.iproute2 pkgs.iptables pkgs.gnused
      ];
      serviceConfig = private // {
        Type = "notify";
        DynamicUser = true;
        RuntimeDirectory = "loom-buzz-edge";
        RuntimeDirectoryMode = "0700";
        Environment = [
          "XDG_DATA_HOME=%t/loom-buzz-edge"
          "XDG_CONFIG_HOME=%t/loom-buzz-edge"
        ];
        LoadCredential = [
          "chain.pem:${dir}/tls/chain.pem"
          "key.pem:${dir}/tls/key.pem"
        ];
        ExecStartPre = "+${pkgs.bash}/bin/bash ${../../scripts/loom-buzz-edge-preflight}";
        ExecStart = lib.escapeShellArgs [
          (lib.getExe pkgs.caddy) "run" "--adapter" "caddyfile"
          "--config" "${../../modules/buzz-relay/Edge.Caddyfile}"
        ];
        ExecStartPost = "+${route "install"}";
        ExecStopPost = [
          "+${route "withdraw"}"
          "-+${pkgs.coreutils}/bin/chown --no-dereference 0:0 /run/loom-buzz-upstream.sock"
        ];
        RestrictAddressFamilies = [ "AF_UNIX" "AF_INET" "AF_INET6" ];
        InaccessiblePaths = [
          "-/srv/loom" "-/etc/loom" "-/var/lib/loom" "-/var/lib/loom-buzz-inbox"
          "-/var/lib/loom-buzz-v2" "-/var/lib/loom-buzz-tls"
        ];
        PrivateDevices = true;
        Restart = "on-failure";
        RestartSec = 10;
        TimeoutStartSec = 100;
        MemoryMax = "192M";
        TasksMax = 128;
      };
    };
  };
}

{ pkgs, ... }:

{
  # Project apply owns the receiver on loopback. This host-owned private edge
  # exposes it only inside the existing encrypted WireGuard network.
  networking.firewall.interfaces.wg0.allowedTCPPorts = [ 18081 ];
  systemd.sockets.loom-goodnotes-private = {
    description = "Goodnotes private WireGuard endpoint";
    wantedBy = [ "sockets.target" ];
    socketConfig.ListenStream = "10.44.0.2:18081";
    # Early sockets cannot wait for post-basic networking. Keep the exact
    # private bind while allowing WireGuard to create its address later.
    socketConfig.FreeBind = true;
  };
  systemd.services.loom-goodnotes-private = {
    description = "Goodnotes private endpoint to project receiver";
    requires = [ "loom-goodnotes-private.socket" "wireguard-wg0.service" ];
    after = [ "loom-goodnotes-private.socket" "wireguard-wg0.service" ];
    serviceConfig = {
      ExecStart = "${pkgs.systemd}/lib/systemd/systemd-socket-proxyd 127.0.0.1:18081";
      DynamicUser = true;
      NoNewPrivileges = true;
      PrivateTmp = true;
      ProtectSystem = "strict";
      ProtectHome = true;
    };
  };
}

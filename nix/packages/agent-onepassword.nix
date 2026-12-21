{ _1password-cli, coreutils, fetchzip, jq, loom, stdenv, systemd, writeShellApplication }:

assert stdenv.hostPlatform.system == "x86_64-linux";
let
  # Keep the Nixpkgs packaging, but use the signed Linux build with the
  # upstream fixes released after the system's Nixpkgs pin.
  version = "2.44.0";
  native = _1password-cli.overrideAttrs {
    inherit version;
    src = fetchzip {
      url = "https://cache.agilebits.com/dist/1P/op2/pkg/v${version}/op_linux_amd64_v${version}.zip";
      hash = "sha256-D8G8+2TH785JZ0GXLrr+QqO0r/X3Qgt1PKv1kEQl6Es=";
      stripRoot = false;
    };
  };
in
writeShellApplication {
  name = "op";
  text = ''
    native=${native}/bin/op
    loom=${loom}/bin/loom
    jq=${jq}/bin/jq
    creds=${systemd}/bin/systemd-creds
    env_bin=${coreutils}/bin/env
    bindings=/etc/loom-agent-1password
  '' + builtins.readFile ../files/agent-op.sh;
  meta.platforms = [ "x86_64-linux" ];
}

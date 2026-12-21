{ config, lib, pkgs, ... }:
let
  op = pkgs.callPackage ../packages/agent-onepassword.nix {
    loom = config.loom.service.cliPackage;
  };
in {
  options.loom.agents.onePassword.enable = lib.mkEnableOption "profile-bound 1Password CLI on Main";

  config = lib.mkIf (config.loom.agents.enable && config.loom.agents.onePassword.enable) {
    nixpkgs.config.allowUnfreePackages = [ "1password-cli" ];
    # Private Core fixes systemPackages to its retained baseline. Add only
    # this command to the final path, failing if another op is installed.
    environment.extraSetup = ''
      ln -sT ${op}/bin/op "$out/bin/op"
    '';
  };
}

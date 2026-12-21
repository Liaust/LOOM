# Rendering reads the patched Hermes Nix expressions during evaluation.
# Only their text preparation must run on the evaluator. Keep the actual
# Linux dependencies, package definition, host modules and activation block.
base:
let
  host = base.nixosConfigurations.hardware-main;
  system = "x86_64-linux";
  hostPkgs = base.packages.${system};
  evaluator = base.inputs.nixpkgs.legacyPackages.${builtins.currentSystem};
  native = import (base.outPath + "/nix/packages/hermes-native-agent.nix") {
    inherit system;
    inherit (base.inputs) hermes-runtime-upstream;
    chromium = hostPkgs.agent-browser.chromium;
    pkgs = host.pkgs // { inherit (evaluator) applyPatches; };
  };
in if builtins.currentSystem == system then host else host.extendModules {
  specialArgs.self = base // {
    packages = base.packages // {
      ${system} = hostPkgs // { hermes-native-agent = native; };
    };
  };
}

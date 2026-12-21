# Keep legacy compatibility matrices independent of Main's selected persona.
# Reuse the host, excluding the later operator-only desktop opt-in. Each Mac
# matrix explicitly enables its selected connector; unrelated matrices stay off.
system:
let
  definitions = system.options.loom.mina.enable.definitionsWithLocations
    ++ system.options.loom.morathustra.enable.definitionsWithLocations;
  hosts = builtins.filter (d: builtins.match ".*/nix/hosts/hardware-main/configuration.nix" d.file != null) definitions;
  hostPath = (builtins.head hosts).file;
  fixtureBinding = identity: {
    githubLogin = "ExampleOwner";
    githubID = 900000011;
    basecampIdentityID = if identity == "mina" then 90000002 else 90000003;
    basecampAccountID = 9000005;
    basecampPersonID = if identity == "mina" then 90000007 else 90000008;
    basecampEmail = "${identity}@example.invalid";
  };
in (system.extendModules {
  modules = [
    ({ lib, ... }: {
      disabledModules = [ hostPath ];
      loom.orca.enable = lib.mkForce true;
      # This compatibility fixture predates the native platform. Evaluating
      # both asks for two conflicting identities and builds a Linux-only
      # native package just to read the old environment.
      loom.hermesPlatform.enable = lib.mkForce false;
      loom.tylerMail.enable = lib.mkForce false;
      loom.agentDesktop.enable = lib.mkForce false;
    })
    ({ config, lib, pkgs, ... }:
      let host = import hostPath { inherit config lib pkgs; };
      in if host.loom ? mina then host // {
        loom = builtins.removeAttrs host.loom [ "mina" ] // {
          morathustra = builtins.removeAttrs host.loom.mina [ "retainedMorathustra" "selected" "macComputerUseEnabled" "macComputerUseBindingSHA256" ] // {
            # The historical matrix starts with the legacy runtime selected.
            # The real host no longer selects it.
            enable = true;
            recoveryEnabled = true;
            externalAccountBinding = fixtureBinding "morathustra";
          };
        };
      } else host)
  ];
}) // {
  inherit fixtureBinding;
  # Require the activation interlock separately from each matrix's expected
  # failures. Never change config.assertions or instantiate a bootable system.
  fixtureFailures = c:
    let
      guard = "Development snapshot only: reconcile private host bindings before activation.";
      failures = map (a: a.message) (builtins.filter (a: !a.assertion) c.assertions);
    in assert builtins.length (builtins.filter (m: m == guard) failures) == 1;
      builtins.filter (m: m != guard) failures;
}

{ hermes-upstream, system }:

# Standalone callable contract; no module, activation hook or flake export.
# The integrator selects this package plus patched hermes-agent and binds only
# HERMES_MAC_BINDING / HERMES_CUA_DRIVER_CMD in the chosen TUI/gateway scopes.
let
  pkgs = hermes-upstream.inputs.nixpkgs.legacyPackages.${system};
  hermes = hermes-upstream.packages.${system}.messaging;
  python = hermes.hermesVenv;
  openssh = pkgs.openssh;
  # Public upstream release pins used by the patch gate and offline setup.
  # Operator bindings remain separate from this package.
  dependencyLock = pkgs.writeText "loom-mac-dependency-lock.json" (builtins.toJSON {
    schema_version = 1;
    hermes = {
      revision = "29112bef099274229cadff79cdff7bf7b99c4b77";
      file_sha256 = {
        "tools/computer_use/cua_backend.py" = "a2b20e11183851550b37c9bb0d1a4bc260a52b889eb754e893ed4a2dd7ddb664";
        "tools/computer_use/tool.py" = "5cae0aec89c567e26ee4f0641f2471bbc132405cf55a2882bad88818ed029c75";
        "tools/computer_use/backend.py" = "e12d12639ec7ef05361ec32f793709f82090d04d03ac814b44c45c88e02ce195";
        "tools/computer_use/schema.py" = "95a98578b4c52979f5c2b16795694c89928bddd1783d414eebe1cc6dadcc1424";
        "tools/computer_use_tool.py" = "7132cc9ad6daf8b320f6294294f3e00694ad1141f1d5ef0548ba34fa5be119f2";
        "tools/browser_tool.py" = "3a9b3bf67bc790e692463ccd06d4687eaf1cdc482a17d359460aeda1bac77cbb";
      };
    };
    cua = {
      artifact = {
        size_bytes = 68476207;
        observed_sha256 = "41333e2367a52dbfee27bbd44187ed1bbfe497a6aa66d5463c6bd05dd6e01500";
        published_sha256 = "41333e2367a52dbfee27bbd44187ed1bbfe497a6aa66d5463c6bd05dd6e01500";
      };
      bundle = {
        id = "com.trycua.driver";
        version = "0.26.1";
      };
    };
  });
in
assert hermes-upstream.rev == "29112bef099274229cadff79cdff7bf7b99c4b77";
assert hermes.version == "0.21.0";
pkgs.runCommand "loom-mac-computer-use-bridge-0.1.0" {
  # Selected host modules override only this public identity pin.
  pinnedBindingSHA256 = "";
  passthru = {
    inherit python openssh dependencyLock;
    bridgeRelative = "bin/loom-mac-computer-use-bridge";
    endpointRelative = "bin/loom-mac-endpoint";
    payloadRelative = "share/loom-mac-computer-use";
    setupRelative = "bin/loom-mac-computer-use-setup";
    schemaRelative = "share/loom-mac-computer-use/endpoint-binding.schema.json";
    endpointDestination = "/usr/local/libexec/loom-mac-endpoint";
    endpointConfig = "/usr/local/etc/loom-mac-endpoint.json";
    runtimeRebind = "Freshly verified PID/socket turnover expires targets; stable host/user/driver/policy changes require reviewed setup.";
  };
  meta = {
    description = "Inactive pinned Main-to-Mac MCP transport and offline setup";
    platforms = [ "x86_64-linux" "aarch64-linux" "aarch64-darwin" ];
  };
} ''
  mkdir -p "$out/bin" "$out/share/loom-mac-computer-use"
  cp ${../files/hermes-mac-computer-use/bridge.py} "$out/share/loom-mac-computer-use/bridge.py"
  cp ${../files/hermes-mac-computer-use/mac_endpoint.py} "$out/share/loom-mac-computer-use/mac_endpoint.py"
  cp ${../files/mac-computer-use/endpoint-binding.schema.json} "$out/share/loom-mac-computer-use/endpoint-binding.schema.json"
  cp ${../files/mac-computer-use/ssh_config.template} "$out/share/loom-mac-computer-use/ssh_config.template"
  cp ${dependencyLock} "$out/share/loom-mac-computer-use/dependency_lock.json"
  ${python}/bin/python3 -B - "$out" <<'PY'
import hashlib, json, os, pathlib, re, sys
out = pathlib.Path(sys.argv[1])
payload = out / 'share/loom-mac-computer-use'
pin = os.environ['pinnedBindingSHA256'] or None
assert pin is None or re.fullmatch('[0-9a-f]{64}', pin)
for name, module in [('loom-mac-computer-use-bridge', 'bridge'), ('loom-mac-endpoint', 'mac_endpoint')]:
    invocation = ('import bridge\nbridge.PINNED_BINDING_SHA256 = ' + repr(pin) + '\nbridge.main()\n'
                  if module == 'bridge' else 'from mac_endpoint import main\nmain()\n')
    (out / 'bin' / name).write_text('#!${python}/bin/python3 -I\nimport sys\nsys.dont_write_bytecode = True\nsys.path.insert(0, ' + repr(str(payload)) + ')\n' + invocation)
setup = pathlib.Path('${../../scripts/loom-mac-computer-use-setup}').read_text()
setup = setup.replace('#!/usr/bin/env python3', '#!${python}/bin/python3 -I', 1)
setup = setup.replace('PACKAGE_DIR = None', 'PACKAGE_DIR = ' + repr(str(payload)), 1)
setup = setup.replace('PACKAGE_SSH = None', "PACKAGE_SSH = '${openssh}/bin/ssh'", 1)
(out / 'bin/loom-mac-computer-use-setup').write_text(setup)
for path in (out / 'bin').iterdir():
    path.chmod(0o555)
    compile(path.read_bytes(), str(path), 'exec')
for name in ('bridge.py', 'mac_endpoint.py'):
    compile((payload / name).read_bytes(), name, 'exec')
(payload / 'payload-sha256.json').write_text(json.dumps({p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in sorted(payload.iterdir())}, sort_keys=True) + '\n')
PY
''

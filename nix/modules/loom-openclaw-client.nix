{ config, lib, pkgs, ... }:
let
  src = ../../modules/openclaw-gateway/observer;
  home = config.users.users.agents.home;
  access = "/var/lib/loom-oc-herdr";
  personalHome = "/var/lib/loom-oc-personal";
  personalEnvironment = {
    OPENCLAW_HOME = personalHome;
    OPENCLAW_STATE_DIR = "${personalHome}/state";
    OPENCLAW_CONFIG_PATH = "${personalHome}/herdr.json";
    OPENCLAW_NO_AUTO_UPDATE = "1";
    OPENCLAW_DISABLE_BONJOUR = "1";
    OPENCLAW_SKIP_CHANNELS = "1";
    CLAWHUB_DISABLE_TELEMETRY = "1";
    DO_NOT_TRACK = "1";
    npm_config_offline = "true";
  };
  environmentFile = pkgs.writeText "openclaw.env" (lib.concatStringsSep "\n"
    (lib.mapAttrsToList (name: value: "${name}=${value}") personalEnvironment) + "\n");
  nodeSha = "379a2d829d041ab291db86ee124787c9ed5b4865c5db890b5409da10c84dd751";
  # Use the original unmodified package, not the research pilot's admission bridge.
  archive = pkgs.requireFile {
    name = "gateway.tgz";
    sha256 = "c2363b039994c1403366b236af4493517518df2c32783218fc8411c68658fb83";
    message = "Import the verified OpenClaw 2026.12.12 gateway.tgz using nix-store --add-fixed sha256.";
  };
  buildNode = pkgs.requireFile {
    name = "node";
    sha256 = nodeSha;
    message = "Import the verified Personal Node binary using nix-store --add-fixed sha256.";
  };
  runtime = pkgs.runCommand "openclaw-personal-2026.12.12" {
    nativeBuildInputs = [ pkgs.jq pkgs.patchelf ];
  } ''
    mkdir -p "$out/bin"
    tar -xzf ${archive} -C "$out" --no-same-owner
    test -s "$out/node_modules/openclaw/openclaw.mjs"
    jq -e '.version=="2026.12.12"' "$out/node_modules/openclaw/package.json" >/dev/null
    # First launch completes the upstream package lifecycle. Run it while
    # the output is still writable, not in the service or a user's terminal.
    export HOME="$TMPDIR/build-home" npm_config_offline=true
    export OPENCLAW_NO_AUTO_UPDATE=1 CLAWHUB_DISABLE_TELEMETRY=1 DO_NOT_TRACK=1
    mkdir -m 0700 "$HOME"
    # The channel's nodejs_24 has a SQLite release rejected by OpenClaw.
    # Bind the same verified executable to the sandbox's own loader and libs.
    install -m 0755 ${buildNode} "$out/bin/node"
    patchelf --set-interpreter "${pkgs.stdenv.cc.bintools.dynamicLinker}" \
      --set-rpath "${lib.makeLibraryPath [ pkgs.stdenv.cc.cc.lib pkgs.glibc ]}" "$out/bin/node"
    export PATH="$out/bin:$PATH"
    package="$out/node_modules/openclaw"
    node "$package/openclaw.mjs" --version
    test ! -e "$package/.openclaw-lifecycle-pending"
    test ! -e "$package/dist/openclaw-install-guard"
    node "$package/openclaw.mjs" gateway run --help >/dev/null
    node "$package/openclaw.mjs" gateway call --help >/dev/null
    node "$package/openclaw.mjs" tui --help >/dev/null
    # Expose the upstream CLI with the pinned interpreter and installation
    # defaults. Explicit native environment overrides still select test state.
    substituteInPlace "$package/openclaw.mjs" \
      --replace-fail '#!/usr/bin/env node' "#!$out/bin/node --env-file=${environmentFile}"
    chmod +x "$package/openclaw.mjs"
    ln -s ../node_modules/openclaw/openclaw.mjs "$out/bin/openclaw"
    OPENCLAW_HOME="$HOME" OPENCLAW_STATE_DIR="$HOME/state" \
      OPENCLAW_CONFIG_PATH="$HOME/state/openclaw.json" "$out/bin/openclaw" --version
  '';
  node = "${runtime}/bin/node";
  # Install only the CLI into the login profile so its Node stays private to
  # this runtime and does not shadow other tools' interpreters.
  client = pkgs.runCommand "openclaw" { } ''
    mkdir -p "$out/bin"
    ln -s ${runtime}/bin/openclaw "$out/bin/openclaw"
  '';
  # Changing a viewer must not rebuild Node or change the gateway unit.
  observer = pkgs.runCommand "openclaw-herdr-views" { } ''
    mkdir "$out"
    ln -s ${runtime}/node_modules "$out/node_modules"
    install -m 0444 ${src + "/native-discovery.mjs"} "$out/native-discovery.mjs"
    install -m 0444 ${src + "/herdr-views.mjs"} "$out/herdr-views.mjs"
  '';
in {
  options.loom.standaloneOpenclaw = {
    runtime = lib.mkOption {
      type = lib.types.package;
      internal = true;
      readOnly = true;
      default = runtime;
    };
    personalEnvironment = lib.mkOption {
      type = lib.types.attrsOf lib.types.str;
      internal = true;
      readOnly = true;
      default = personalEnvironment;
    };
    herdrDiscovery.enable = lib.mkEnableOption "show native specialist runs in Herdr";
  };

  config = lib.mkIf config.loom.standaloneOpenclaw.enable {
    users.users.agents.packages = [ client ];
    systemd.services.loom-openclaw-herdr = lib.mkIf config.loom.standaloneOpenclaw.herdrDiscovery.enable {
      description = "Show active OpenClaw conversations in Herdr";
      after = [ "loom-openclaw-personal.service" ];
      wantedBy = [ "multi-user.target" ];
      unitConfig.ConditionPathExists = "${access}/enabled";
      environment = {
        HOME = home;
        OPENCLAW_NO_AUTO_UPDATE = "1";
        CLAWHUB_DISABLE_TELEMETRY = "1";
        DO_NOT_TRACK = "1";
      };
      # The observer reads only session metadata. Its failure, shutdown or
      # upgrade must never own the gateway's lifetime or existing terminals.
      script = ''
        exec ${node} ${observer}/herdr-views.mjs \
          ${lib.escapeShellArg "${home}/.local/bin/hc"} ${client}/bin/openclaw ${lib.escapeShellArg home} \
          3>&2 </dev/null >/dev/null 2>&1
      '';
      serviceConfig = {
        User = "agents";
        WorkingDirectory = home;
        LoadCredential = "gateway:${access}/gateway";
        UMask = "0077";
        NoNewPrivileges = true;
        ProtectSystem = "full";
        PrivateDevices = true;
        LimitCORE = 0;
        Restart = "on-failure";
        RestartSec = 15;
        TimeoutStopSec = 10;
      };
    };
  };
}

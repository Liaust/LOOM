{ nixpkgs }:

let
  lib = import (nixpkgs + "/lib");
  goodnotes = "loom-goodnotes-webdav";
  zotero = "loom-zotero-webdav";
  evaluate = owners: (import (nixpkgs + "/nixos/lib/eval-config.nix") {
    system = "x86_64-linux";
    modules = [
      ../modules/loom-native-webdav.nix
      { system.stateVersion = "26.05"; boot.isContainer = true; }
      ({ pkgs, ... }: {
        loom.nativeWebdav = owners {
          goodnotes = {
            enable = true;
            package = pkgs.writeShellScriptBin "zotero-webdav" "exit 0 # Goodnotes fixture";
            uid = 41001;
            gid = 41101;
            dataRoot = "/mnt/dav fixture/Goodnotes Data";
            mountPoint = "/mnt/dav fixture";
            port = 18443;
            loginFile = "/run/dav-fixture/goodnotes.json";
            loginFormat = "json";
            passwordFile = "/run/dav-fixture/goodnotes-password";
          };
          zotero = {
            enable = true;
            package = pkgs.writeShellScriptBin "zotero-webdav" "exit 0 # Zotero fixture";
            uid = 41002;
            gid = 41102;
            dataRoot = "/mnt/second-dav/zotero";
            mountPoint = "/mnt/second-dav";
            port = 18444;
            loginFile = "/run/dav-fixture/zotero-login";
            passwordFile = "/run/dav-fixture/zotero-password";
          };
        };
      })
    ];
  }).config;
  off = evaluate (_: {});
  onlyGoodnotes = evaluate (fixture: { inherit (fixture) goodnotes; });
  onlyZotero = evaluate (fixture: { inherit (fixture) zotero; });
  absent = evaluate (_: { goodnotes.enable = true; });
  both = evaluate (fixture: fixture);
  invalidMount = evaluate (fixture: {
    goodnotes = fixture.goodnotes // { mountPoint = "/mnt/unrelated-dav"; };
  });
  invalidCredential = evaluate (fixture: {
    zotero = fixture.zotero // { passwordFile = "${fixture.zotero.dataRoot}/exposed"; };
  });
  units = both.systemd.services;
  good = units.${goodnotes}.serviceConfig;
  zot = units.${zotero}.serviceConfig;
  unitText = name: both.systemd.units."${name}.service".text;
  hasLine = name: line: lib.elem line (lib.splitString "\n" (unitText name));
  renderedExecutable = name: "${both.loom.nativeWebdav.${name}.package}/bin/zotero-webdav";
  hasExeContext = name: service:
    let
      refs = builtins.attrNames (builtins.getContext (renderedExecutable name));
    in refs != [] && lib.all (ref: builtins.hasAttr ref (builtins.getContext service.ExecStart)) refs;
  invalid = configuration: message:
    lib.any (check: check.message == message && !check.assertion) configuration.assertions;

  checks = {
    disabledAndIndependent =
      !(off.systemd.services ? ${goodnotes}) && !(off.systemd.services ? ${zotero})
      && onlyGoodnotes.systemd.services ? ${goodnotes} && !(onlyGoodnotes.systemd.services ? ${zotero})
      && onlyZotero.systemd.services ? ${zotero} && !(onlyZotero.systemd.services ? ${goodnotes})
      && !(builtins.tryEval absent.systemd.services.${goodnotes}.serviceConfig.ExecStart).success;
    pinnedPrograms =
      renderedExecutable "goodnotes" != renderedExecutable "zotero"
      && hasExeContext "goodnotes" good && hasExeContext "zotero" zot
      && good.ExecStart == ''"${renderedExecutable "goodnotes"}" "--exec-httpd" "--data-dir" "/mnt/dav fixture/Goodnotes Data" "--auth-file" "/run/${goodnotes}/htpasswd" "--port" "18443"''
      && zot.ExecStart == ''"${renderedExecutable "zotero"}" "--exec-httpd" "--data-dir" "/mnt/second-dav/zotero" "--auth-file" "/run/${zotero}/htpasswd" "--port" "18444"'';
    privateCredentials =
      good.User == "41001" && good.Group == "41101" && zot.User == "41002" && zot.Group == "41102"
      && good.LoadCredential == [ "login:/run/dav-fixture/goodnotes.json" "password:/run/dav-fixture/goodnotes-password" ]
      && zot.LoadCredential == [ "login:/run/dav-fixture/zotero-login" "password:/run/dav-fixture/zotero-password" ]
      && good.RuntimeDirectory == goodnotes && zot.RuntimeDirectory == zotero
      && lib.all (name: lib.hasInfix "htpasswd -niB -C 10 dav" units.${name}.preStart) [ goodnotes zotero ]
      && lib.hasInfix ".values.username" units.${goodnotes}.preStart
      && !lib.hasInfix ".values.username" units.${zotero}.preStart
      && invalid invalidCredential "${zotero} needs separate credential files outside the WebDAV data.";
    mountGuards =
      hasLine goodnotes ''RequiresMountsFor="/mnt/dav fixture"''
      && hasLine goodnotes ''RequiresMountsFor="/mnt/dav fixture/Goodnotes Data"''
      && hasLine goodnotes ''BindsTo=mnt-dav\x20fixture.mount''
      && hasLine goodnotes ''After=mnt-dav\x20fixture.mount''
      && hasLine goodnotes "AssertPathIsMountPoint=/mnt/dav fixture"
      && hasLine zotero "AssertPathIsDirectory=/mnt/second-dav/zotero"
      && hasLine goodnotes "AssertFileIsExecutable=${renderedExecutable "goodnotes"}"
      && invalid invalidMount "${goodnotes} data must be on its configured mount.";
    stableServiceLimits =
      good.ReadWritePaths == [ ''"/mnt/dav fixture/Goodnotes Data"'' ]
      && zot.ReadWritePaths == [ ''"/mnt/second-dav/zotero"'' ]
      && lib.all (name:
        let service = units.${name}.serviceConfig;
        in service.RuntimeDirectoryMode == "0700" && service.RuntimeDirectoryPreserve == "no"
          && service.ProtectSystem == "strict" && service.WorkingDirectory == "/"
          && service.MemoryMax == "256M" && service.UMask == "0077"
          && service.IPAddressDeny == "any" && service.IPAddressAllow == "localhost"
          && service.Restart == "on-failure" && service.RestartSec == 5
          && units.${name}.startLimitBurst == 5 && units.${name}.startLimitIntervalSec == 60
      ) [ goodnotes zotero ];
  };
in
{
  checks = builtins.mapAttrs (name: passed:
    if passed then true else throw "Native WebDAV check failed: ${name}"
  ) checks;
  preStart = {
    goodnotes = units.${goodnotes}.preStart;
    zotero = units.${zotero}.preStart;
  };
}

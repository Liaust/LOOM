{ config, lib, pkgs, utils, ... }:

let
  cfg = config.loom.nativeWebdav;
  under = parent: path: lib.hasPrefix "${parent}/" path;
  within = parent: path: parent == path || under parent path;
  goodnotesUnit = "loom-goodnotes-webdav";
  zoteroUnit = "loom-zotero-webdav";
  hostPath = lib.types.addCheck lib.types.str (path:
    !builtins.hasContext path && lib.hasPrefix "/" path
    && lib.all (part:
      part != "." && part != ".."
      && builtins.match "[^[:cntrl:]%\"\\\\]+" part != null
      && !lib.hasSuffix " " part
    ) (lib.splitString "/" (lib.removePrefix "/" path))
  );
  credentialPath = lib.types.addCheck hostPath (path:
    path != "/nix/store" && !under "/nix/store" path
  );
  serviceID = lib.types.addCheck (lib.types.ints.between 1 4294967294) (id: id != 65535);
  serviceOptions = name: {
    enable = lib.mkEnableOption "the native ${name} WebDAV service";
    package = lib.mkOption {
      type = lib.types.package;
      description = "Pinned ${name} package containing bin/zotero-webdav.";
    };
    uid = lib.mkOption { type = serviceID; description = "Existing numeric service UID."; };
    gid = lib.mkOption { type = serviceID; description = "Existing numeric service GID."; };
    dataRoot = lib.mkOption { type = hostPath; description = "Existing WebDAV data directory."; };
    mountPoint = lib.mkOption { type = hostPath; description = "Required mount containing the data directory."; };
    port = lib.mkOption { type = lib.types.ints.between 1 65535; description = "Existing loopback port."; };
    loginFile = lib.mkOption { type = credentialPath; description = "Private username or JSON configuration file."; };
    loginFormat = lib.mkOption {
      type = lib.types.enum [ "plain" "json" ];
      default = "plain";
      description = "A single username line or a JSON object with .values.username.";
    };
    passwordFile = lib.mkOption { type = credentialPath; description = "Separate private plaintext password file."; };
  };

  ownerUnit = name: description: owner:
    let
      executable = "${owner.package}/bin/zotero-webdav";
      authFile = "/run/${name}/htpasswd";
      mountUnit = "${utils.escapeSystemdPath owner.mountPoint}.mount";
    in lib.mkIf owner.enable {
      inherit description;
      wantedBy = [ "multi-user.target" ];
      bindsTo = [ mountUnit ];
      after = [ mountUnit ];
      startLimitIntervalSec = 60;
      startLimitBurst = 5;
      unitConfig = {
        RequiresMountsFor = map builtins.toJSON (lib.unique [ owner.mountPoint owner.dataRoot ]);
        AssertPathIsMountPoint = owner.mountPoint;
        AssertPathIsDirectory = owner.dataRoot;
        AssertFileIsExecutable = executable;
      };
      preStart = ''
        export LC_ALL=C
        umask 077

        fail() {
          printf '%s\n' "$1" >&2
          exit 1
        }

        require_real_directory() {
          local canonical
          [[ -d "$1" ]] || return 1
          IFS= read -r -d "" canonical < <(${pkgs.coreutils}/bin/realpath -ez -- "$1") \
            && [[ "$canonical" == "$1" ]]
        }

        mount_point=${lib.escapeShellArg owner.mountPoint}
        data_root=${lib.escapeShellArg owner.dataRoot}
        require_real_directory "$mount_point" || fail "WebDAV mount path is missing or indirect"
        require_real_directory "$data_root" || fail "WebDAV data path is missing or indirect"
        [[ -r "$data_root" && -w "$data_root" && -x "$data_root" ]] \
          || fail "WebDAV service account cannot use the data directory"

        read_line() {
          local value
          [[ -f "$1" && -r "$1" ]] || return 1
          if IFS= read -r -d "" value < "$1"; then
            return 1  # A NUL byte terminated the read.
          fi
          # Only plain login files are line-oriented. Never trim a password.
          if [[ $1 == "$CREDENTIALS_DIRECTORY/login" ]]; then
            case "$value" in
              *$'\r\n') value="''${value%$'\r\n'}" ;;
              *$'\n') value="''${value%$'\n'}" ;;
            esac
          fi
          [[ -n "$value" && "$value" != *[$'\r\n']* ]] || return 1
          builtin printf '%s' "$value"
        }

        [[ -n "''${CREDENTIALS_DIRECTORY:-}" ]] || fail "WebDAV credentials are unavailable"
        ${if owner.loginFormat == "json" then ''
          # Validate before converting JSON to a shell string, which cannot hold NUL.
          login=$(${pkgs.jq}/bin/jq -ser '
            if length == 1 then .[0] | .values.username else null end
            | select(type == "string" and (test("[[:cntrl:]]") | not))
          ' "$CREDENTIALS_DIRECTORY/login" 2>/dev/null) || fail "Invalid WebDAV login credential"
        '' else ''
          login=$(read_line "$CREDENTIALS_DIRECTORY/login") || fail "Invalid WebDAV login credential"
        ''}
        [[ "$login" =~ ^[a-zA-Z0-9._][a-zA-Z0-9._-]{0,63}$ ]] \
          || fail "Invalid WebDAV login credential"
        password=$(read_line "$CREDENTIALS_DIRECTORY/password") || fail "Invalid WebDAV password credential"
        [[ ''${#password} -le 72 ]] || fail "WebDAV password exceeds the bcrypt limit"

        # htpasswd requires a username argument. Hash with a fixed placeholder
        # and write the real username using the shell builtin so it stays out of argv.
        entry=$(builtin printf '%s' "$password" | ${pkgs.apacheHttpd}/bin/htpasswd -niB -C 10 dav 2>/dev/null) \
          || fail "Could not hash the WebDAV password"
        unset password
        hash="''${entry#dav:}"
        [[ "$entry" == dav:* && "$hash" =~ ^\$2[abxy]\$10\$[./A-Za-z0-9]{53}$ ]] \
          || fail "Unexpected WebDAV password hash format"

        auth_file=${lib.escapeShellArg authFile}
        temporary=$(${pkgs.coreutils}/bin/mktemp -- "$auth_file.XXXXXX")
        trap '${pkgs.coreutils}/bin/rm -f -- "$temporary"' EXIT
        builtin printf '%s:%s\n' "$login" "$hash" > "$temporary"
        ${pkgs.coreutils}/bin/mv -fT -- "$temporary" "$auth_file"
      '';
      serviceConfig = {
        Type = "exec";
        User = toString owner.uid;
        Group = toString owner.gid;
        WorkingDirectory = "/";
        LoadCredential = [ "login:${owner.loginFile}" "password:${owner.passwordFile}" ];
        RuntimeDirectory = name;
        RuntimeDirectoryMode = "0700";
        RuntimeDirectoryPreserve = "no";
        UMask = "0077";
        MemoryMax = "256M";
        LimitCORE = 0;
        ProtectSystem = "strict";
        ProtectHome = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = true;
        NoNewPrivileges = true;
        PrivateDevices = true;
        PrivateTmp = true;
        RestrictNamespaces = true;
        RestrictSUIDSGID = true;
        LockPersonality = true;
        CapabilityBoundingSet = "";
        ReadWritePaths = [ (builtins.toJSON owner.dataRoot) ];
        IPAccounting = true;
        IPAddressDeny = "any";
        IPAddressAllow = "localhost";
        RestrictAddressFamilies = [ "AF_UNIX" "AF_INET" "AF_INET6" ];
        Restart = "on-failure";
        RestartSec = 5;
        TimeoutStartSec = 30;
        TimeoutStopSec = 20;
        ExecStart = utils.escapeSystemdExecArgs [
          executable "--exec-httpd" "--data-dir" owner.dataRoot
          "--auth-file" authFile "--port" (toString owner.port)
        ];
      };
    };

  ownerAssertions = name: owner: lib.optionals owner.enable [
    {
      assertion = within owner.mountPoint owner.dataRoot;
      message = "${name} data must be on its configured mount.";
    }
    {
      assertion = owner.loginFile != owner.passwordFile
        && !within owner.dataRoot owner.loginFile && !within owner.dataRoot owner.passwordFile;
      message = "${name} needs separate credential files outside the WebDAV data.";
    }
    {
      assertion = lib.all (unit: !within owner.dataRoot "/run/${unit}") [ goodnotesUnit zoteroUnit ];
      message = "${name} data must not contain a WebDAV runtime directory.";
    }
  ];
in
{
  options.loom.nativeWebdav = {
    goodnotes = serviceOptions "Goodnotes";
    zotero = serviceOptions "Zotero";
  };

  config = {
    assertions = ownerAssertions goodnotesUnit cfg.goodnotes ++ ownerAssertions zoteroUnit cfg.zotero
      ++ lib.optionals (cfg.goodnotes.enable && cfg.zotero.enable) [
        {
          assertion = cfg.goodnotes.port != cfg.zotero.port;
          message = "Goodnotes and Zotero require distinct WebDAV ports.";
        }
        {
          assertion = !within cfg.goodnotes.dataRoot cfg.zotero.dataRoot
            && !within cfg.zotero.dataRoot cfg.goodnotes.dataRoot;
          message = "Goodnotes and Zotero require disjoint WebDAV data directories.";
        }
      ];

    systemd.services = {
      ${goodnotesUnit} = ownerUnit goodnotesUnit "Goodnotes WebDAV" cfg.goodnotes;
      ${zoteroUnit} = ownerUnit zoteroUnit "Zotero WebDAV" cfg.zotero;
    };
  };
}

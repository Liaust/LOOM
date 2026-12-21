{ config, lib, pkgs, ... }:

let
  cfg = config.loom.postgres.search;
  core = config.services.postgresql;
  limits = cfg.limits;

  service = "loom-search-postgres";
  bootstrap = "${service}-bootstrap";
  prepareExtensions = "${service}-prepare-extensions";
  socketDir = "/run/${service}";
  bootstrapSocket = "/run/${bootstrap}";
  port = 55432;
  database = "loom_search";
  admin = "loom_search_admin";
  owner = "loom_search_owner";
  writer = "loom_search_writer";
  reader = "loom_search_reader";

  platformAllowed = pkgs.stdenv.hostPlatform.system == "x86_64-linux";
  postgres = pkgs.postgresql_17;
  pgMajor = lib.versions.major postgres.version;
  pgSearch = pkgs.callPackage ../packages/pg-search-bin.nix { postgresql = postgres; };
  pg = "${postgres.withPackages (ps: [ ps.pgvector pgSearch ])}/bin";

  mount = cfg.mountPoint;
  storage = cfg.storageDir;
  pgdata = "${storage}/pgdata";
  pathsProvided = mount != null && storage != null;
  peers = [ cfg.writerUser cfg.readerUser ];
  peersProvided = lib.all (peer: peer != null) peers;
  budgetProvided = lib.all (value: value != null) [
    limits.memoryMiB
    limits.cpuPercent
    limits.readMiBPerSecond
    limits.writeMiBPerSecond
    limits.minFreeMiB
  ];

  inside = parent: path: parent == path || lib.hasPrefix "${parent}/" path;
  overlaps = first: second: inside first second || inside second first;
  normalized = path: lib.all (component: component != "." && component != "..") (lib.splitString "/" path);
  protectedPaths = [
    "/boot"
    "/dev"
    "/etc"
    "/nix"
    "/proc"
    "/run"
    "/sys"
    "/tmp"
    "/var/lib/postgresql"
    "/var/log"
    "/var/tmp"
    config.loom.dataDir
    config.loom.serviceRoot
    config.loom.storageRoot
  ] ++ lib.optionals core.enable [ (toString core.dataDir) ];
  coreSockets = lib.optionals core.enable (
    map lib.trim (lib.splitString "," (core.settings.unix_socket_directories or "/run/postgresql"))
  );
  reservedPeers = [
    "root"
    "postgres"
    service
    bootstrap
    config.loom.user
    config.loom.postgres.user
    config.loom.postgres.provenance.user
  ] ++ config.loom.postgres.adminUsers;
  validPeer = peer:
    !(lib.elem peer reservedPeers)
    && builtins.hasAttr peer config.users.users
    && config.users.users.${peer}.isSystemUser
    && config.users.users.${peer}.uid != 0;

  pathType = lib.types.nullOr (lib.types.strMatching "(/[a-zA-Z0-9._-]+)+");
  peerType = lib.types.nullOr (lib.types.strMatching "[a-z_][a-z0-9_-]{0,30}");
  budget = type: description: lib.mkOption {
    type = lib.types.nullOr type;
    default = null;
    inherit description;
  };

  configFiles = {
    "${service}/postgresql.conf".text = ''
      listen_addresses = ${"''"}
      port = ${toString port}
      unix_socket_directories = '${socketDir}'
      unix_socket_group = '${service}'
      unix_socket_permissions = 0770
      ssl = off
      max_connections = ${toString limits.maxConnections}
      shared_buffers = '${toString limits.sharedBuffersMiB}MB'
      work_mem = '4MB'
      maintenance_work_mem = '64MB'
      max_parallel_workers = 0
    '' + lib.optionalString cfg.preloadPgSearch ''
      shared_preload_libraries = 'pg_search'
    '';
    "${service}/pg_hba.conf".text = ''
      local all ${admin} peer map=search_admin
      local ${database} ${writer} peer map=search_writer
      local ${database} ${reader} peer map=search_reader
      local all all reject
    '';
    "${service}/pg_ident.conf".text = ''
      search_admin ${service} ${admin}
      search_writer ${cfg.writerUser} ${writer}
      search_reader ${cfg.readerUser} ${reader}
    '' + lib.optionalString cfg.enableRankedReader ''
      search_reader ${config.loom.user} ${reader}
    '';
  };
  configFile = name: config.environment.etc."${service}/${name}".source;
  serverArgs = "-c config_file=${configFile "postgresql.conf"}"
    + " -c hba_file=${configFile "pg_hba.conf"} -c ident_file=${configFile "pg_ident.conf"}";

  storageChecks = ''
    set -euo pipefail
    umask 077
    search_mount=${lib.escapeShellArg mount}
    search_storage=${lib.escapeShellArg storage}
    search_pgdata=${lib.escapeShellArg pgdata}

    fail() {
      echo "LOOM Search: $*" >&2
      exit 1
    }

    private_directory() {
      local directory="$1"
      test -d "$directory" &&
        test "$(realpath -e -- "$directory")" = "$directory" &&
        test "$(stat -c '%u:%a' -- "$directory")" = "$(id -u):700"
    }

    test "$(findmnt -rn -o TARGET --mountpoint "$search_mount")" = "$search_mount" ||
      fail "the declared Search mount is unavailable"
    test "$(realpath -e -- "$search_mount")" = "$search_mount" ||
      fail "the declared mount path must be canonical"

    # The Search account can write its private child, but cannot replace that
    # child or redirect any of the mount's parent directories.
    ancestor="$search_mount"
    while test "$ancestor" != /; do
      test "$(stat -c %u -- "$ancestor")" = 0 ||
        fail "the mount and its ancestors must be root-owned"
      mode=$(stat -c %a -- "$ancestor")
      (( (8#$mode & 0022) == 0 )) ||
        fail "the mount and its ancestors must not be group- or world-writable"
      ancestor=$(dirname -- "$ancestor")
    done

    private_directory "$search_storage" ||
      fail "provision the Search storage directory with the Search owner and mode 0700"
    test "$(stat -c %d -- "$search_storage")" = "$(stat -c %d -- "$search_mount")" ||
      fail "Search storage is on a different filesystem from its declared mount"
    free_kib=$(df --output=avail -k -- "$search_storage" | tail -n 1)
    (( free_kib >= ${toString (limits.minFreeMiB * 1024)} )) ||
      fail "the Search volume is below its startup free-space floor"

    regular_file() {
      test -f "$1" && test ! -L "$1"
    }

    read_search_identity() {
      private_directory "$search_pgdata" ||
        fail "Search PGDATA is missing or has unsafe ownership or permissions"
      test "$(stat -c %d -- "$search_pgdata")" = "$(stat -c %d -- "$search_storage")" ||
        fail "Search PGDATA is on a different filesystem from its storage directory"
      regular_file "$search_pgdata/PG_VERSION" &&
        test "$(cat "$search_pgdata/PG_VERSION")" = ${pgMajor} ||
        fail "Search requires PostgreSQL ${pgMajor} PGDATA"
      links=$(find "$search_pgdata" -mindepth 1 -maxdepth 1 -type l -print -quit)
      tablespaces=$(find "$search_pgdata/pg_tblspc" -mindepth 1 -print -quit)
      test -z "$links" && test -z "$tablespaces" ||
        fail "Search PGDATA must not redirect WAL or use external tablespaces"
      test ! -e "$search_pgdata/standby.signal" && test ! -e "$search_pgdata/recovery.signal" ||
        fail "Search requires an independent primary cluster"
      regular_file "$search_pgdata/postgresql.auto.conf" &&
        awk '/^[[:space:]]*[^#[:space:]]/ { invalid = 1 } END { exit invalid }' "$search_pgdata/postgresql.auto.conf" ||
        fail "Search settings must be managed by the module, not ALTER SYSTEM"
      search_control=$(${pg}/pg_controldata "$search_pgdata") ||
        fail "PostgreSQL could not read the Search control file"
      search_identity=$(awk -F ': *' '$1 == "Database system identifier" { print $2 }' <<< "$search_control")
      [[ "$search_identity" =~ ^[0-9]+$ ]] ||
        fail "the PostgreSQL system identifier could not be read"
    }

    require_stamp() {
      regular_file "$1" && test "$(cat "$1")" = "$search_identity" ||
        fail "Search cluster identity does not match its initialization record"
    }
  '';

  bootstrapSql = pkgs.writeText "loom-search-bootstrap.sql" ''
    CREATE ROLE ${owner} NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS;
    CREATE ROLE ${writer} LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS;
    CREATE ROLE ${reader} LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS;
    CREATE DATABASE ${database} OWNER ${owner};
    REVOKE ALL ON DATABASE ${database} FROM PUBLIC;
    GRANT CONNECT ON DATABASE ${database} TO ${writer}, ${reader};
  '';

  unitConfig = {
    RequiresMountsFor = [ mount ];
    AssertPathIsMountPoint = mount;
  };
  serviceConfig = {
    User = service;
    Group = service;
    UMask = "0077";
    PrivateTmp = true;
    ProtectSystem = "strict";
    ProtectHome = true;
    NoNewPrivileges = true;
    RestrictAddressFamilies = [ "AF_UNIX" ];
    ReadWritePaths = [ storage ];
    MemoryMax = "${toString limits.memoryMiB}M";
    CPUQuota = "${toString limits.cpuPercent}%";
    IOAccounting = true;
    IOReadBandwidthMax = "${mount} ${toString limits.readMiBPerSecond}M";
    IOWriteBandwidthMax = "${mount} ${toString limits.writeMiBPerSecond}M";
  };
in
{
  options.loom.postgres.search = {
    enable = lib.mkEnableOption "the independent, local-only LOOM Search PostgreSQL cluster";

    preloadPgSearch = lib.mkEnableOption ''
      preloading pinned pg_search in the independent LOOM Search cluster and
      exposing its manual extension preparation unit
    '';

    enableRankedReader = lib.mkEnableOption ''
      the Core daemon's read-only Search socket binding for authenticated
      ranked Notes requests
    '';

    mountPoint = lib.mkOption {
      type = pathType;
      default = null;
      description = "Explicit mounted filesystem for Search storage and I/O limits.";
    };
    storageDir = lib.mkOption {
      type = pathType;
      default = null;
      description = "Private 0700 directory owned by loom-search-postgres directly under the Search mount.";
    };
    writerUser = lib.mkOption {
      type = peerType;
      default = null;
      description = "Existing dedicated system account permitted to connect as the Search writer.";
    };
    readerUser = lib.mkOption {
      type = peerType;
      default = null;
      description = "Existing dedicated system account permitted to connect as the Search reader.";
    };
    bootstrapMode = lib.mkOption {
      type = lib.types.enum [ "none" "create" "adopt" ];
      default = "none";
      description = ''
        Expose a manually started bootstrap unit. Create requires empty storage.
        Adopt accepts a previously initialized Search cluster with its PGDATA
        identity stamp, in otherwise empty storage. Normal startup only opens
        storage already enrolled by this unit.
      '';
    };
    limits = {
      memoryMiB = budget lib.types.ints.positive "Search cgroup memory ceiling in MiB.";
      cpuPercent = budget (lib.types.ints.between 1 800) "Search CPU quota as a percentage of one CPU.";
      readMiBPerSecond = budget lib.types.ints.positive "Search device read ceiling in MiB per second.";
      writeMiBPerSecond = budget lib.types.ints.positive "Search device write ceiling in MiB per second.";
      minFreeMiB = budget lib.types.ints.positive "Required free MiB at startup. This is a startup floor, not a disk quota.";
      maxConnections = lib.mkOption {
        type = lib.types.ints.between 6 100;
        default = 16;
        description = "Maximum PostgreSQL connections including reserved administrative slots.";
      };
      sharedBuffersMiB = lib.mkOption {
        type = lib.types.ints.between 16 1024;
        default = 128;
        description = "PostgreSQL shared buffer pool in MiB.";
      };
    };
  };

  config = lib.mkIf cfg.enable (lib.mkMerge [
    {
      assertions = [
        {
          assertion = platformAllowed && pgMajor == "17";
          message = "LOOM Search requires the pinned PostgreSQL 17 and x86_64 Linux extensions.";
        }
        {
          assertion = pathsProvided && normalized mount && normalized storage && dirOf storage == mount
            && lib.all (path: !(overlaps mount path)) protectedPaths;
          message = "LOOM Search requires a separate mount with a canonical storage directory directly beneath it.";
        }
        {
          assertion = lib.all (path: !(overlaps socketDir path) && !(overlaps bootstrapSocket path)) coreSockets;
          message = "LOOM Search sockets must not overlap Core PostgreSQL socket directories.";
        }
        {
          assertion = peersProvided && cfg.writerUser != cfg.readerUser && lib.all validPeer peers;
          message = "LOOM Search requires distinct dedicated writer and reader system users outside Core and cluster administration.";
        }
        {
          assertion = !cfg.enableRankedReader || (cfg.preloadPgSearch && config.loom.enable && config.loom.postgres.enable
            && config.loom.user != "root" && config.loom.user != "postgres");
          message = "LOOM Search ranked reading requires pinned pg_search and the ordinary local Core service.";
        }
        {
          assertion = budgetProvided && limits.memoryMiB >= 2 * limits.sharedBuffersMiB + 64;
          message = "LOOM Search requires an explicit CPU, I/O, memory and free-space budget with room beyond shared buffers.";
        }
      ];
    }
    (lib.mkIf (platformAllowed && pathsProvided && peersProvided && budgetProvided) {
      users.groups.${service}.members = peers;
      users.users.${service} = {
        isSystemUser = true;
        group = service;
      };
      environment.etc = configFiles;

      systemd.services.loomd = lib.mkIf cfg.enableRankedReader {
        environment.LOOM_RANKED_NOTES_SEARCH_DSN = "postgresql://${reader}@/${database}?host=${socketDir}&port=${toString port}";
        serviceConfig.SupplementaryGroups = [ service ];
      };

      systemd.services.${service} = {
        description = "LOOM Search PostgreSQL";
        wantedBy = [ "multi-user.target" ];
        environment.LC_ALL = "C";
        path = [ pkgs.coreutils pkgs.findutils pkgs.gawk pkgs.util-linux ];
        unitConfig = unitConfig // {
          StartLimitIntervalSec = "5min";
          StartLimitBurst = 3;
        };
        preStart = storageChecks + ''
          read_search_identity
          require_stamp "$search_pgdata/.loom-search-id"
          require_stamp "$search_storage/.loom-search-id"
        '';
        serviceConfig = serviceConfig // {
          Type = "exec";
          RuntimeDirectory = service;
          RuntimeDirectoryMode = "0750";
          ExecStart = "${pg}/postgres -D ${pgdata} ${serverArgs}";
          KillSignal = "SIGINT";
          KillMode = "mixed";
          TimeoutStopSec = "90s";
          Restart = "on-failure";
          RestartSec = "15s";
        };
      };

      systemd.services.${prepareExtensions} = lib.mkIf cfg.preloadPgSearch {
        description = "Prepare pinned extensions in the running LOOM Search cluster";
        after = [ "${service}.service" ];
        unitConfig.Requisite = [ "${service}.service" ];
        restartIfChanged = false;
        stopIfChanged = false;
        serviceConfig = {
          Type = "oneshot";
          inherit (serviceConfig) User Group UMask PrivateTmp ProtectSystem ProtectHome
            NoNewPrivileges RestrictAddressFamilies;
          TimeoutStartSec = "2min";
          ExecStart = "${pkgs.coreutils}/bin/env -i LC_ALL=C PGCONNECT_TIMEOUT=5 PGPASSFILE=/dev/null"
            + " ${pg}/psql --no-psqlrc --no-password --host=${socketDir} --port=${toString port}"
            + " --username=${admin} --dbname=${database} --set=ON_ERROR_STOP=1"
            + " --file=${../files/search-postgres/prepare-extensions.sql}";
        };
      };

      systemd.services.${bootstrap} = lib.mkIf (cfg.bootstrapMode != "none") {
        description = "Explicit LOOM Search cluster ${cfg.bootstrapMode}";
        inherit unitConfig;
        environment.LC_ALL = "C";
        path = [ pkgs.coreutils pkgs.findutils pkgs.gawk pkgs.util-linux ];
        serviceConfig = serviceConfig // {
          Type = "oneshot";
          RuntimeDirectory = bootstrap;
          RuntimeDirectoryMode = "0700";
          TimeoutStartSec = "5min";
          TimeoutStopSec = "90s";
        };

        script = storageChecks + ''
          write_stamp() {
            local pending
            pending=$(mktemp "$1.XXXXXX")
            printf '%s\n' "$search_identity" > "$pending"
            mv -T -- "$pending" "$1"
            sync -f "$search_storage"
          }

          exec 9<"$search_storage"
          flock -n 9 || fail "another bootstrap is in progress"
        '' + lib.optionalString (cfg.bootstrapMode == "create") ''
          unexpected=$(find "$search_storage" -mindepth 1 -maxdepth 1 -print -quit)
          test -z "$unexpected" ||
            fail "creation requires empty Search storage"

          ${pg}/initdb -D "$search_pgdata" --username=${admin} --encoding=UTF8 --locale=C \
            --auth-local=peer --auth-host=reject --no-clean
          stop_bootstrap_server() {
            ${pg}/pg_ctl -D "$search_pgdata" -w -t 45 -m fast stop
          }
          trap 'stop_bootstrap_server || true' EXIT
          ${pg}/pg_ctl -D "$search_pgdata" -w -t 45 \
            -o '${serverArgs} -c unix_socket_directories=${bootstrapSocket}' start
          ${pg}/psql -X --no-password -h ${bootstrapSocket} -p ${toString port} -U ${admin} \
            -d postgres -v ON_ERROR_STOP=1 -f ${bootstrapSql}
          stop_bootstrap_server
          trap - EXIT

          read_search_identity
          write_stamp "$search_pgdata/.loom-search-id"
        '' + lib.optionalString (cfg.bootstrapMode == "adopt") ''
          unexpected=$(find "$search_storage" -mindepth 1 -maxdepth 1 ! -name pgdata -print -quit)
          test -z "$unexpected" ||
            fail "adoption requires otherwise empty Search storage"
          read_search_identity
          test ! -e "$search_pgdata/postmaster.pid" &&
            test "$(awk -F ': *' '$1 == "Database cluster state" { print $2 }' <<< "$search_control")" = "shut down" ||
            fail "adoption requires a cleanly stopped Search cluster"
          require_stamp "$search_pgdata/.loom-search-id"
        '' + ''
          write_stamp "$search_storage/.loom-search-id"
        '';
      };
    })
  ]);
}

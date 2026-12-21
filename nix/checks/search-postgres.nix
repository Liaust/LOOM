{ nixpkgs }:

let
  lib = import (nixpkgs + "/lib");
  search = "loom-search-postgres";
  bootstrap = "${search}-bootstrap";
  prepare = "${search}-prepare-extensions";
  mount = "/mnt/search-fixture";
  storage = "${mount}/data";

  fixture = {
    enable = true;
    mountPoint = mount;
    storageDir = storage;
    writerUser = "fixture_writer";
    readerUser = "fixture_reader";
    limits = {
      memoryMiB = 512;
      cpuPercent = 80;
      readMiBPerSecond = 16;
      writeMiBPerSecond = 8;
      minFreeMiB = 512;
      maxConnections = 12;
    };
  };

  coreFixture = {
    system.stateVersion = "25.11";
    loom = {
      enable = true;
      postgres.enable = true;
      postgres.pgSearch.enable = true;
      notesSearchBackend = "pg_search";
    };
    services.postgresql.dataDir = "/mnt/core-fixture/data";
    services.postgresql.settings.unix_socket_directories = "/run/core-fixture";
    systemd.services.loomd.script = "true";
    users.users = {
      fixture_writer = { isSystemUser = true; group = "nogroup"; };
      fixture_reader = { isSystemUser = true; group = "nogroup"; };
      fixture_normal = { isNormalUser = true; };
    };
  };
  # Evaluate the existing Core module without the new import as the disabled
  # reference. Compare owned outputs without building a NixOS system.
  coreWithoutSearch = args@{ config, lib, pkgs, ... }:
    builtins.removeAttrs (import ../modules/loom-postgres.nix args) [ "imports" ];
  evaluate = { settings ? {}, system ? "x86_64-linux", postgresModule ? ../modules/loom-postgres.nix }:
    (import (nixpkgs + "/nixos/lib/eval-config.nix") {
      inherit system;
      modules = [
        ../modules/loom-base.nix
        postgresModule
        coreFixture
        settings
      ];
    }).config;
  withSearch = options: evaluate { settings.loom.postgres.search = options; };

  coreView = config: {
    postgres = with config.services.postgresql; {
      inherit enable enableTCPIP ensureDatabases ensureUsers authentication identMap settings;
      dataDir = toString dataDir;
      package = toString package;
    };
    setup = with config.systemd.services.postgresql-setup; {
      inherit after requires wants script serviceConfig unitConfig;
    };
    server = with config.systemd.services.postgresql; {
      inherit after requires wants wantedBy serviceConfig unitConfig;
    };
    loomd = with config.systemd.services.loomd; { inherit after requires wants wantedBy unitConfig; };
    env = config.environment.etc."loom/loom.env".text;
    # NixOS can repeat a package already present when adding an OS account.
    # Check that Search brings no new packages into the shared system profile.
    packages = lib.unique (lib.sort builtins.lessThan (map toString config.environment.systemPackages));
  };
  inventory = config: {
    users = builtins.attrNames config.users.users;
    groups = builtins.attrNames config.users.groups;
    units = builtins.attrNames config.systemd.services;
    etc = builtins.attrNames config.environment.etc;
    packages = map toString config.environment.systemPackages;
  };
  searchAssertions = config:
    map (entry: entry.message) (builtins.filter (
      entry: !entry.assertion && lib.hasPrefix "LOOM Search" entry.message
    ) config.assertions);
  rejects = prefix: config: lib.any (lib.hasPrefix prefix) (searchAssertions config);

  reference = evaluate { postgresModule = coreWithoutSearch; };
  disabled = evaluate {};
  configuredButDisabled = withSearch (fixture // { enable = false; bootstrapMode = "create"; preloadPgSearch = true; });
  enabled = withSearch fixture;
  optedIn = withSearch (fixture // { preloadPgSearch = true; });
  ranked = withSearch (fixture // { preloadPgSearch = true; enableRankedReader = true; });
  independent = evaluate {
    settings.loom = {
      postgres = { enable = lib.mkForce false; search = fixture // { preloadPgSearch = true; }; };
      enable = lib.mkForce false;
    };
  };
  create = withSearch (fixture // { bootstrapMode = "create"; });
  adopt = withSearch (fixture // { bootstrapMode = "adopt"; });
  unsupported = evaluate {
    system = "aarch64-linux";
    settings = {
      loom.postgres.pgSearch.enable = lib.mkForce false;
      loom.notesSearchBackend = lib.mkForce "native";
      loom.postgres.search = fixture // { preloadPgSearch = true; };
    };
  };

  unit = enabled.systemd.services.${search};
  settings = unit.serviceConfig;
  conf = enabled.environment.etc."${search}/postgresql.conf".text;
  hba = enabled.environment.etc."${search}/pg_hba.conf".text;
  ident = enabled.environment.etc."${search}/pg_ident.conf".text;
  preparation = optedIn.systemd.services.${prepare};
  preparationSql = ../files/search-postgres/prepare-extensions.sql;
  optedInServer = optedIn.systemd.services.${search};
  socketCollision = evaluate {
    settings = {
      loom.postgres.search = fixture;
      services.postgresql.settings.unix_socket_directories = lib.mkForce "/run/core-fixture, /run/${search}";
    };
  };
  manual = unit: unit.wantedBy == [] && unit.requiredBy == []
    && unit.requires == [] && unit.wants == [] && unit.after == []
    && unit.serviceConfig.Type == "oneshot"
    && unit.serviceConfig.RuntimeDirectory == bootstrap
    && unit.serviceConfig.RuntimeDirectoryMode == "0700";
  tests = {
    disabled_is_inert = coreView disabled == coreView reference
      && inventory disabled == inventory reference
      && inventory configuredButDisabled == inventory reference;
    enabled_preserves_core = coreView enabled == coreView disabled;
    ranked_reader_is_separate_and_optional =
      let
        loomd = ranked.systemd.services.loomd;
        rankedIdent = ranked.environment.etc."${search}/pg_ident.conf".text;
      in
      !(enabled.systemd.services.loomd.environment ? LOOM_RANKED_NOTES_SEARCH_DSN)
      && searchAssertions ranked == []
      && rejects "LOOM Search ranked reading" (withSearch (fixture // { enableRankedReader = true; }))
      && loomd.environment.LOOM_RANKED_NOTES_SEARCH_DSN == "postgresql://loom_search_reader@/loom_search?host=/run/${search}&port=55432"
      && loomd.serviceConfig.SupplementaryGroups == [ search ]
      && loomd.requires == enabled.systemd.services.loomd.requires
      && loomd.after == enabled.systemd.services.loomd.after
      && ranked.environment.etc."${search}/pg_hba.conf".text == hba
      && ranked.users.groups.${search}.members == enabled.users.groups.${search}.members
      && rankedIdent == ident + "search_reader ${ranked.loom.user} loom_search_reader\n";
    preload_is_explicit_and_search_only = !(enabled.systemd.services ? ${prepare})
      && !(create.systemd.services ? ${prepare}) && !(adopt.systemd.services ? ${prepare})
      && searchAssertions optedIn == []
      && coreView optedIn == coreView disabled
      && optedIn.environment.etc."${search}/postgresql.conf".text == conf + "shared_preload_libraries = 'pg_search'\n"
      && optedIn.environment.etc."${search}/pg_hba.conf".text == hba
      && optedIn.environment.etc."${search}/pg_ident.conf".text == ident
      && optedInServer.preStart == unit.preStart
      && builtins.removeAttrs optedInServer.serviceConfig [ "ExecStart" ] == builtins.removeAttrs settings [ "ExecStart" ];
    preparation_is_manual_and_requires_running_search = preparation.wantedBy == [] && preparation.requiredBy == []
      && preparation.requires == [] && preparation.wants == []
      && preparation.after == [ "${search}.service" ] && preparation.unitConfig.Requisite == [ "${search}.service" ]
      && preparation.serviceConfig.Type == "oneshot" && !preparation.restartIfChanged && !preparation.stopIfChanged
      && optedInServer.wantedBy == unit.wantedBy && optedInServer.requires == unit.requires
      && optedInServer.wants == unit.wants && optedInServer.after == unit.after
      && !(optedIn.systemd.services ? ${bootstrap});
    preparation_uses_only_the_pinned_client_and_search_socket =
      let
        client = preparation.serviceConfig;
        exec = client.ExecStart;
      in
      client.User == settings.User && client.Group == settings.Group && client.UMask == "0077"
      && client.PrivateTmp && client.ProtectHome && client.NoNewPrivileges && client.ProtectSystem == "strict"
      && client.RestrictAddressFamilies == [ "AF_UNIX" ] && !(client ? ReadWritePaths)
      && client.TimeoutStartSec == "2min"
      && lib.hasInfix "/bin/env -i LC_ALL=C PGCONNECT_TIMEOUT=5 PGPASSFILE=/dev/null " exec
      && lib.hasInfix "-postgresql-and-plugins-17." exec
      && lib.hasSuffix "/bin/psql --no-psqlrc --no-password --host=/run/${search} --port=55432 --username=loom_search_admin --dbname=loom_search --set=ON_ERROR_STOP=1 --file=${preparationSql}" exec;
    pg_search_uses_its_control_file_schema = lib.hasInfix
      "CREATE EXTENSION pg_search VERSION '0.25.11';" (builtins.readFile preparationSql);
    independent_of_core = searchAssertions enabled == [] && searchAssertions independent == []
      && !independent.services.postgresql.enable && independent.systemd.services ? ${search}
      && independent.systemd.services.${prepare}.unitConfig.Requisite == [ "${search}.service" ]
      && unit.wantedBy == [ "multi-user.target" ] && unit.after == [] && unit.requires == [] && unit.wants == [];
    service_is_local_only = lib.hasInfix "listen_addresses = ''" conf
      && lib.hasInfix "unix_socket_directories = '/run/${search}'" conf
      && lib.hasInfix "unix_socket_permissions = 0770" conf
      && lib.hasInfix "port = 55432" conf
      && !(lib.hasInfix "shared_preload_libraries" conf)
      && settings.RestrictAddressFamilies == [ "AF_UNIX" ]
      && settings.RuntimeDirectory == search && settings.RuntimeDirectoryMode == "0750";
    peer_roles_are_separate = settings.User == search && settings.Group == search
      && enabled.users.users.${search}.isSystemUser
      && enabled.users.groups.${search}.members == [ "fixture_writer" "fixture_reader" ]
      && hba == ''
        local all loom_search_admin peer map=search_admin
        local loom_search loom_search_writer peer map=search_writer
        local loom_search loom_search_reader peer map=search_reader
        local all all reject
      ''
      && ident == ''
        search_admin loom-search-postgres loom_search_admin
        search_writer fixture_writer loom_search_writer
        search_reader fixture_reader loom_search_reader
      '';
    startup_only_opens_enrolled_storage = !(enabled.systemd.services ? ${bootstrap})
      && lib.hasInfix "-postgresql-and-plugins-17." settings.ExecStart
      && lib.hasInfix "-D ${storage}/pgdata" settings.ExecStart
      && lib.hasInfix "require_stamp \"$search_pgdata/.loom-search-id\"" unit.preStart
      && lib.hasInfix "require_stamp \"$search_storage/.loom-search-id\"" unit.preStart
      && lib.hasInfix "PG_VERSION" unit.preStart
      && !(lib.hasInfix "/initdb" unit.preStart)
      && !(lib.hasInfix "write_stamp" unit.preStart);
    create_and_adopt_are_manual =
      let
        createUnit = create.systemd.services.${bootstrap};
        adoptUnit = adopt.systemd.services.${bootstrap};
      in
      manual createUnit && manual adoptUnit
      && lib.hasInfix "creation requires empty Search storage" createUnit.script
      && lib.hasInfix "/initdb" createUnit.script
      && lib.hasInfix "--auth-local=peer --auth-host=reject" createUnit.script
      && lib.hasInfix "adoption requires otherwise empty Search storage" adoptUnit.script
      && lib.hasInfix "adoption requires a cleanly stopped Search cluster" adoptUnit.script
      && lib.hasInfix "require_stamp \"$search_pgdata/.loom-search-id\"" adoptUnit.script
      && !(lib.hasInfix "/initdb" adoptUnit.script)
      && !(lib.hasInfix "/pg_ctl" adoptUnit.script);
    dedicated_mount_and_startup_budget = unit.unitConfig.RequiresMountsFor == [ mount ]
      && unit.unitConfig.AssertPathIsMountPoint == mount
      && lib.hasInfix "findmnt" unit.preStart
      && lib.hasInfix "private_directory \"$search_storage\"" unit.preStart
      && lib.hasInfix "free_kib >= 524288" unit.preStart
      && settings.ReadWritePaths == [ storage ]
      && settings.MemoryMax == "512M" && settings.CPUQuota == "80%"
      && settings.IOReadBandwidthMax == "${mount} 16M" && settings.IOWriteBandwidthMax == "${mount} 8M"
      && lib.hasInfix "max_connections = 12" conf && lib.hasInfix "shared_buffers = '128MB'" conf
      && settings.Restart == "on-failure" && unit.unitConfig.StartLimitBurst == 3;
    incompatible_paths_are_rejected =
      rejects "LOOM Search requires a separate mount" (withSearch (fixture // {
        mountPoint = "/mnt/core-fixture";
        storageDir = "/mnt/core-fixture/search";
      }))
      && rejects "LOOM Search requires a separate mount" (withSearch (fixture // { storageDir = "${mount}/../data"; }))
      && rejects "LOOM Search requires a separate mount" (withSearch (fixture // { mountPoint = null; }))
      && rejects "LOOM Search sockets must not overlap" socketCollision;
    missing_or_small_budgets_are_rejected =
      rejects "LOOM Search requires an explicit" (withSearch (fixture // { limits = {}; }))
      && rejects "LOOM Search requires an explicit" (withSearch (fixture // {
        limits = fixture.limits // { memoryMiB = 200; };
      }));
    incompatible_platform_is_rejected = rejects "LOOM Search requires the pinned" unsupported
      && !(unsupported.systemd.services ? ${search}) && !(unsupported.systemd.services ? ${prepare});
    unsafe_peers_are_rejected = lib.all (
      option: rejects "LOOM Search requires distinct" (withSearch (fixture // option))
    ) [
      { readerUser = "root"; }
      { readerUser = "postgres"; }
      { readerUser = "loom"; }
      { readerUser = "loomadmin"; }
      { readerUser = "fixture_writer"; }
      { readerUser = "fixture_normal"; }
      { readerUser = "missing_service_user"; }
    ];
  };
in
lib.mapAttrs (name: passed: if passed then true else throw "Search PostgreSQL check failed: ${name}") tests

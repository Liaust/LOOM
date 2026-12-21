{ nixpkgs }:

let
  lib = import (nixpkgs + "/lib");
  name = "loom-legacy-search-maintenance";
  search = "loom-search-postgres";
  prerequisites = [ "postgresql.service" "postgresql-setup.service" ];
  legacy = {
    notesSearchBackend = "pg_search";
    postgres.pgSearch.enable = true;
  };
  standalone = {
    enable = true;
    mountPoint = "/mnt/search-fixture";
    storageDir = "/mnt/search-fixture/data";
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
  evaluate = { settings ? {}, system ? "x86_64-linux" }:
    (import (nixpkgs + "/nixos/lib/eval-config.nix") {
      inherit system;
      modules = [
        ../modules/loom-base.nix
        ../modules/loom-postgres.nix
        {
          system.stateVersion = "25.11";
          loom.enable = true;
          loom.postgres = { enable = true; database = "fixture_core"; };
          services.postgresql.dataDir = "/mnt/core-fixture/data";
          services.postgresql.settings = {
            unix_socket_directories = "/run/core-fixture";
            port = 5433;
          };
          systemd.services.loomd.script = "true";
          users.users = {
            fixture_writer = { isSystemUser = true; group = "nogroup"; };
            fixture_reader = { isSystemUser = true; group = "nogroup"; };
          };
        }
        settings
      ];
    }).config;
  native = evaluate {};
  packagedNative = evaluate { settings.loom.postgres.pgSearch.enable = true; };
  missingPackage = evaluate { settings.loom.notesSearchBackend = "pg_search"; };
  unsupported = evaluate { settings.loom = legacy; system = "aarch64-linux"; };
  legacyCore = evaluate { settings.loom = legacy; };
  separate = evaluate { settings.loom.postgres.search = standalone; };
  separateWithLegacy = evaluate {
    settings.loom = lib.recursiveUpdate legacy { postgres.search = standalone; };
  };
  unit = legacyCore.systemd.services.${name};
  setup = legacyCore.systemd.services.postgresql-setup;
  core = legacyCore.systemd.services.postgresql;
  references = unit: unit.after ++ unit.before ++ unit.requires ++ unit.wants
    ++ unit.wantedBy ++ unit.requiredBy ++ unit.partOf ++ unit.bindsTo;
  hasNoReverseEdge = unit: !(lib.elem "${name}.service" (references unit));
  hasFailure = message: config: lib.any (entry: entry.message == message && !entry.assertion) config.assertions;
  tests = {
    only_selected_for_legacy_core = !(native.systemd.services ? ${name})
      && !(packagedNative.systemd.services ? ${name})
      && !(missingPackage.systemd.services ? ${name})
      && !(separate.systemd.services ? ${name})
      && separate.systemd.services ? ${search}
      && separateWithLegacy.systemd.services.${name}.script == unit.script
      && hasNoReverseEdge separateWithLegacy.systemd.services.${search};
    core_keeps_required_setup_and_package_guards = setup.script == native.systemd.services.postgresql-setup.script
      && !(lib.hasInfix "pg_search" setup.script)
      && lib.hasInfix "CREATE EXTENSION IF NOT EXISTS vector;" setup.script
      && lib.hasInfix "refresh-collations.sql" setup.script
      && lib.elem "postgresql-setup.service" legacyCore.systemd.services.loomd.requires
      && legacyCore.services.postgresql.settings.shared_preload_libraries == "pg_search"
      && lib.elem "mbind" core.serviceConfig.SystemCallFilter
      && hasFailure "Notes BM25 requires the pinned pg_search host extension." missingPackage
      && hasFailure "The pinned pg_search backend requires PostgreSQL 17, pgvector and x86_64 Linux." unsupported;
    manual_requires_existing_core_setup = unit.after == prerequisites
      && unit.unitConfig.Requisite == prerequisites
      && references unit == prerequisites
      && unit.restartTriggers == []
      && !unit.restartIfChanged && !unit.stopIfChanged
      && !(legacyCore.systemd.timers ? ${name})
      && hasNoReverseEdge setup && hasNoReverseEdge core
      && hasNoReverseEdge legacyCore.systemd.services.loomd
      && hasNoReverseEdge legacyCore.systemd.targets.postgresql;
    uses_core_postgres_peer = unit.serviceConfig.User == "postgres"
      && unit.serviceConfig.Group == "postgres"
      && unit.serviceConfig.Type == "oneshot"
      && unit.serviceConfig.RestrictAddressFamilies == [ "AF_UNIX" ]
      && lib.hasInfix "env -i " unit.script
      && lib.hasInfix "/bin/psql -X --no-password" unit.script
      && lib.hasInfix "--username=postgres" unit.script
      && lib.hasInfix "--host=/run/core-fixture" unit.script
      && lib.hasInfix ("--dbname=" + lib.escapeShellArg "dbname='fixture_core'") unit.script
      && lib.hasInfix "--port=5433" unit.script
      && !(lib.hasInfix search unit.script);
    exact_extension_version_or_rollback = lib.hasInfix "--set=ON_ERROR_STOP=1" unit.script
      && lib.hasInfix "BEGIN;\nSET LOCAL search_path = pg_catalog;" unit.script
      && lib.hasInfix "CREATE EXTENSION IF NOT EXISTS pg_search VERSION '0.25.11';" unit.script
      && lib.hasInfix "extname = 'pg_search' AND extversion = '0.25.11'" unit.script
      && lib.hasInfix "RAISE EXCEPTION 'pinned pg_search version mismatch';" unit.script
      && lib.hasInfix "COMMIT;" unit.script
      && !(lib.hasInfix "ALTER EXTENSION" unit.script) && !(lib.hasInfix "DROP EXTENSION" unit.script);
  };
in
lib.mapAttrs (name: passed: if passed then true else throw "Legacy search maintenance check failed: ${name}") tests

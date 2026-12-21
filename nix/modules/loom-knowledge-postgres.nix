{ config, lib, ... }:

let
  cfg = config.loom;
  pg = cfg.postgres;
  settings = config.services.postgresql.settings;
  socket = lib.findFirst (lib.hasPrefix "/") "" (
    map lib.trim (lib.splitString "," (settings.unix_socket_directories or "/run/postgresql"))
  );
in
{
  options.loom.postgres.knowledge.enable =
    lib.mkEnableOption "the local PostgreSQL Knowledge database for trusted agent runtimes";

  config = lib.mkIf pg.knowledge.enable {
    assertions = [
      {
        assertion = cfg.enable && pg.enable && socket != "";
        message = "LOOM Knowledge requires the local PostgreSQL service and a filesystem socket.";
      }
      {
        assertion = !(lib.elem "loom_knowledge" [ pg.database pg.provenance.database ])
          && !(lib.elem "loom_knowledge" ([ pg.user pg.provenance.user ] ++ pg.adminUsers));
        message = "LOOM Knowledge database and role must be distinct from operational databases and roles.";
      }
    ];

    services.postgresql = {
      ensureDatabases = [ "loom_knowledge" ];
      ensureUsers = [ { name = "loom_knowledge"; } ];
      authentication = lib.mkBefore ''
        local "loom_knowledge" "loom_knowledge" peer map=loom_knowledge_agents
        local all "loom_knowledge" reject
      '';
      identMap = lib.mkAfter ''
        loom_knowledge_agents agents loom_knowledge
        loom_knowledge_agents ${cfg.user} loom_knowledge
      '';
    };

    systemd.services.postgresql-setup.script = lib.mkAfter ''
      psql -X -v ON_ERROR_STOP=1 -d loom_knowledge \
        -f ${../files/postgresql/knowledge-access.sql} \
        -c 'SET SESSION AUTHORIZATION loom_knowledge' -f ${../files/postgresql/knowledge-schema.sql}
    '';

    # Include the database in the existing nightly job as soon as it exists.
    systemd.services.loomd.environment.LOOM_KNOWLEDGE_DB_URL =
      "postgresql://loom_knowledge@/loom_knowledge?host=${socket}&port=${toString (settings.port or 5432)}&sslmode=disable";
  };
}

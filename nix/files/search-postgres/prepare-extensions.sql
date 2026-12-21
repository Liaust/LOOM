BEGIN;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '90s';
SET LOCAL transaction_timeout = '100s';

-- Serialize preparation attempts before reading the extension catalogs.
SELECT pg_advisory_xact_lock(55432, 1);

DO $prepare$
DECLARE
    admin CONSTANT name := 'loom_search_admin';
    owner CONSTANT name := 'loom_search_owner';
    writer CONSTANT name := 'loom_search_writer';
    reader CONSTANT name := 'loom_search_reader';
    bootstrap_superuser CONSTANT oid := 10;
    target oid;
    expected record;
    installed oid;
BEGIN
    IF current_database() <> 'loom_search' OR session_user <> admin OR current_user <> admin
       OR inet_server_addr() IS NOT NULL OR inet_client_addr() IS NOT NULL OR pg_is_in_recovery()
       OR current_setting('port') <> '55432'
       OR current_setting('unix_socket_directories') <> '/run/loom-search-postgres'
       OR current_setting('listen_addresses') <> ''
       OR current_setting('server_version_num') <> '170011'
       OR current_setting('shared_preload_libraries') <> 'pg_search' THEN
        RAISE EXCEPTION 'expected the pinned, preloaded LOOM Search primary on its private socket';
    END IF;

    SELECT d.oid INTO target
    FROM pg_database d JOIN pg_roles r ON r.oid = d.datdba
    WHERE d.datname = current_database() AND r.rolname = owner;

    IF target IS NULL OR NOT EXISTS (
        SELECT FROM pg_roles WHERE rolname = admin AND oid = bootstrap_superuser AND rolcanlogin AND rolsuper
    ) OR EXISTS (
        SELECT FROM pg_roles WHERE rolsuper AND oid <> bootstrap_superuser
    ) OR (SELECT count(*) FROM pg_roles
          WHERE rolname IN (owner, writer, reader) AND rolcanlogin = (rolname <> owner)
            AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolinherit OR rolreplication OR rolbypassrls)
    ) <> 3 OR EXISTS (
        SELECT FROM pg_auth_members m JOIN pg_roles r ON r.oid IN (m.roleid, m.member)
        WHERE r.rolname IN (admin, owner, writer, reader)
    ) THEN
        RAISE EXCEPTION 'Search database ownership or roles differ from bootstrap';
    END IF;

    IF EXISTS (
        SELECT FROM pg_database d CROSS JOIN LATERAL aclexplode(coalesce(d.datacl, acldefault('d', d.datdba))) a
        WHERE d.oid = target AND (a.grantor <> d.datdba OR a.is_grantable OR NOT (
            a.grantee = d.datdba OR (a.privilege_type = 'CONNECT' AND a.grantee IN (
                SELECT oid FROM pg_roles WHERE rolname IN (writer, reader)
            ))
        ))
    ) OR NOT has_database_privilege(writer, target, 'CONNECT')
      OR NOT has_database_privilege(reader, target, 'CONNECT') THEN
        RAISE EXCEPTION 'Search database grants differ from bootstrap';
    END IF;

    IF EXISTS (SELECT FROM pg_namespace WHERE nspname IN ('identity', 'nodes', 'scopes', 'events', 'knowledge', 'objects')) THEN
        RAISE EXCEPTION 'Core schemas are present in the selected database';
    END IF;

    IF EXISTS (SELECT FROM pg_extension WHERE extname = 'pg_search')
       AND NOT EXISTS (SELECT FROM pg_extension WHERE extname = 'vector') THEN
        RAISE EXCEPTION 'pg_search is present without its required vector extension';
    END IF;

    IF NOT EXISTS (
        SELECT FROM pg_namespace WHERE nspname = 'public' AND nspowner = 'pg_database_owner'::regrole
          AND cardinality(nspacl) = 2 AND nspacl @> ARRAY[
              'pg_database_owner=UC/pg_database_owner'::aclitem, '=U/pg_database_owner'::aclitem
          ]
    ) OR EXISTS (
        SELECT FROM pg_default_acl a LEFT JOIN pg_namespace n ON n.oid = a.defaclnamespace
        WHERE a.defaclrole = bootstrap_superuser
          AND (a.defaclnamespace = 0 OR n.nspname IN ('public', 'paradedb', 'pdb'))
    ) THEN
        RAISE EXCEPTION 'Search public schema or bootstrap role default grants are unsafe';
    END IF;

    IF EXISTS (
        SELECT FROM pg_depend d JOIN pg_namespace n ON n.oid = d.refobjid
        WHERE d.refclassid = 'pg_namespace'::regclass AND d.deptype = 'n'
          AND n.nspname IN ('public', 'paradedb', 'pdb')
          AND NOT EXISTS (
              SELECT FROM pg_extension e
              WHERE d.classid = 'pg_extension'::regclass AND d.objid = e.oid AND e.extnamespace = n.oid
                AND ((e.extname = 'vector' AND n.nspname = 'public')
                     OR (e.extname = 'pg_search' AND n.nspname = 'paradedb'))
          )
          AND NOT EXISTS (
              SELECT FROM pg_depend member JOIN pg_extension e ON e.oid = member.refobjid
              WHERE member.classid = d.classid AND member.objid = d.objid AND member.objsubid = d.objsubid
                AND member.refclassid = 'pg_extension'::regclass AND member.deptype = 'e'
                AND e.extname IN ('vector', 'pg_search')
          )
    ) THEN
        RAISE EXCEPTION 'unexpected objects in the extension namespaces';
    END IF;

    -- PostgreSQL adds the target and required extension schemas to the install
    -- script's search path. Admit only the expected vector and Search objects.
    FOR expected IN
        SELECT * FROM (VALUES
            (1, 'vector', '0.8.2', 'public', 'public.vector'),
            (2, 'pg_search', '0.25.11', 'paradedb', 'paradedb.searchqueryinput')
        ) AS pins(ordinal, extension_name, version, namespace_name, type_name)
        ORDER BY ordinal
    LOOP
        IF NOT EXISTS (
            SELECT FROM pg_available_extensions
            WHERE name = expected.extension_name AND default_version = expected.version
        ) THEN
            RAISE EXCEPTION 'pinned Search extension package unavailable: %', expected.extension_name;
        END IF;

        IF NOT EXISTS (SELECT FROM pg_extension WHERE extname = expected.extension_name) THEN
            IF expected.extension_name = 'vector' THEN
                CREATE EXTENSION vector WITH SCHEMA public VERSION '0.8.2';
            ELSE
                IF EXISTS (SELECT FROM pg_namespace WHERE nspname IN ('paradedb', 'pdb'))
                   OR EXISTS (SELECT FROM pg_am WHERE amname IN ('bm25', 'paradedb')) THEN
                    RAISE EXCEPTION 'unowned pg_search namespaces or access methods already exist';
                END IF;
                -- Let the extension control file create its fixed schema.
                CREATE EXTENSION pg_search VERSION '0.25.11';
            END IF;
        END IF;

        SELECT e.oid INTO installed
        FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
        WHERE e.extname = expected.extension_name AND e.extversion = expected.version
          AND e.extowner = bootstrap_superuser AND n.nspname = expected.namespace_name;

        IF installed IS NULL OR NOT EXISTS (
            SELECT FROM pg_depend d JOIN pg_type t ON t.oid = d.objid
            WHERE d.classid = 'pg_type'::regclass AND d.refclassid = 'pg_extension'::regclass
              AND d.deptype = 'e' AND d.refobjid = installed AND t.typowner = bootstrap_superuser
              AND t.oid = to_regtype(expected.type_name)
        ) THEN
            RAISE EXCEPTION 'installed extension has unexpected version, ownership, schema or type: %', expected.extension_name;
        END IF;
    END LOOP;

    -- The pinned pg_search script creates both schemas with PUBLIC USAGE and
    -- keeps CREATE with the extension owner.
    IF (SELECT count(*) FROM pg_namespace n
        WHERE n.nspname IN ('paradedb', 'pdb') AND n.nspowner = bootstrap_superuser
          AND cardinality(n.nspacl) = 2 AND n.nspacl @> ARRAY[
              format('%1$I=UC/%1$I', admin)::aclitem, format('=U/%I', admin)::aclitem
          ]
    ) <> 2 OR NOT EXISTS (
        SELECT FROM pg_depend d JOIN pg_namespace n ON n.oid = d.objid
        WHERE d.classid = 'pg_namespace'::regclass AND d.refclassid = 'pg_extension'::regclass
          AND d.deptype = 'e' AND d.refobjid = installed AND n.nspname = 'pdb'
    ) OR NOT EXISTS (
        SELECT FROM pg_depend d JOIN pg_type t ON t.oid = d.objid
        WHERE d.classid = 'pg_type'::regclass AND d.refclassid = 'pg_extension'::regclass
          AND d.deptype = 'e' AND d.refobjid = installed AND t.typowner = bootstrap_superuser
          AND t.oid = to_regtype('pdb.fuzzy')
    ) OR (SELECT count(*) FROM pg_depend d JOIN pg_am a ON a.oid = d.objid
          WHERE d.classid = 'pg_am'::regclass AND d.refclassid = 'pg_extension'::regclass
            AND d.deptype = 'e' AND d.refobjid = installed AND a.amname IN ('bm25', 'paradedb')
            AND a.amtype = 'i' AND a.amhandler = to_regprocedure('paradedb.bm25_handler(internal)')
    ) <> 2 THEN
        RAISE EXCEPTION 'unexpected pg_search schema privileges, membership or access methods';
    END IF;
END;
$prepare$;

COMMIT;

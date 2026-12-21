package migrations

const writerAuthoritySearchPathSQL = `
SELECT pg_catalog.current_schemas(true) OPERATOR(pg_catalog.=)
       ARRAY['pg_catalog', 'public']::pg_catalog.name[]`

const writerAuthorityLoginSQL = `
SELECT session_user = current_user AND session_user = $2
   AND pg_catalog.current_database() = $1 AND pg_catalog.current_setting('role') = 'none'`

const writerAuthorityOwnerSQL = `
SELECT EXISTS (
    SELECT 1
      FROM pg_catalog.pg_roles r
      JOIN pg_catalog.pg_database d ON d.datdba = r.oid
     WHERE r.rolname = current_user AND d.datname = pg_catalog.current_database()
       AND r.rolcanlogin
       AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolinherit
             OR r.rolreplication OR r.rolbypassrls)
       AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member = r.oid)
       AND pg_catalog.has_database_privilege(d.oid, 'CONNECT')
)`

// Establish that the only relation whose rows we read is the ordinary local
// Goose ledger, with the expected scalar column types and effective read grant.
const writerAuthorityLedgerShapeSQL = `
WITH required(attname, types) AS (
    VALUES ('id', ARRAY['integer'::regtype, 'bigint'::regtype]),
           ('version_id', ARRAY['bigint'::regtype, 'integer'::regtype]),
           ('is_applied', ARRAY['boolean'::regtype])
)
SELECT EXISTS (
    SELECT 1 FROM pg_catalog.pg_class c
     WHERE c.oid = pg_catalog.to_regclass('public.goose_db_version')
       AND c.relkind = 'r' AND c.relpersistence = 'p'
       AND NOT (c.relrowsecurity OR c.relforcerowsecurity OR c.relhasrules)
       AND c.relowner = current_user::regrole
       AND pg_catalog.has_table_privilege(c.oid, 'SELECT')
       AND NOT EXISTS (
           SELECT 1 FROM pg_catalog.pg_inherits i WHERE i.inhparent = c.oid OR i.inhrelid = c.oid
       )
       AND NOT EXISTS (
           SELECT 1 FROM required r
           WHERE NOT EXISTS (
               SELECT 1 FROM pg_catalog.pg_attribute a
               WHERE a.attrelid = c.oid AND a.attname = r.attname AND a.attnum > 0
                 AND NOT a.attisdropped AND a.atttypid = ANY (r.types)
           )
       )
)`

const writerAuthoritySchemaSQL = `
SELECT NOT EXISTS (
    SELECT 1
      FROM unnest(ARRAY['events', 'files', 'identity', 'knowledge', 'nodes',
                        'objects', 'scopes', 'security', 'sync']) AS required(name)
      LEFT JOIN pg_catalog.pg_namespace n ON n.nspname = required.name
     WHERE n.oid IS NULL OR NOT pg_catalog.has_schema_privilege(n.oid, 'USAGE')
)`

// The upload and replay grants follow the legacy recovery writer acceptance
// path. Table-level grants intentionally constrain this to the owner model.
const writerAuthorityLegacyGrantsSQL = `
WITH required(name, grants) AS (
    VALUES ('identity.actors', 'SELECT'),
           ('nodes.nodes', 'SELECT'),
           ('scopes.scopes', 'SELECT'),
           ('security.node_auth_credentials', 'SELECT'),
           ('sync.conflicts', 'SELECT'),
           ('objects.object_scope_links', 'SELECT,INSERT'),
           ('files.object_locations', 'SELECT,INSERT'),
           ('events.events', 'SELECT,INSERT'),
           ('objects.objects', 'SELECT,INSERT,UPDATE'),
           ('objects.object_versions', 'SELECT,INSERT,UPDATE'),
           ('files.blobs', 'SELECT,INSERT,UPDATE'),
           ('files.file_metadata', 'SELECT,INSERT,UPDATE'),
           ('sync.batches', 'SELECT,INSERT,UPDATE'),
           ('sync.batch_items', 'SELECT,INSERT,UPDATE'),
           ('sync.cursors', 'SELECT,INSERT,UPDATE'),
           ('sync.replicas', 'SELECT,INSERT,UPDATE'),
           ('knowledge.pending_source_admissions', 'INSERT')
    UNION ALL
    SELECT name, grants
      FROM (VALUES
           (129, 'public.service_health_current', 'SELECT,INSERT,UPDATE'),
           (129, 'public.service_health_transitions', 'SELECT,INSERT,DELETE'),
           (130, 'maintenance.operations', 'SELECT,INSERT,UPDATE'),
           (130, 'maintenance.findings', 'SELECT,INSERT,UPDATE'),
           (130, 'knowledge.notes_maintenance_progress', 'SELECT,INSERT,UPDATE'),
           (130, 'notes_workspace.runtime_progress', 'SELECT,INSERT,UPDATE'),
           (131, 'sync.ingested_events', 'SELECT,INSERT'),
           (131, 'jobs.operator_history', 'SELECT,INSERT'),
           (131, 'policy.authorization_history', 'SELECT,INSERT'),
           (131, 'backup.contract_control_receipts', 'SELECT,INSERT'),
           (132, 'boards.boards', 'SELECT,INSERT,UPDATE'),
           (132, 'boards.tasks', 'SELECT,INSERT,UPDATE'),
           (132, 'boards.notes', 'SELECT,INSERT'),
           (132, 'boards.links', 'SELECT,INSERT,DELETE'),
           (132, 'boards.receipts', 'SELECT,INSERT,UPDATE')
      ) AS additions(version, name, grants)
     WHERE version <= $1
), columns(name, column_name, grant_needed) AS (
    VALUES ('security.node_auth_credentials', 'last_used_at', 'UPDATE'),
           ('knowledge.pending_source_admissions', 'object_version_id', 'SELECT'),
           ('objects.object_versions', 'object_version_id', 'SELECT'),
           ('objects.object_versions', 'object_id', 'SELECT'),
           ('objects.object_scope_links', 'object_scope_link_id', 'SELECT'),
           ('objects.object_scope_links', 'object_id', 'SELECT'),
           ('objects.object_scope_links', 'scope_id', 'SELECT')
    UNION ALL SELECT * FROM (VALUES
        ('security.workspace_client_invitations', 'tasks', 'SELECT'),
        ('security.workspace_client_invitations', 'tasks', 'INSERT'),
        ('boards.links', 'label', 'UPDATE'),
        ('security.node_auth_credentials', 'metadata', 'UPDATE')
    ) AS device_grants WHERE $1 >= 132
)
SELECT NOT EXISTS (
    SELECT 1 FROM required r
      CROSS JOIN LATERAL unnest(string_to_array(r.grants, ',')) AS needed(grant_name)
      LEFT JOIN pg_catalog.pg_class c ON c.oid = pg_catalog.to_regclass(r.name)
     WHERE c.oid IS NULL OR c.relkind <> 'r' OR c.relpersistence <> 'p'
        OR c.relrowsecurity OR c.relforcerowsecurity
        OR NOT pg_catalog.has_schema_privilege(c.relnamespace, 'USAGE')
        OR NOT pg_catalog.has_table_privilege(c.oid, needed.grant_name)
)
AND NOT EXISTS (
    SELECT 1 FROM (VALUES
        (130, 'maintenance.operations', 'worker_instance_id'),
        (130, 'maintenance.findings', 'worker_instance_id'),
        (131, 'events.object_revision_refs', 'event_id'),
        (131, 'events.object_revision_refs', 'revision_id'),
        (131, 'sync.ingested_events', 'global_event_id'),
        (131, 'sync.ingested_events', 'actor_id'),
        (131, 'projects.planning_comparisons', 'event_id')
    ) AS nullable(version, name, column_name)
    WHERE nullable.version <= $1 AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_attribute a
        WHERE a.attrelid = pg_catalog.to_regclass(nullable.name) AND a.attname = nullable.column_name
          AND a.attnum > 0 AND NOT a.attisdropped AND NOT a.attnotnull
    )
)
AND NOT EXISTS (
    SELECT 1 FROM columns r
     WHERE NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_attribute a
         WHERE a.attrelid = pg_catalog.to_regclass(r.name) AND a.attname = r.column_name
           AND a.attnum > 0 AND NOT a.attisdropped
           AND pg_catalog.has_column_privilege(a.attrelid, a.attnum, r.grant_needed)
     )
)
-- GENERATED ALWAYS identity inserts require an attached sequence, not a separate grant.
AND NOT EXISTS (
    SELECT 1 FROM (VALUES ('boards.boards'), ('boards.tasks'), ('boards.notes'), ('boards.links')) AS t(name)
     WHERE $1 >= 132 AND NOT EXISTS (
         SELECT 1 FROM pg_catalog.pg_attribute a
          WHERE a.attrelid = pg_catalog.to_regclass(t.name) AND a.attname = 'id'
            AND a.attidentity = 'a' AND NOT a.attisdropped
            AND pg_catalog.pg_get_serial_sequence(t.name, 'id') IS NOT NULL
     )
)
AND EXISTS (
    SELECT 1 FROM pg_catalog.pg_class s
     WHERE s.oid = pg_catalog.to_regclass('knowledge.source_admission_revision')
       AND s.relkind = 'S' AND s.relpersistence = 'p'
       AND pg_catalog.has_sequence_privilege(s.oid, 'USAGE,UPDATE')
)`

const writerAuthorityDDLGrantsSQL = `
SELECT pg_catalog.has_database_privilege(pg_catalog.current_database(), 'CREATE')
   AND NOT EXISTS (
       SELECT 1 FROM unnest(ARRAY['events', 'knowledge', 'projects']) AS required(name)
       LEFT JOIN pg_catalog.pg_namespace n ON n.nspname = required.name
       WHERE n.oid IS NULL OR NOT pg_catalog.has_schema_privilege(n.oid, 'USAGE')
                           OR NOT pg_catalog.has_schema_privilege(n.oid, 'CREATE')
   )
   AND pg_catalog.has_table_privilege(pg_catalog.to_regclass('events.events'), 'TRIGGER')
   AND EXISTS (
       SELECT 1 FROM pg_catalog.pg_language l WHERE l.lanname = 'plpgsql' AND l.lanpltrusted
         AND pg_catalog.has_language_privilege(l.oid, 'USAGE')
   )
   AND (pg_catalog.current_setting('default_tablespace') = '' OR EXISTS (
       SELECT 1 FROM pg_catalog.pg_tablespace ts
        WHERE ts.spcname = pg_catalog.current_setting('default_tablespace')
          AND pg_catalog.has_tablespace_privilege(ts.oid, 'CREATE')
   ))`

// A generated identity uses its attached sequence without a separate privilege
// check. A serial default invokes nextval with the inserting role's own grants.
const writerAuthorityLedgerInsertSQL = `
SELECT pg_catalog.has_table_privilege(pg_catalog.to_regclass('public.goose_db_version'), 'INSERT')
   AND EXISTS (
       SELECT 1
         FROM pg_catalog.pg_attribute a
         JOIN pg_catalog.pg_class s
           ON s.oid = pg_catalog.to_regclass(pg_catalog.pg_get_serial_sequence('public.goose_db_version', 'id'))
        WHERE a.attrelid = pg_catalog.to_regclass('public.goose_db_version')
          AND a.attname = 'id' AND NOT a.attisdropped
          AND s.relkind = 'S' AND s.relpersistence = 'p'
          AND (a.attidentity IN ('a', 'd') OR
               (a.atthasdef AND pg_catalog.has_sequence_privilege(s.oid, 'USAGE,UPDATE')))
   )`

// These are the foreign-key targets that already exist at 116. Targets
// created by the upcoming migrations remain outside the observed ACLs.
const writerAuthorityReferencesSQL = `
WITH referenced(name, column_name) AS (
    VALUES ('scopes.scopes', 'scope_id'), ('events.events', 'event_id'),
           ('identity.actors', 'actor_id'), ('nodes.nodes', 'node_id'),
           ('projects.projects', 'project_id')
)
SELECT NOT EXISTS (
    SELECT 1 FROM referenced r
     WHERE NOT EXISTS (
         SELECT 1 FROM pg_catalog.pg_attribute a
         JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
         JOIN pg_catalog.pg_index i ON i.indrelid = c.oid
         WHERE c.oid = pg_catalog.to_regclass(r.name) AND c.relkind = 'r'
           AND c.relpersistence = 'p'
           AND a.attname = r.column_name AND a.attnum > 0 AND NOT a.attisdropped
           AND a.atttypid = 'text'::regtype
           AND pg_catalog.has_column_privilege(a.attrelid, a.attnum, 'REFERENCES')
           AND i.indisunique AND i.indisvalid AND i.indislive AND i.indisready AND i.indimmediate
           AND i.indpred IS NULL AND i.indnkeyatts = 1 AND i.indkey[0] = a.attnum
     )
)`

const writerAuthorityRevisionGrantsSQL = `
WITH required(name, grants, columns) AS (
    VALUES ('events.object_revision_heads', ARRAY['SELECT','INSERT','UPDATE'],
            ARRAY['scope_id','position']),
           ('events.object_revision_refs', ARRAY['SELECT','INSERT'],
            ARRAY['scope_id','position','event_id','event_type','object_id',
                  'object_version_id','object_scope_link_id'])
)
SELECT NOT EXISTS (
    SELECT 1 FROM required r
      LEFT JOIN pg_catalog.pg_class c ON c.oid = pg_catalog.to_regclass(r.name)
     WHERE c.oid IS NULL OR c.relkind <> 'r' OR c.relpersistence <> 'p'
        OR c.relrowsecurity OR c.relforcerowsecurity
        OR EXISTS (
            SELECT 1 FROM unnest(r.grants) AS required_grant(name)
            WHERE NOT pg_catalog.has_table_privilege(c.oid, required_grant.name)
        )
        OR EXISTS (
            SELECT 1 FROM unnest(r.columns) AS required_column(name)
            WHERE NOT EXISTS (
                SELECT 1 FROM pg_catalog.pg_attribute a
                WHERE a.attrelid = c.oid AND a.attname = required_column.name
                  AND a.attnum > 0 AND NOT a.attisdropped
                  AND a.atttypid = CASE WHEN a.attname = 'position' THEN 'bigint'::regtype ELSE 'text'::regtype END
            )
        )
)
AND EXISTS (
    SELECT 1 FROM pg_catalog.pg_index i
      JOIN pg_catalog.pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
     WHERE i.indrelid = pg_catalog.to_regclass('events.object_revision_heads') AND a.attname = 'scope_id'
       AND i.indisunique AND i.indisvalid AND i.indislive AND i.indisready AND i.indimmediate
       AND i.indpred IS NULL AND i.indnkeyatts = 1
)`

// Match the reviewed 117 definition, including its WHEN clause and the
// invoker function body. Object names alone cannot attest an active writer.
const revisionFunctionHash = "0f92cb85fa79f0dd5043b2a5cbe13d82461186aa0d564a326e5c9ae47c616a37"
const revisionTriggerDefinition = `CREATE TRIGGER append_object_revision_ref AFTER INSERT ON events.events FOR EACH ROW WHEN (((new.event_type = ANY (ARRAY['object.version.created'::text, 'object.scope_linked'::text])) AND (new.event_level = 'audit'::text) AND (new.visibility_class = 'internal'::text) AND (new.scope_id IS NOT NULL))) EXECUTE FUNCTION events.append_object_revision_ref()`

const writerAuthorityTriggerSQL = `
SELECT pg_catalog.current_setting('session_replication_role') = 'origin'
   AND EXISTS (
    SELECT 1 FROM pg_catalog.pg_trigger t
      JOIN pg_catalog.pg_proc p ON p.oid = t.tgfoid
      JOIN pg_catalog.pg_language l ON l.oid = p.prolang
     WHERE t.tgrelid = pg_catalog.to_regclass('events.events')
       AND t.tgname = 'append_object_revision_ref' AND t.tgenabled = 'O'
       AND NOT t.tgisinternal AND t.tgconstraint = 0 AND t.tgnargs = 0
       AND p.oid = pg_catalog.to_regprocedure('events.append_object_revision_ref()')
       AND p.proowner = current_user::regrole
       AND NOT p.prosecdef AND p.proconfig IS NULL
       AND l.lanname = 'plpgsql' AND p.prorettype = 'trigger'::regtype
       AND pg_catalog.has_function_privilege(p.oid, 'EXECUTE')
       AND pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p.prosrc, 'UTF8')), 'hex') = $1
       AND pg_catalog.pg_get_triggerdef(t.oid, false) = $2
)`

// The explicitly named relations and functions introduced in 117..128.
// At 116 all names must be free. At 128 lookup verifies their presence and
// kind, with stronger checks for the writer dependency on 117 above.
const writerAuthorityReleaseObjectsSQL = `
WITH relations(schema_name, object_name, kind) AS (
    VALUES ('events', 'object_revision_heads', 'r'),
           ('events', 'object_revision_refs', 'r'),
           ('events', 'object_revision_checkpoints', 'r'),
           ('events', 'object_revision_isolations', 'r'),
           ('assignments', 'assignments', 'r'),
           ('assignments', 'assignments_scope_list_idx', 'i'),
           ('assignments', 'assignments_parent_idx', 'i'),
           ('assignments', 'attempts', 'r'),
           ('assignments', 'checkpoints', 'r'),
           ('assignments', 'results', 'r'),
           ('assignments', 'reconciliation_receipts', 'r'),
           ('assignments', 'questions', 'r'),
           ('assignments', 'assignment_questions_pending_idx', 'i'),
           ('knowledge', 'entities', 'r'),
           ('knowledge', 'knowledge_entity_typed_endpoint', 'i'),
           ('knowledge', 'entity_name_keys', 'r'),
           ('knowledge', 'entity_identifiers', 'r'),
           ('knowledge', 'entity_registrations', 'r'),
           ('knowledge', 'relationship_definitions', 'r'),
           ('knowledge', 'relationships', 'r'),
           ('knowledge', 'relationship_assertions', 'r'),
           ('knowledge', 'relationship_assertions_by_subject', 'i'),
           ('knowledge', 'relationship_assertions_by_object', 'i'),
           ('knowledge', 'relationship_decisions', 'r'),
           ('knowledge', 'relationship_decisions_review_once', 'i'),
           ('knowledge', 'relationship_decisions_correct_once', 'i'),
           ('knowledge', 'relationship_decisions_replacement_once', 'i'),
           ('knowledge', 'relationship_requests', 'r'),
           ('assignments', 'buzz_question_deliveries', 'r'),
           ('assignments', 'buzz_question_replies', 'r'),
           ('knowledge', 'collections', 'r'),
           ('knowledge', 'collection_purpose_matches', 'i'),
           ('knowledge', 'collection_names', 'r'),
           ('knowledge', 'collection_name_matches', 'i'),
           ('knowledge', 'collection_member_decisions', 'r'),
           ('knowledge', 'collection_members', 'r'),
           ('knowledge', 'collection_included_members', 'i'),
           ('knowledge', 'collection_requests', 'r'),
           ('projects', 'planning_comparison_sources', 'r'),
           ('projects', 'planning_comparison_refs', 'r'),
           ('projects', 'planning_comparisons', 'r'),
           ('knowledge', 'revision_subscriptions', 'r'),
           ('knowledge', 'revision_decisions', 'r'),
           ('knowledge', 'shared_skill_revisions', 'r')
), functions(schema_name, object_name) AS (
    VALUES ('events', 'append_object_revision_ref'),
           ('knowledge', 'keep_relationship_history'),
           ('knowledge', 'keep_collection_history'),
           ('projects', 'keep_planning_comparison_history'),
           ('knowledge', 'keep_revision_subscription')
)
SELECT EXISTS (
    SELECT 1 FROM pg_catalog.pg_namespace n
    WHERE n.nspname = 'assignments' AND (NOT $1 OR pg_catalog.has_schema_privilege(n.oid, 'USAGE'))
) = $1
AND NOT EXISTS (
    SELECT 1 FROM relations r
      LEFT JOIN pg_catalog.pg_namespace n ON n.nspname = r.schema_name
      LEFT JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid AND c.relname = r.object_name
      LEFT JOIN pg_catalog.pg_index i ON i.indexrelid = c.oid
     WHERE CASE WHEN $1 THEN c.oid IS NULL OR c.relkind::text <> r.kind
                               OR c.relpersistence <> 'p'
                               OR (r.kind = 'i' AND NOT coalesce(i.indisvalid AND i.indisready AND i.indislive, false))
                ELSE c.oid IS NOT NULL OR (r.kind = 'r' AND EXISTS (
                    SELECT 1 FROM pg_catalog.pg_type t
                    WHERE t.typnamespace = n.oid AND t.typname = r.object_name
                ))
           END
)
AND NOT EXISTS (
    SELECT 1 FROM functions f
      LEFT JOIN pg_catalog.pg_namespace n ON n.nspname = f.schema_name
      LEFT JOIN pg_catalog.pg_proc p ON p.pronamespace = n.oid
          AND p.proname = f.object_name AND p.pronargs = 0
     WHERE CASE WHEN $1 THEN p.oid IS NULL OR p.prokind <> 'f' ELSE p.oid IS NOT NULL END
)
AND ($1 OR NOT EXISTS (
    SELECT 1 FROM pg_catalog.pg_trigger t
    WHERE t.tgrelid = pg_catalog.to_regclass('events.events') AND t.tgname = 'append_object_revision_ref'
))`

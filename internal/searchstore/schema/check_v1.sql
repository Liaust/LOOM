WITH namespace AS (
    SELECT oid, nspowner FROM pg_namespace WHERE nspname = 'search_projection'
), tables AS (
    SELECT c.oid, c.relname
    FROM pg_class c JOIN namespace n ON n.oid = c.relnamespace
    WHERE c.relowner = n.nspowner AND c.relkind = 'r' AND c.relpersistence = 'p'
      AND NOT c.relrowsecurity AND NOT c.relforcerowsecurity AND NOT c.relispartition
      AND NOT c.relhassubclass AND NOT EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = c.oid)
), expected(name, columns, constraints) AS (
    VALUES
        ('schema_version',
         ARRAY['version:integer'],
         ARRAY['CHECK ((version > 0))', 'PRIMARY KEY (version)']),
        ('frontier',
         ARRAY['box_id:text', 'scope_id:text', 'project_id:text', 'root_id:text', 'object_id:text',
               'generation:bigint', 'fingerprint:bytea'],
         ARRAY['CHECK ((generation > 0))', 'CHECK ((octet_length(fingerprint) = 32))',
               'PRIMARY KEY (box_id, scope_id, project_id, root_id, object_id)']),
        ('payload',
         ARRAY['box_id:text', 'scope_id:text', 'project_id:text', 'root_id:text', 'object_id:text', 'document:jsonb'],
         ARRAY['CHECK ((jsonb_typeof(document) = ''object''::text))',
               'FOREIGN KEY (box_id, scope_id, project_id, root_id, object_id) REFERENCES search_projection.frontier(box_id, scope_id, project_id, root_id, object_id)',
               'PRIMARY KEY (box_id, scope_id, project_id, root_id, object_id)'])
)
SELECT EXISTS (
    SELECT 1 FROM namespace
    WHERE nspowner = (SELECT oid FROM pg_roles WHERE rolname = coalesce(nullif($1, ''), current_user::text))
)
   AND (SELECT count(*) FROM pg_class c JOIN namespace n ON n.oid = c.relnamespace) = 6
   AND (SELECT count(*) FROM expected e JOIN tables t ON t.relname = e.name
        WHERE e.columns = ARRAY(
            SELECT a.attname::text || ':' || format_type(a.atttypid, a.atttypmod)
                || CASE WHEN a.attnotnull AND NOT a.atthasdef AND a.attidentity = '' AND a.attgenerated = ''
                        THEN '' ELSE '?' END
            FROM pg_attribute a WHERE a.attrelid = t.oid AND a.attnum > 0 AND NOT a.attisdropped
            ORDER BY a.attnum)
          AND e.constraints = ARRAY(
            SELECT pg_get_constraintdef(c.oid)
            FROM pg_constraint c WHERE c.conrelid = t.oid
            ORDER BY pg_get_constraintdef(c.oid) COLLATE "C")
          AND NOT EXISTS (
              SELECT 1 FROM pg_trigger tr WHERE tr.tgrelid = t.oid AND (NOT tr.tgisinternal OR tr.tgenabled <> 'O'))
          AND NOT EXISTS (SELECT 1 FROM pg_rewrite r WHERE r.ev_class = t.oid)) = 3

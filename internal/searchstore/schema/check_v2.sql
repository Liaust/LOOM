-- Identify the physical table layout before reading its version marker.
WITH namespace AS (
    SELECT oid, nspowner FROM pg_namespace WHERE nspname = 'search_projection'
), shape AS (
    SELECT CASE WHEN to_regclass('search_projection.passage') IS NULL THEN 1 ELSE 2 END AS version,
           to_regclass('search_projection.passage_search_idx') IS NOT NULL AS ranked
), tables AS (
    SELECT c.oid, c.relname
    FROM pg_class c JOIN namespace n ON n.oid = c.relnamespace
    WHERE c.relowner = n.nspowner AND c.relkind = 'r' AND c.relpersistence = 'p'
      AND NOT c.relrowsecurity AND NOT c.relforcerowsecurity AND NOT c.relispartition
      AND NOT c.relhassubclass AND NOT EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = c.oid)
), expected(name, version, columns, constraints) AS (
    VALUES
        ('schema_version', 0,
         ARRAY['version:integer'],
         ARRAY['CHECK ((version > 0))', 'PRIMARY KEY (version)']),
        ('frontier', 0,
         ARRAY['box_id:text', 'scope_id:text', 'project_id:text', 'root_id:text', 'object_id:text',
               'generation:bigint', 'fingerprint:bytea'],
         ARRAY['CHECK ((generation > 0))', 'CHECK ((octet_length(fingerprint) = 32))',
               'PRIMARY KEY (box_id, scope_id, project_id, root_id, object_id)']),
        ('payload', 1,
         ARRAY['box_id:text', 'scope_id:text', 'project_id:text', 'root_id:text', 'object_id:text', 'document:jsonb'],
         ARRAY['CHECK ((jsonb_typeof(document) = ''object''::text))',
               'FOREIGN KEY (box_id, scope_id, project_id, root_id, object_id) REFERENCES search_projection.frontier(box_id, scope_id, project_id, root_id, object_id)',
               'PRIMARY KEY (box_id, scope_id, project_id, root_id, object_id)']),
        ('payload', 2,
         ARRAY['box_id:text', 'scope_id:text', 'project_id:text', 'root_id:text', 'object_id:text',
               'version_id:text', 'source_revision:text', 'source_hash:text', 'title:text', 'relative_path:text', 'chunk_count:smallint'],
         ARRAY['CHECK (((octet_length(source_revision) >= 1) AND (octet_length(source_revision) <= 256)))',
               'CHECK ((octet_length(source_hash) = 71))',
               'CHECK (((octet_length(title) >= 1) AND (octet_length(title) <= 4096)))',
               'CHECK (((octet_length(relative_path) >= 1) AND (octet_length(relative_path) <= 4096)))',
               'CHECK (((chunk_count >= 0) AND (chunk_count <= 32)))',
               'FOREIGN KEY (box_id, scope_id, project_id, root_id, object_id) REFERENCES search_projection.frontier(box_id, scope_id, project_id, root_id, object_id)',
               'PRIMARY KEY (box_id, scope_id, project_id, root_id, object_id)',
               'UNIQUE (box_id, scope_id, project_id, root_id, object_id, version_id, source_revision, source_hash)']),
        ('passage', 2,
         ARRAY['passage_id:text', 'box_id:text', 'scope_id:text', 'project_id:text', 'root_id:text', 'object_id:text',
               'version_id:text', 'source_revision:text', 'source_hash:text', 'chunk_id:text',
               'chunk_position:smallint', 'locator:text', 'body:text'],
         ARRAY['CHECK ((octet_length(passage_id) = 64))',
               'CHECK (((chunk_position >= 0) AND (chunk_position <= 31)))',
               'CHECK (((octet_length(locator) >= 1) AND (octet_length(locator) <= 512)))',
               'CHECK (((octet_length(body) >= 1) AND (octet_length(body) <= 4096)))',
               'FOREIGN KEY (box_id, scope_id, project_id, root_id, object_id, version_id, source_revision, source_hash) REFERENCES search_projection.payload(box_id, scope_id, project_id, root_id, object_id, version_id, source_revision, source_hash) ON DELETE CASCADE',
               'PRIMARY KEY (passage_id)',
               'UNIQUE (box_id, scope_id, project_id, root_id, object_id, chunk_position)',
               'UNIQUE (box_id, scope_id, project_id, root_id, object_id, chunk_id)'])
)
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM namespace
    WHERE nspowner = (SELECT oid FROM pg_roles WHERE rolname = coalesce(nullif($1, ''), current_user::text))
)
   AND (SELECT count(*) FROM pg_class c JOIN namespace n ON n.oid = c.relnamespace) =
       CASE shape.version WHEN 1 THEN 6 WHEN 2 THEN 11 + shape.ranked::integer END
   AND (shape.version = 2 OR NOT shape.ranked)
   AND (SELECT count(*) FROM expected e JOIN tables t ON t.relname = e.name
        WHERE e.version IN (0, shape.version)
          AND e.columns = ARRAY(
            SELECT a.attname::text || ':' || format_type(a.atttypid, a.atttypmod)
                || CASE WHEN a.attnotnull AND NOT a.atthasdef AND a.attidentity = '' AND a.attgenerated = ''
                             AND a.attcollation = ty.typcollation THEN '' ELSE '?' END
            FROM pg_attribute a JOIN pg_type ty ON ty.oid = a.atttypid
            WHERE a.attrelid = t.oid AND a.attnum > 0 AND NOT a.attisdropped
            ORDER BY a.attnum)
          AND ARRAY(SELECT d FROM unnest(e.constraints) d ORDER BY d COLLATE "C") = ARRAY(
            SELECT CASE WHEN c.convalidated THEN pg_get_constraintdef(c.oid) ELSE '' END
            FROM pg_constraint c WHERE c.conrelid = t.oid
            ORDER BY pg_get_constraintdef(c.oid) COLLATE "C")
          AND NOT EXISTS (
              SELECT 1 FROM pg_index i WHERE i.indrelid = t.oid
                AND NOT (i.indisvalid AND i.indisready AND i.indislive))
          AND NOT EXISTS (
              SELECT 1 FROM pg_trigger tr WHERE tr.tgrelid = t.oid AND (NOT tr.tgisinternal OR tr.tgenabled <> 'O'))
          AND NOT EXISTS (SELECT 1 FROM pg_rewrite r WHERE r.ev_class = t.oid)) =
       CASE shape.version WHEN 1 THEN 3 ELSE 4 END
    THEN shape.version + shape.ranked::integer ELSE 0 END
FROM shape

SELECT current_setting('server_version_num')::integer / 10000 = 17
   AND EXISTS (
       SELECT 1 FROM pg_extension ext JOIN pg_namespace n ON n.oid = ext.extnamespace
       WHERE ext.extname = 'vector' AND ext.extversion = '0.8.2' AND n.nspname = 'public'
         AND ext.extowner = (SELECT oid FROM pg_roles WHERE rolname = coalesce(nullif($1, ''), session_user::text))
   )
   AND EXISTS (
       SELECT 1 FROM pg_extension ext
       JOIN pg_roles admin ON admin.oid = ext.extowner
       JOIN pg_namespace n ON n.oid = ext.extnamespace AND n.nspname = 'paradedb'
       WHERE ext.extname = 'pg_search' AND ext.extversion = '0.25.11'
         AND admin.rolname = coalesce(nullif($1, ''), session_user::text) AND admin.rolsuper
         AND EXISTS (
             SELECT 1 FROM pg_depend d JOIN pg_am am ON am.oid = d.objid
             WHERE d.refclassid = 'pg_extension'::regclass AND d.refobjid = ext.oid
               AND d.classid = 'pg_am'::regclass AND d.deptype = 'e'
               AND am.amname = 'bm25' AND am.amtype = 'i'
         )
         AND EXISTS (
             SELECT 1 FROM pg_depend d
             WHERE d.refclassid = 'pg_extension'::regclass AND d.refobjid = ext.oid
               AND d.classid = 'pg_operator'::regclass AND d.deptype = 'e'
               AND d.objid = to_regoperator('pg_catalog.|||(anyelement,text)')
         )
         AND EXISTS (
             SELECT 1 FROM pg_depend d
             WHERE d.refclassid = 'pg_extension'::regclass AND d.refobjid = ext.oid
               AND d.classid = 'pg_proc'::regclass AND d.deptype = 'e'
               AND d.objid = to_regprocedure('paradedb.score(anyelement)')
         )
   )

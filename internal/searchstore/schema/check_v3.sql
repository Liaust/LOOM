SELECT EXISTS (
    SELECT 1 FROM pg_index i
    JOIN pg_class idx ON idx.oid = i.indexrelid
    JOIN pg_class tbl ON tbl.oid = i.indrelid
    JOIN pg_am am ON am.oid = idx.relam
    WHERE idx.oid = to_regclass('search_projection.passage_search_idx')
      AND tbl.oid = to_regclass('search_projection.passage')
      AND idx.relkind = 'i' AND idx.relpersistence = 'p' AND idx.relowner = tbl.relowner
      AND idx.reltablespace = 0
      AND am.amname = 'bm25'
      AND i.indisvalid AND i.indisready AND i.indislive
      AND NOT i.indisunique AND NOT i.indisprimary AND NOT i.indisexclusion
      AND i.indnkeyatts = 6 AND i.indnatts = 6 AND i.indexprs IS NULL AND i.indpred IS NULL
      AND ARRAY(SELECT pg_get_indexdef(i.indexrelid, key, false) FROM generate_series(1, 6) key) =
          ARRAY['passage_id', 'box_id', 'scope_id', 'project_id', 'root_id', 'body']
      AND NOT EXISTS (
          SELECT 1 FROM unnest(i.indkey, i.indclass, i.indcollation, i.indoption)
              AS key(attnum, opclass_oid, collation_oid, flags)
          JOIN pg_attribute a ON a.attrelid = tbl.oid AND a.attnum = key.attnum
          LEFT JOIN pg_opclass op ON op.oid = key.opclass_oid
          WHERE op.oid IS NULL
             OR NOT (op.opcdefault AND op.opcmethod = am.oid AND op.opcintype = 'anyelement'::regtype
                     AND op.opcname = 'anyelement_bm25_ops'
                     AND key.collation_oid = a.attcollation AND key.flags = 0)
      )
      -- Relations were checked in the common layout. Reject independently
      -- declared namespace objects such as routines, domains and statistics.
      AND NOT EXISTS (
          SELECT 1 FROM pg_depend d WHERE d.refclassid = 'pg_namespace'::regclass
            AND d.refobjid = tbl.relnamespace AND d.classid <> 'pg_class'::regclass
      )
      AND cardinality(idx.reloptions) = 2
      AND EXISTS (
          SELECT 1 FROM pg_options_to_table(idx.reloptions)
          WHERE option_name = 'key_field' AND option_value = 'passage_id'
      )
      AND EXISTS (
          SELECT 1 FROM pg_options_to_table(idx.reloptions)
          WHERE option_name = 'text_fields' AND option_value =
           '{"passage_id":{"tokenizer":{"type":"keyword"},"fast":true},"box_id":{"tokenizer":{"type":"keyword"},"fast":true},"scope_id":{"tokenizer":{"type":"keyword"},"fast":true},"project_id":{"tokenizer":{"type":"keyword"},"fast":true},"root_id":{"tokenizer":{"type":"keyword"},"fast":true}}'
      )
)

-- The caller holds the schema version, payload and passage locks and has
-- verified the empty v2 layout and pinned extension prerequisites.
CREATE INDEX passage_search_idx ON search_projection.passage USING bm25
    (passage_id, box_id, scope_id, project_id, root_id, body)
    WITH (key_field = 'passage_id',
          text_fields = '{"passage_id":{"tokenizer":{"type":"keyword"},"fast":true},"box_id":{"tokenizer":{"type":"keyword"},"fast":true},"scope_id":{"tokenizer":{"type":"keyword"},"fast":true},"project_id":{"tokenizer":{"type":"keyword"},"fast":true},"root_id":{"tokenizer":{"type":"keyword"},"fast":true}}');

UPDATE search_projection.schema_version SET version = 3 WHERE version = 2;

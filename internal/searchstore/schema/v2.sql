-- The caller holds the schema version and payload locks and has verified
-- that payload is empty. The frontier remains the publication watermark.
ALTER TABLE search_projection.payload
    DROP COLUMN document,
    ADD COLUMN version_id text NOT NULL,
    ADD COLUMN source_revision text NOT NULL CHECK (octet_length(source_revision) BETWEEN 1 AND 256),
    ADD COLUMN source_hash text NOT NULL CHECK (octet_length(source_hash) = 71),
    ADD COLUMN title text NOT NULL CHECK (octet_length(title) BETWEEN 1 AND 4096),
    ADD COLUMN relative_path text NOT NULL CHECK (octet_length(relative_path) BETWEEN 1 AND 4096),
    ADD COLUMN chunk_count smallint NOT NULL CHECK (chunk_count BETWEEN 0 AND 32),
    ADD UNIQUE (box_id, scope_id, project_id, root_id, object_id, version_id, source_revision, source_hash);

CREATE TABLE search_projection.passage (
    passage_id text PRIMARY KEY CHECK (octet_length(passage_id) = 64),
    box_id text NOT NULL,
    scope_id text NOT NULL,
    project_id text NOT NULL,
    root_id text NOT NULL,
    object_id text NOT NULL,
    version_id text NOT NULL,
    source_revision text NOT NULL,
    source_hash text NOT NULL,
    chunk_id text NOT NULL,
    chunk_position smallint NOT NULL CHECK (chunk_position BETWEEN 0 AND 31),
    locator text NOT NULL CHECK (octet_length(locator) BETWEEN 1 AND 512),
    body text NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 4096),
    UNIQUE (box_id, scope_id, project_id, root_id, object_id, chunk_position),
    UNIQUE (box_id, scope_id, project_id, root_id, object_id, chunk_id),
    FOREIGN KEY (box_id, scope_id, project_id, root_id, object_id, version_id, source_revision, source_hash)
        REFERENCES search_projection.payload
            (box_id, scope_id, project_id, root_id, object_id, version_id, source_revision, source_hash)
        ON DELETE CASCADE
);

REVOKE ALL ON search_projection.passage FROM PUBLIC;
UPDATE search_projection.schema_version SET version = 2 WHERE version = 1;

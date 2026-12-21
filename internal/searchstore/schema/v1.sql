CREATE SCHEMA search_projection;
REVOKE ALL ON SCHEMA search_projection FROM PUBLIC;

CREATE TABLE search_projection.schema_version (
    version integer PRIMARY KEY CHECK (version > 0)
);

-- Keep the publication watermark even after the readable payload is removed.
CREATE TABLE search_projection.frontier (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    project_id text NOT NULL,
    root_id text NOT NULL,
    object_id text NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    PRIMARY KEY (box_id, scope_id, project_id, root_id, object_id)
);

CREATE TABLE search_projection.payload (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    project_id text NOT NULL,
    root_id text NOT NULL,
    object_id text NOT NULL,
    document jsonb NOT NULL CHECK (jsonb_typeof(document) = 'object'),
    PRIMARY KEY (box_id, scope_id, project_id, root_id, object_id),
    FOREIGN KEY (box_id, scope_id, project_id, root_id, object_id)
        REFERENCES search_projection.frontier (box_id, scope_id, project_id, root_id, object_id)
);

REVOKE ALL ON ALL TABLES IN SCHEMA search_projection FROM PUBLIC;
INSERT INTO search_projection.schema_version (version) VALUES (1);

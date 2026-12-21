-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE knowledge.collections (
    collection_id text COLLATE "C" PRIMARY KEY
        CHECK (collection_id ~ '^knowledge_collection_[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
    box_id text NOT NULL CHECK (octet_length(box_id) BETWEEN 1 AND 105),
    scope_id text NOT NULL REFERENCES scopes.scopes(scope_id),
    project_id text REFERENCES projects.projects(project_id),
    definition_version integer NOT NULL CHECK (definition_version = 1),
    member_kind text NOT NULL CHECK (member_kind IN ('person', 'organization', 'publication', 'concept')),
    purpose text NOT NULL CHECK (octet_length(purpose) BETWEEN 1 AND 512),
    purpose_key text COLLATE "C" NOT NULL CHECK (octet_length(purpose_key) BETWEEN 1 AND 1024),
    name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 512),
    aliases jsonb NOT NULL CHECK (jsonb_array_length(aliases) BETWEEN 0 AND 16),
    projection text NOT NULL CHECK (projection = 'entity_label_v1'),
    author_actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (box_id, scope_id, collection_id, definition_version, member_kind)
);

CREATE INDEX collection_purpose_matches
    ON knowledge.collections (box_id, scope_id, member_kind, purpose_key, collection_id);

CREATE TABLE knowledge.collection_names (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    name_key text COLLATE "C" NOT NULL CHECK (octet_length(name_key) BETWEEN 1 AND 1024),
    resemblance_key text COLLATE "C" NOT NULL CHECK (octet_length(resemblance_key) <= 1024),
    collection_id text COLLATE "C" NOT NULL,
    definition_version integer NOT NULL,
    member_kind text NOT NULL,
    PRIMARY KEY (box_id, scope_id, name_key),
    FOREIGN KEY (box_id, scope_id, collection_id, definition_version, member_kind)
        REFERENCES knowledge.collections (box_id, scope_id, collection_id, definition_version, member_kind)
);

CREATE INDEX collection_name_matches
    ON knowledge.collection_names (box_id, scope_id, resemblance_key, collection_id)
    WHERE resemblance_key <> '';

CREATE TABLE knowledge.collection_member_decisions (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    collection_id text COLLATE "C" NOT NULL,
    definition_version integer NOT NULL,
    entity_id text COLLATE "C" NOT NULL,
    member_kind text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    supersedes_version bigint,
    included boolean NOT NULL,
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    human_authored boolean NOT NULL,
    decided_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (box_id, scope_id, collection_id, entity_id, version),
    UNIQUE (box_id, scope_id, collection_id, entity_id, version, included),
    CHECK ((version = 1 AND supersedes_version IS NULL) OR
           (version > 1 AND supersedes_version IS NOT NULL AND supersedes_version = version - 1)),
    FOREIGN KEY (box_id, scope_id, collection_id, definition_version, member_kind)
        REFERENCES knowledge.collections (box_id, scope_id, collection_id, definition_version, member_kind),
    FOREIGN KEY (box_id, scope_id, entity_id, member_kind)
        REFERENCES knowledge.entities (box_id, scope_id, entity_id, entity_kind),
    FOREIGN KEY (box_id, scope_id, collection_id, entity_id, supersedes_version)
        REFERENCES knowledge.collection_member_decisions (box_id, scope_id, collection_id, entity_id, version)
);

-- The current rows are a bounded, indexable projection of the retained decisions.
CREATE TABLE knowledge.collection_members (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    collection_id text COLLATE "C" NOT NULL,
    entity_id text COLLATE "C" NOT NULL,
    version bigint NOT NULL,
    included boolean NOT NULL,
    PRIMARY KEY (box_id, scope_id, collection_id, entity_id),
    FOREIGN KEY (box_id, scope_id, collection_id, entity_id, version, included)
        REFERENCES knowledge.collection_member_decisions (box_id, scope_id, collection_id, entity_id, version, included)
);

CREATE INDEX collection_included_members
    ON knowledge.collection_members (box_id, scope_id, collection_id, entity_id) WHERE included;

CREATE TABLE knowledge.collection_requests (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    request_key_hash bytea NOT NULL CHECK (octet_length(request_key_hash) = 32),
    input_hash bytea NOT NULL CHECK (octet_length(input_hash) = 32),
    collection_id text COLLATE "C" NOT NULL,
    definition_version integer NOT NULL,
    member_kind text NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('created', 'reused', 'decided')),
    entity_id text COLLATE "C",
    member_version bigint,
    event_id text NOT NULL UNIQUE REFERENCES events.events(event_id),
    PRIMARY KEY (box_id, scope_id, actor_id, origin_node_id, request_key_hash),
    CHECK ((outcome = 'decided' AND entity_id IS NOT NULL AND member_version IS NOT NULL) OR
           (outcome <> 'decided' AND entity_id IS NULL AND member_version IS NULL)),
    FOREIGN KEY (box_id, scope_id, collection_id, definition_version, member_kind)
        REFERENCES knowledge.collections (box_id, scope_id, collection_id, definition_version, member_kind),
    FOREIGN KEY (box_id, scope_id, collection_id, entity_id, member_version)
        REFERENCES knowledge.collection_member_decisions (box_id, scope_id, collection_id, entity_id, version)
);

-- +goose StatementBegin
CREATE FUNCTION knowledge.keep_collection_history() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'authored collection history is append-only' USING ERRCODE = '55000';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER keep_collection_definition
    BEFORE UPDATE OR DELETE ON knowledge.collections
    FOR EACH ROW EXECUTE FUNCTION knowledge.keep_collection_history();
CREATE TRIGGER keep_collection_names
    BEFORE UPDATE OR DELETE ON knowledge.collection_names
    FOR EACH ROW EXECUTE FUNCTION knowledge.keep_collection_history();
CREATE TRIGGER keep_collection_decisions
    BEFORE UPDATE OR DELETE ON knowledge.collection_member_decisions
    FOR EACH ROW EXECUTE FUNCTION knowledge.keep_collection_history();
CREATE TRIGGER keep_collection_requests
    BEFORE UPDATE OR DELETE ON knowledge.collection_requests
    FOR EACH ROW EXECUTE FUNCTION knowledge.keep_collection_history();

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'authored collection history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE knowledge.entities (
    entity_id text COLLATE "C" PRIMARY KEY CHECK (entity_id ~ '^knowledge_entity_[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
    box_id text NOT NULL CHECK (octet_length(box_id) BETWEEN 1 AND 105),
    scope_id text NOT NULL REFERENCES scopes.scopes(scope_id),
    project_id text REFERENCES projects.projects(project_id),
    entity_kind text NOT NULL CHECK (entity_kind IN ('person', 'organization', 'publication', 'concept')),
    label text NOT NULL CHECK (octet_length(label) BETWEEN 1 AND 512),
    aliases jsonb NOT NULL CHECK (jsonb_array_length(aliases) BETWEEN 0 AND 16),
    author_actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (box_id, scope_id, entity_id)
);

CREATE TABLE knowledge.entity_name_keys (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    name_key text COLLATE "C" NOT NULL CHECK (octet_length(name_key) BETWEEN 1 AND 1024),
    entity_id text COLLATE "C" NOT NULL,
    PRIMARY KEY (box_id, scope_id, name_key, entity_id),
    FOREIGN KEY (box_id, scope_id, entity_id) REFERENCES knowledge.entities(box_id, scope_id, entity_id)
);

CREATE TABLE knowledge.entity_identifiers (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    namespace text COLLATE "C" NOT NULL,
    stable_value text COLLATE "C" NOT NULL,
    entity_id text COLLATE "C" NOT NULL,
    PRIMARY KEY (box_id, scope_id, namespace, stable_value),
    UNIQUE (box_id, scope_id, entity_id, namespace),
    FOREIGN KEY (box_id, scope_id, entity_id) REFERENCES knowledge.entities(box_id, scope_id, entity_id),
    CHECK (
        (namespace = 'uuid' AND stable_value ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$') OR
        (namespace = 'wikidata' AND stable_value ~ '^Q[1-9][0-9]{0,19}$')
    )
);

CREATE TABLE knowledge.entity_registrations (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    request_key_hash bytea NOT NULL CHECK (octet_length(request_key_hash) = 32),
    input_hash bytea NOT NULL CHECK (octet_length(input_hash) = 32),
    entity_id text COLLATE "C" NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('created', 'reused')),
    event_id text NOT NULL UNIQUE REFERENCES events.events(event_id),
    PRIMARY KEY (box_id, scope_id, actor_id, origin_node_id, request_key_hash),
    FOREIGN KEY (box_id, scope_id, entity_id) REFERENCES knowledge.entities(box_id, scope_id, entity_id)
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'authored entity history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

-- +goose Up
SET LOCAL lock_timeout = '5s';

-- Endpoint kinds and scope are part of the foreign keys below. Existing
-- identities keep their IDs, columns and history.
CREATE UNIQUE INDEX knowledge_entity_typed_endpoint
    ON knowledge.entities (box_id, scope_id, entity_id, entity_kind);

CREATE TABLE knowledge.relationship_definitions (
    definition_key text COLLATE "C" NOT NULL CHECK (definition_key ~ '^[a-z][a-z0-9_]{0,63}$'),
    definition_version integer NOT NULL CHECK (definition_version > 0),
    subject_kind text NOT NULL CHECK (subject_kind IN ('person', 'organization', 'publication', 'concept')),
    object_kind text NOT NULL CHECK (object_kind IN ('person', 'organization', 'publication', 'concept')),
    PRIMARY KEY (definition_key, definition_version),
    UNIQUE (definition_key, definition_version, subject_kind, object_kind)
);

INSERT INTO knowledge.relationship_definitions VALUES
    ('worked_at', 1, 'person', 'organization'),
    ('authored', 1, 'person', 'publication');

CREATE TABLE knowledge.relationships (
    relationship_id text COLLATE "C" PRIMARY KEY
        CHECK (relationship_id ~ '^knowledge_relationship_[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
    box_id text NOT NULL,
    scope_id text NOT NULL REFERENCES scopes.scopes(scope_id),
    project_id text REFERENCES projects.projects(project_id),
    UNIQUE (box_id, scope_id, relationship_id)
);

CREATE TABLE knowledge.relationship_assertions (
    assertion_id text COLLATE "C" PRIMARY KEY
        CHECK (assertion_id ~ '^knowledge_claim_[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
    box_id text NOT NULL,
    scope_id text NOT NULL,
    relationship_id text COLLATE "C" NOT NULL,
    definition_key text COLLATE "C" NOT NULL,
    definition_version integer NOT NULL,
    subject_id text COLLATE "C" NOT NULL,
    subject_kind text NOT NULL,
    object_id text COLLATE "C" NOT NULL,
    object_kind text NOT NULL,
    valid_from timestamptz,
    valid_until timestamptz,
    certainty text NOT NULL CHECK (certainty IN ('uncertain', 'likely', 'confirmed')),
    source_kind text NOT NULL CHECK (source_kind IN ('entity_registration', 'managed')),
    source_ref text NOT NULL CHECK (source_ref ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,255}$'),
    source_location text NOT NULL CHECK (source_location ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,255}$'),
    source_revision text NOT NULL CHECK (source_revision ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,255}$'),
    source_observed_at timestamptz NOT NULL,
    source_producer text NOT NULL CHECK (source_producer ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,255}$'),
    source_registration_event_id text GENERATED ALWAYS AS
        (CASE WHEN source_kind = 'entity_registration' THEN source_revision END) STORED
        REFERENCES knowledge.entity_registrations(event_id),
    author_actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (subject_id <> object_id),
    CHECK (valid_from IS NULL OR valid_until IS NULL OR valid_from < valid_until),
    UNIQUE (box_id, scope_id, relationship_id, assertion_id),
    FOREIGN KEY (box_id, scope_id, relationship_id)
        REFERENCES knowledge.relationships(box_id, scope_id, relationship_id),
    FOREIGN KEY (box_id, scope_id, subject_id, subject_kind)
        REFERENCES knowledge.entities(box_id, scope_id, entity_id, entity_kind),
    FOREIGN KEY (box_id, scope_id, object_id, object_kind)
        REFERENCES knowledge.entities(box_id, scope_id, entity_id, entity_kind),
    FOREIGN KEY (definition_key, definition_version, subject_kind, object_kind)
        REFERENCES knowledge.relationship_definitions(definition_key, definition_version, subject_kind, object_kind)
);

CREATE INDEX relationship_assertions_by_subject
    ON knowledge.relationship_assertions (box_id, scope_id, subject_id, assertion_id);
CREATE INDEX relationship_assertions_by_object
    ON knowledge.relationship_assertions (box_id, scope_id, object_id, assertion_id);

CREATE TABLE knowledge.relationship_decisions (
    decision_id text COLLATE "C" PRIMARY KEY
        CHECK (decision_id ~ '^knowledge_relationship_decision_[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
    box_id text NOT NULL,
    scope_id text NOT NULL,
    relationship_id text COLLATE "C" NOT NULL,
    assertion_id text COLLATE "C" NOT NULL,
    action text NOT NULL CHECK (action IN ('accept', 'reject', 'correct')),
    replacement_id text COLLATE "C",
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    decided_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((action = 'correct') = (replacement_id IS NOT NULL)),
    CHECK (replacement_id <> assertion_id),
    UNIQUE (box_id, scope_id, relationship_id, assertion_id, decision_id),
    FOREIGN KEY (box_id, scope_id, relationship_id, assertion_id)
        REFERENCES knowledge.relationship_assertions(box_id, scope_id, relationship_id, assertion_id),
    FOREIGN KEY (box_id, scope_id, relationship_id, replacement_id)
        REFERENCES knowledge.relationship_assertions(box_id, scope_id, relationship_id, assertion_id)
);

CREATE UNIQUE INDEX relationship_decisions_review_once
    ON knowledge.relationship_decisions (assertion_id) WHERE action IN ('accept', 'reject');
CREATE UNIQUE INDEX relationship_decisions_correct_once
    ON knowledge.relationship_decisions (assertion_id) WHERE action = 'correct';
CREATE UNIQUE INDEX relationship_decisions_replacement_once
    ON knowledge.relationship_decisions (replacement_id) WHERE replacement_id IS NOT NULL;

-- A correction adds a decision and a replacement. Prior authored records
-- remain addressable even when evidence access is later revoked.
-- +goose StatementBegin
CREATE FUNCTION knowledge.keep_relationship_history() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'authored relationship history is append-only' USING ERRCODE = '55000';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER keep_relationship_assertion_history
    BEFORE UPDATE OR DELETE ON knowledge.relationship_assertions
    FOR EACH ROW EXECUTE FUNCTION knowledge.keep_relationship_history();
CREATE TRIGGER keep_relationship_decision_history
    BEFORE UPDATE OR DELETE ON knowledge.relationship_decisions
    FOR EACH ROW EXECUTE FUNCTION knowledge.keep_relationship_history();

CREATE TABLE knowledge.relationship_requests (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    request_key_hash bytea NOT NULL CHECK (octet_length(request_key_hash) = 32),
    input_hash bytea NOT NULL CHECK (octet_length(input_hash) = 32),
    relationship_id text COLLATE "C" NOT NULL,
    assertion_id text COLLATE "C" NOT NULL,
    decision_id text COLLATE "C",
    event_id text NOT NULL UNIQUE REFERENCES events.events(event_id),
    PRIMARY KEY (box_id, scope_id, actor_id, origin_node_id, request_key_hash),
    FOREIGN KEY (box_id, scope_id, relationship_id, assertion_id)
        REFERENCES knowledge.relationship_assertions(box_id, scope_id, relationship_id, assertion_id),
    FOREIGN KEY (box_id, scope_id, relationship_id, assertion_id, decision_id)
        REFERENCES knowledge.relationship_decisions(box_id, scope_id, relationship_id, assertion_id, decision_id)
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'authored relationship history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

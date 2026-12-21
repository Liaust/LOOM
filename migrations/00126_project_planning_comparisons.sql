-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE projects.planning_comparison_sources (
    source_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    box_id text NOT NULL CHECK (octet_length(box_id) BETWEEN 1 AND 105),
    scope_id text NOT NULL REFERENCES scopes.scopes(scope_id),
    project_id text NOT NULL REFERENCES projects.projects(project_id),
    provider text NOT NULL CHECK (provider = 'basecamp'),
    account_kind text NOT NULL CHECK (account_kind = 'personal'),
    account_id text NOT NULL CHECK (account_id ~ '^[1-9][0-9]{0,19}$'),
    source_project_id text NOT NULL CHECK (source_project_id ~ '^[1-9][0-9]{0,19}$'),
    UNIQUE (box_id, scope_id, project_id, provider, account_kind, account_id, source_project_id)
);

CREATE TABLE projects.planning_comparison_refs (
    source_id uuid NOT NULL REFERENCES projects.planning_comparison_sources(source_id),
    record_kind text NOT NULL CHECK (record_kind IN ('task_list', 'task', 'card_table', 'card_column', 'card', 'comment', 'card_move')),
    external_id text NOT NULL CHECK (external_id ~ '^[1-9][0-9]{0,19}$'),
    local_id uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    PRIMARY KEY (source_id, record_kind, external_id)
);

-- Each revision also serves as its command receipt. The unique, consecutive
-- chain makes the last committed ordinal the one head without a mutable row.
CREATE TABLE projects.planning_comparisons (
    comparison_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    source_id uuid NOT NULL REFERENCES projects.planning_comparison_sources(source_id),
    ordinal bigint NOT NULL CHECK (ordinal > 0),
    previous_id uuid,
    previous_ordinal bigint GENERATED ALWAYS AS (ordinal - 1) STORED,
    source_revision text NOT NULL CHECK (source_revision ~ '^[A-Za-z0-9][A-Za-z0-9._:+-]{0,95}$'),
    projection jsonb NOT NULL CHECK (jsonb_typeof(projection) = 'object'),
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    request_hash bytea NOT NULL CHECK (octet_length(request_hash) = 32),
    input_hash bytea NOT NULL CHECK (octet_length(input_hash) = 32),
    event_id text NOT NULL UNIQUE REFERENCES events.events(event_id),
    captured_at timestamptz NOT NULL,
    CHECK ((ordinal = 1) = (previous_id IS NULL)),
    UNIQUE (source_id, ordinal),
    UNIQUE (source_id, comparison_id, ordinal),
    UNIQUE (source_id, source_revision),
    UNIQUE (source_id, actor_id, node_id, request_hash),
    FOREIGN KEY (source_id, previous_id, previous_ordinal)
        REFERENCES projects.planning_comparisons (source_id, comparison_id, ordinal)
);

-- +goose StatementBegin
CREATE FUNCTION projects.keep_planning_comparison_history() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'planning comparison history is append-only' USING ERRCODE = '55000';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER keep_planning_comparison_sources
    BEFORE UPDATE OR DELETE OR TRUNCATE ON projects.planning_comparison_sources
    FOR EACH STATEMENT EXECUTE FUNCTION projects.keep_planning_comparison_history();
CREATE TRIGGER keep_planning_comparison_refs
    BEFORE UPDATE OR DELETE OR TRUNCATE ON projects.planning_comparison_refs
    FOR EACH STATEMENT EXECUTE FUNCTION projects.keep_planning_comparison_history();
CREATE TRIGGER keep_planning_comparisons
    BEFORE UPDATE OR DELETE OR TRUNCATE ON projects.planning_comparisons
    FOR EACH STATEMENT EXECUTE FUNCTION projects.keep_planning_comparison_history();

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'planning comparison history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

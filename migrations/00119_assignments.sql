-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE SCHEMA assignments;

CREATE TABLE assignments.assignments (
    assignment_id text PRIMARY KEY,
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    scope_id text NOT NULL REFERENCES scopes.scopes(scope_id),
    box_id text NOT NULL CHECK (octet_length(box_id) BETWEEN 1 AND 105),
    project_id text REFERENCES projects.projects(project_id),
    root_id text NOT NULL REFERENCES assignments.assignments(assignment_id),
    parent_id text REFERENCES assignments.assignments(assignment_id),
    runtime text NOT NULL CHECK (runtime = 'openclaw'),
    objective text NOT NULL CHECK (octet_length(objective) BETWEEN 1 AND 4096),
    stop_condition text NOT NULL CHECK (octet_length(stop_condition) BETWEEN 1 AND 1024),
    max_steps integer NOT NULL CHECK (max_steps BETWEEN 1 AND 1000),
    time_limit_seconds integer NOT NULL CHECK (time_limit_seconds BETWEEN 1 AND 2592000),
    source_refs text[] NOT NULL CHECK (cardinality(source_refs) BETWEEN 1 AND 16),
    result_destination text NOT NULL CHECK (octet_length(result_destination) BETWEEN 1 AND 128),
    return_route text NOT NULL CHECK (octet_length(return_route) BETWEEN 1 AND 128),
    request_key text NOT NULL CHECK (octet_length(request_key) BETWEEN 1 AND 96),
    request_digest bytea NOT NULL CHECK (octet_length(request_digest) = 32),
    status text NOT NULL DEFAULT 'queued' CHECK (status IN
        ('queued', 'dispatching', 'running', 'waiting', 'resuming', 'blocked', 'stop_requested', 'cancelled', 'completed', 'failed')),
    current_attempt_id text,
    generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
    checkpoint_step integer NOT NULL DEFAULT 0 CHECK (checkpoint_step >= 0 AND checkpoint_step <= max_steps),
    pending_request_ref text CHECK (octet_length(pending_request_ref) BETWEEN 1 AND 128),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    deadline_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (actor_id, request_key),
    CHECK ((parent_id IS NULL) = (root_id = assignment_id)),
    CHECK (parent_id IS DISTINCT FROM assignment_id),
    CHECK ((status = 'waiting') = (pending_request_ref IS NOT NULL)),
    CHECK (status NOT IN ('dispatching','running','waiting','resuming','blocked','stop_requested','completed','failed')
        OR current_attempt_id IS NOT NULL)
);

CREATE INDEX assignments_scope_list_idx ON assignments.assignments
    (box_id, actor_id, origin_node_id, scope_id, assignment_id DESC);
CREATE INDEX assignments_parent_idx ON assignments.assignments
    (parent_id, assignment_id) WHERE parent_id IS NOT NULL;

CREATE TABLE assignments.attempts (
    attempt_id text PRIMARY KEY,
    assignment_id text NOT NULL REFERENCES assignments.assignments(assignment_id),
    dispatch_ref text NOT NULL UNIQUE,
    generation bigint NOT NULL CHECK (generation > 0),
    lease_token text,
    lease_expires_at timestamptz,
    session_ref text UNIQUE CHECK (octet_length(session_ref) BETWEEN 1 AND 128),
    provider_operation_ref text UNIQUE CHECK (octet_length(provider_operation_ref) BETWEEN 1 AND 128),
    disposition text NOT NULL DEFAULT 'current' CHECK (disposition IN ('current','not_started','stopped','failed','accepted')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (assignment_id, attempt_id),
    CHECK ((session_ref IS NULL) = (provider_operation_ref IS NULL)),
    CHECK ((lease_token IS NULL) = (lease_expires_at IS NULL)),
    CHECK (disposition = 'current' OR lease_token IS NULL)
);

ALTER TABLE assignments.assignments ADD FOREIGN KEY (assignment_id, current_attempt_id)
    REFERENCES assignments.attempts(assignment_id, attempt_id);

CREATE TABLE assignments.checkpoints (
    assignment_id text NOT NULL,
    attempt_id text NOT NULL,
    step integer NOT NULL CHECK (step BETWEEN 1 AND 1000),
    progress text NOT NULL CHECK (octet_length(progress) BETWEEN 1 AND 2048),
    evidence_refs text[] NOT NULL CHECK (cardinality(evidence_refs) BETWEEN 0 AND 16),
    remaining_leads text[] NOT NULL CHECK (cardinality(remaining_leads) BETWEEN 0 AND 12),
    next_step text NOT NULL CHECK (octet_length(next_step) BETWEEN 1 AND 512),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (assignment_id, step),
    FOREIGN KEY (assignment_id, attempt_id) REFERENCES assignments.attempts(assignment_id, attempt_id)
);

CREATE TABLE assignments.results (
    assignment_id text PRIMARY KEY,
    attempt_id text NOT NULL,
    result_ref text NOT NULL CHECK (octet_length(result_ref) BETWEEN 1 AND 128),
    result_revision_ref text NOT NULL CHECK (octet_length(result_revision_ref) BETWEEN 1 AND 128),
    evidence_refs text[] NOT NULL CHECK (cardinality(evidence_refs) BETWEEN 1 AND 16),
    accepted_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (assignment_id, attempt_id) REFERENCES assignments.attempts(assignment_id, attempt_id)
);

CREATE TABLE assignments.reconciliation_receipts (
    attempt_id text NOT NULL,
    assignment_id text NOT NULL,
    observed_revision bigint NOT NULL CHECK (observed_revision > 0),
    outcome text NOT NULL CHECK (outcome IN ('uncertain','attached','not_started','stopped','failed')),
    evidence_ref text NOT NULL CHECK (octet_length(evidence_ref) BETWEEN 1 AND 128),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (attempt_id, observed_revision),
    FOREIGN KEY (assignment_id, attempt_id) REFERENCES assignments.attempts(assignment_id, attempt_id)
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'assignment history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

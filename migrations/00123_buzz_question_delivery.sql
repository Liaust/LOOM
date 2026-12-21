-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE assignments.buzz_question_deliveries (
    question_ref text NOT NULL REFERENCES assignments.questions(question_ref),
    question_revision bigint NOT NULL CHECK (question_revision = 1),
    assignment_id text NOT NULL,
    owner_revision bigint NOT NULL CHECK (owner_revision > 0),
    box_id text NOT NULL CHECK (octet_length(box_id) BETWEEN 1 AND 105),
    scope_id text NOT NULL REFERENCES scopes.scopes(scope_id),
    recipient_actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    route_version text NOT NULL CHECK (route_version ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$'),
    relay_ref text NOT NULL CHECK (relay_ref ~ '^buzz-relay:[A-Za-z0-9][A-Za-z0-9._-]{0,95}$'),
    service_sender_id text NOT NULL CHECK (service_sender_id ~ '^[0-9a-f]{64}$'),
    channel_id uuid NOT NULL CHECK (channel_id <> '00000000-0000-0000-0000-000000000000'),
    event_id text CONSTRAINT buzz_question_delivery_event_unique UNIQUE CHECK (event_id ~ '^[0-9a-f]{64}$'),
    thread_root_id text CHECK (thread_root_id ~ '^[0-9a-f]{64}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    pinned_at timestamptz,
    reserved_at timestamptz,
    uncertain_at timestamptz,
    confirmed_at timestamptz,
    PRIMARY KEY (question_ref, question_revision),
    FOREIGN KEY (assignment_id, owner_revision) REFERENCES assignments.questions(assignment_id, owner_revision),
    CHECK ((event_id IS NULL) = (thread_root_id IS NULL)),
    CHECK ((event_id IS NULL) = (pinned_at IS NULL)),
    CHECK (pinned_at IS NULL OR pinned_at >= created_at),
    CHECK (reserved_at IS NULL OR (pinned_at IS NOT NULL AND reserved_at >= pinned_at)),
    CHECK (uncertain_at IS NULL OR (reserved_at IS NOT NULL AND uncertain_at >= reserved_at)),
    CHECK (confirmed_at IS NULL OR (reserved_at IS NOT NULL AND confirmed_at >= COALESCE(uncertain_at, reserved_at)))
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Buzz question delivery history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

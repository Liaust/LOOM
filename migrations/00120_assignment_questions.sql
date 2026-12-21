-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE assignments.questions (
    question_ref text PRIMARY KEY CHECK (octet_length(question_ref) BETWEEN 1 AND 128),
    assignment_id text NOT NULL,
    attempt_id text NOT NULL,
    box_id text NOT NULL CHECK (octet_length(box_id) BETWEEN 1 AND 105),
    scope_id text NOT NULL REFERENCES scopes.scopes(scope_id),
    recipient_actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    prompt text NOT NULL CHECK (octet_length(prompt) BETWEEN 1 AND 2048),
    inaction_consequence text NOT NULL CHECK (octet_length(inaction_consequence) BETWEEN 1 AND 1024),
    evidence_refs text[] NOT NULL CHECK (cardinality(evidence_refs) BETWEEN 0 AND 16),
    choices jsonb NOT NULL CHECK (jsonb_array_length(choices) BETWEEN 1 AND 8),
    continuation_kind text NOT NULL CHECK (continuation_kind = 'resume_assignment'),
    proposal_ref text NOT NULL CHECK (octet_length(proposal_ref) BETWEEN 1 AND 128),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision IN (1, 2)),
    owner_revision bigint NOT NULL CHECK (owner_revision > 0),
    expires_at timestamptz NOT NULL,
    opened_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    answer_choice text CHECK (octet_length(answer_choice) BETWEEN 1 AND 96),
    answer_text text CHECK (octet_length(answer_text) BETWEEN 1 AND 2048),
    resolved_at timestamptz,
    UNIQUE (assignment_id, owner_revision),
    FOREIGN KEY (assignment_id, attempt_id) REFERENCES assignments.attempts(assignment_id, attempt_id),
    CHECK (expires_at > opened_at),
    CHECK (resolved_at IS NULL OR resolved_at BETWEEN opened_at AND expires_at),
    CHECK ((resolved_at IS NULL) = (revision = 1)),
    CHECK ((resolved_at IS NULL) = (answer_choice IS NULL)),
    CHECK (answer_text IS NULL OR resolved_at IS NOT NULL)
);

CREATE INDEX assignment_questions_pending_idx ON assignments.questions
    (box_id, scope_id, recipient_actor_id, question_ref DESC) WHERE resolved_at IS NULL;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'assignment question history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

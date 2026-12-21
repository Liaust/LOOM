-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE assignments.buzz_question_replies (
    event_id text PRIMARY KEY CHECK (event_id ~ '^[0-9a-f]{64}$'),
    parent_event_id text NOT NULL UNIQUE REFERENCES assignments.buzz_question_deliveries(event_id),
    sender_id text NOT NULL CHECK (sender_id ~ '^[0-9a-f]{64}$'),
    grant_version text NOT NULL CHECK (grant_version ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$'),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (event_id <> parent_event_id)
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Buzz question reply history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

-- +goose Up
SET LOCAL lock_timeout = '5s';

-- Owner operations have their own durable identity. Existing foreign keys
-- continue to protect worker-linked history through the reader transition.
ALTER TABLE maintenance.operations ALTER COLUMN worker_instance_id DROP NOT NULL;
ALTER TABLE maintenance.findings ALTER COLUMN worker_instance_id DROP NOT NULL;

CREATE TABLE knowledge.notes_maintenance_progress (
    operation text PRIMARY KEY CHECK (operation IN ('admission', 'projection', 'heavy')),
    cursor jsonb NOT NULL CHECK (jsonb_typeof(cursor) = 'object'),
    attempt_id text NOT NULL,
    last_status text NOT NULL,
    last_result jsonb NOT NULL,
    last_counters jsonb NOT NULL,
    started_at timestamptz NOT NULL,
    observed_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE notes_workspace.runtime_progress (
    replica_id text PRIMARY KEY,
    cursor jsonb NOT NULL CHECK (jsonb_typeof(cursor) = 'object'),
    last_result jsonb NOT NULL CHECK (jsonb_typeof(last_result) = 'object'),
    observed_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'native maintenance receipts are forward-only; down migration refused'; END $$;
-- +goose StatementEnd

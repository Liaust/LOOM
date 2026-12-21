-- +goose Up
SET LOCAL lock_timeout = '5s';

-- Keep the original FK and trigger for the compatibility writer. New
-- references have their own ID and share the very same scope and position.
ALTER TABLE events.object_revision_refs
    ALTER COLUMN event_id DROP NOT NULL,
    ADD COLUMN revision_id text,
    ADD CONSTRAINT object_revision_reference_identity
        CHECK ((event_id IS NOT NULL) <> (revision_id IS NOT NULL)) NOT VALID;
ALTER TABLE events.object_revision_refs VALIDATE CONSTRAINT object_revision_reference_identity;
CREATE UNIQUE INDEX object_revision_owner_id ON events.object_revision_refs (revision_id) WHERE revision_id IS NOT NULL;

-- The original global ID remains protected when present. New batches refer
-- to the existing owner row by its primary key.
ALTER TABLE sync.ingested_events
    ALTER COLUMN global_event_id DROP NOT NULL,
    ADD COLUMN actor_id text REFERENCES identity.actors(actor_id),
    ADD COLUMN scope_id text REFERENCES scopes.scopes(scope_id),
    ADD COLUMN correlation_id text,
    ADD CONSTRAINT ingested_event_owner CHECK (global_event_id IS NOT NULL OR actor_id IS NOT NULL) NOT VALID;
ALTER TABLE sync.ingested_events VALIDATE CONSTRAINT ingested_event_owner;

ALTER TABLE sync.deletion_requests
    ADD COLUMN requested_by_actor_id text REFERENCES identity.actors(actor_id),
    ADD COLUMN request_correlation_id text;

ALTER TABLE communication.messages
    ADD COLUMN queued_by_actor_id text REFERENCES identity.actors(actor_id),
    ADD COLUMN queued_from_node_id text REFERENCES nodes.nodes(node_id),
    ADD COLUMN request_scope_id text REFERENCES scopes.scopes(scope_id);

ALTER TABLE security.node_auth_credentials
    ADD COLUMN revoked_by_actor_id text REFERENCES identity.actors(actor_id),
    ADD COLUMN revoked_from_node_id text REFERENCES nodes.nodes(node_id),
    ADD COLUMN revoked_in_scope_id text REFERENCES scopes.scopes(scope_id),
    ADD COLUMN revocation_correlation_id text;

CREATE TABLE jobs.operator_history (
    receipt_id text PRIMARY KEY,
    job_id text NOT NULL REFERENCES jobs.jobs(job_id),
    attempt_id text REFERENCES jobs.job_attempts(job_attempt_id),
    scope_id text REFERENCES scopes.scopes(scope_id),
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    correlation_id text NOT NULL,
    action text NOT NULL CHECK (action IN ('timed_out', 'attention_acknowledged', 'attention_archived')),
    job_status text NOT NULL,
    note text NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT now(),
    CHECK (action = 'timed_out' OR attempt_id IS NULL)
);
CREATE INDEX job_operator_history_lookup ON jobs.operator_history (job_id, attempt_id, recorded_at);

ALTER TABLE projects.planning_comparisons ALTER COLUMN event_id DROP NOT NULL;
ALTER TABLE projects.project_contract_registrations ADD COLUMN control_history jsonb NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE automation.schedules ADD COLUMN control_history jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE automation.integrations ADD COLUMN control_history jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE automation.integration_auth_profiles ADD COLUMN control_history jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE automation.direct_event_endpoints ADD COLUMN control_history jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE modules.installations ADD COLUMN control_history jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE capabilities.provider_advertisements ADD COLUMN review_history jsonb NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE policy.decisions ADD COLUMN request_correlation_id text;

CREATE TABLE policy.authorization_history (
    receipt_id text PRIMARY KEY,
    approval_id text REFERENCES policy.approvals(approval_id),
    grant_id text REFERENCES policy.grants(grant_id),
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    scope_id text REFERENCES scopes.scopes(scope_id),
    correlation_id text NOT NULL,
    action text NOT NULL,
    evidence jsonb NOT NULL CHECK (jsonb_typeof(evidence) = 'object'),
    recorded_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((approval_id IS NOT NULL) <> (grant_id IS NOT NULL))
);
CREATE INDEX authorization_history_approval ON policy.authorization_history (approval_id, recorded_at) WHERE approval_id IS NOT NULL;
CREATE INDEX authorization_history_grant ON policy.authorization_history (grant_id, recorded_at) WHERE grant_id IS NOT NULL;

-- Enables and disables replace file metadata. Deletion removes the file.
-- Keep the operator's outcome and queued revision with the backup owner.
CREATE TABLE backup.contract_control_receipts (
    receipt_id text PRIMARY KEY,
    box_id text,
    contract_key text NOT NULL,
    action text NOT NULL CHECK (action IN ('enable', 'disable', 'delete')),
    actor_id text NOT NULL REFERENCES identity.actors(actor_id),
    origin_node_id text NOT NULL REFERENCES nodes.nodes(node_id),
    scope_id text REFERENCES scopes.scopes(scope_id),
    correlation_id text NOT NULL,
    node_apply_queued boolean NOT NULL,
    desired_revision bigint NOT NULL,
    completed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX backup_contract_control_lookup ON backup.contract_control_receipts (box_id, contract_key, completed_at);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'owner history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

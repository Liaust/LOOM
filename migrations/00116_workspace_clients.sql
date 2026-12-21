-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE security.node_auth_credentials
  DROP CONSTRAINT node_auth_credentials_credential_kind_check;
ALTER TABLE security.node_auth_credentials
  ADD CONSTRAINT node_auth_credentials_credential_kind_check CHECK
  (credential_kind IN ('node_token_bootstrap','node_keypair','node_certificate','mtls_certificate','workspace_client'));

CREATE TABLE security.workspace_client_invitations (
  id text PRIMARY KEY,
  secret_hash text UNIQUE NOT NULL,
  display_name text NOT NULL,
  grants jsonb NOT NULL CHECK (jsonb_typeof(grants) = 'array'),
  issued_by_actor_id text NOT NULL REFERENCES identity.actors(actor_id),
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  redeemed_at timestamptz,
  node_id text REFERENCES nodes.nodes(node_id)
);

-- +goose Down
-- Never discard paired-device or invitation history during service rollback.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Workspace client history requires an explicitly reviewed database restore, not a destructive down migration'; END $$;
-- +goose StatementEnd

-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE knowledge.revision_subscriptions (
    scope_id text NOT NULL,
    consumer_id text NOT NULL,
    box_id text COLLATE "C" NOT NULL CHECK (box_id ~ '^box_[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
    PRIMARY KEY (scope_id, consumer_id),
    UNIQUE (scope_id, consumer_id, box_id),
    FOREIGN KEY (scope_id, consumer_id)
        REFERENCES events.object_revision_checkpoints (scope_id, consumer_id)
);

-- Even an empty snapshot owns its checkpoint and cannot rebind it to a Box.
-- +goose StatementBegin
CREATE FUNCTION knowledge.keep_revision_subscription() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'knowledge revision subscriptions are immutable' USING ERRCODE = '55000';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER keep_revision_subscription
    BEFORE UPDATE OR DELETE ON knowledge.revision_subscriptions
    FOR EACH ROW EXECUTE FUNCTION knowledge.keep_revision_subscription();

-- One current decision per subscribed object. A withdrawal position fences
-- any earlier projection of that object even when it is currently eligible.
CREATE TABLE knowledge.revision_decisions (
    scope_id text NOT NULL,
    consumer_id text NOT NULL,
    box_id text COLLATE "C" NOT NULL,
    object_id text COLLATE "C" NOT NULL CHECK (object_id ~ '^object_[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
    version_id text COLLATE "C" NOT NULL CHECK (version_id = '' OR version_id ~ '^version_[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
    content_hash text COLLATE "C" NOT NULL,
    policy_fingerprint text COLLATE "C" NOT NULL,
    withdrawal_reason text NOT NULL CHECK (octet_length(withdrawal_reason) <= 64),
    stages jsonb NOT NULL CHECK (jsonb_typeof(stages) = 'array' AND jsonb_array_length(stages) <= 6),
    last_withdrawal_position bigint CHECK (last_withdrawal_position >= 0),
    PRIMARY KEY (scope_id, consumer_id, object_id),
    FOREIGN KEY (scope_id, consumer_id, box_id)
        REFERENCES knowledge.revision_subscriptions (scope_id, consumer_id, box_id),
    CHECK ((withdrawal_reason = '' AND version_id <> '' AND
            content_hash ~ '^sha256:[0-9a-f]{64}$' AND policy_fingerprint ~ '^sha256:[0-9a-f]{64}$' AND
            jsonb_array_length(stages) > 0) OR
           (withdrawal_reason <> '' AND version_id = '' AND content_hash = '' AND policy_fingerprint = '' AND
            stages = '[]'::jsonb AND last_withdrawal_position IS NOT NULL))
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'knowledge revision decisions are forward-only; down migration refused'; END $$;
-- +goose StatementEnd

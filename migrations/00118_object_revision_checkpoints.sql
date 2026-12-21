-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE events.object_revision_checkpoints (
    scope_id text NOT NULL REFERENCES scopes.scopes(scope_id) ON DELETE CASCADE,
    consumer_id text NOT NULL CHECK (consumer_id COLLATE "C" ~ '^[a-z][a-z0-9._-]{0,62}$'),
    feed_version integer NOT NULL CHECK (feed_version > 0),
    position bigint NOT NULL CHECK (position >= 0),
    last_event_id text CHECK (octet_length(last_event_id) BETWEEN 1 AND 64),
    PRIMARY KEY (scope_id, consumer_id),
    CHECK (last_event_id IS NULL OR position > 0)
);

-- Only version references can be isolated. Evidence survives removal of the
-- original feed entry and holds no content or free-text diagnostic message.
CREATE TABLE events.object_revision_isolations (
    scope_id text NOT NULL,
    consumer_id text NOT NULL,
    position bigint NOT NULL CHECK (position > 0),
    event_id text NOT NULL CHECK (octet_length(event_id) BETWEEN 1 AND 64),
    object_id text NOT NULL CHECK (octet_length(object_id) BETWEEN 1 AND 64),
    object_version_id text NOT NULL CHECK (octet_length(object_version_id) BETWEEN 1 AND 64),
    reason_code text NOT NULL CHECK (reason_code IN ('missing_version', 'invalid_version')),
    PRIMARY KEY (scope_id, consumer_id, position),
    FOREIGN KEY (scope_id, consumer_id)
        REFERENCES events.object_revision_checkpoints(scope_id, consumer_id) ON DELETE CASCADE
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'object revision checkpoints are forward-only; down migration refused'; END $$;
-- +goose StatementEnd

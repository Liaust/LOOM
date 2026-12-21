-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE TABLE events.object_revision_heads (
    scope_id text PRIMARY KEY REFERENCES scopes.scopes(scope_id) ON DELETE CASCADE,
    position bigint NOT NULL CHECK (position > 0)
);

CREATE TABLE events.object_revision_refs (
    scope_id text NOT NULL REFERENCES events.object_revision_heads(scope_id) ON DELETE CASCADE,
    position bigint NOT NULL CHECK (position > 0),
    event_id text NOT NULL UNIQUE REFERENCES events.events(event_id) ON DELETE CASCADE,
    event_type text NOT NULL,
    object_id text NOT NULL,
    object_version_id text,
    object_scope_link_id text,
    PRIMARY KEY (scope_id, position),
    CHECK (
        (event_type = 'object.version.created' AND object_version_id IS NOT NULL AND object_scope_link_id IS NULL)
        OR (event_type = 'object.scope_linked' AND object_scope_link_id IS NOT NULL AND object_version_id IS NULL)
    )
);

-- +goose StatementBegin
CREATE FUNCTION events.append_object_revision_ref() RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    feed_position bigint;
    version_id text;
    link_id text;
    previous_lock_timeout integer;
BEGIN
    IF NEW.target_kind IS DISTINCT FROM 'object' OR NEW.target_id IS DISTINCT FROM NEW.payload ->> 'object_id' THEN
        RAISE EXCEPTION 'revision event has inconsistent object identity' USING ERRCODE = '23514';
    END IF;

    -- Check the references against the Core rows in the source transaction.
    IF NEW.event_type = 'object.version.created' THEN
        SELECT v.object_version_id INTO version_id
        FROM objects.object_versions v
        WHERE v.object_version_id = NEW.payload ->> 'version_id'
          AND v.object_id = NEW.target_id
          AND EXISTS (
              SELECT 1 FROM objects.object_scope_links l
              WHERE l.object_id = v.object_id AND l.scope_id = NEW.scope_id
          );
        IF NOT FOUND THEN
            RAISE EXCEPTION 'revision version does not belong to the event object and scope' USING ERRCODE = '23514';
        END IF;
    ELSE
        SELECT l.object_scope_link_id INTO link_id
        FROM objects.object_scope_links l
        WHERE l.object_scope_link_id = NEW.payload ->> 'object_scope_link_id'
          AND l.object_id = NEW.target_id AND l.scope_id = NEW.scope_id;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'revision link does not belong to the event object and scope' USING ERRCODE = '23514';
        END IF;
    END IF;

    -- Preserve shorter caller budgets. Restore the setting after the append.
    SELECT setting::integer INTO previous_lock_timeout FROM pg_catalog.pg_settings WHERE name = 'lock_timeout';
    IF previous_lock_timeout = 0 OR previous_lock_timeout > 1000 THEN
        PERFORM pg_catalog.set_config('lock_timeout', '1s', true);
    END IF;

    -- The head row serializes commits for just this scope. Aborts undo both writes.
    INSERT INTO events.object_revision_heads AS head (scope_id, position)
    VALUES (NEW.scope_id, 1)
    ON CONFLICT (scope_id) DO UPDATE SET position = head.position + 1
    RETURNING position INTO feed_position;

    INSERT INTO events.object_revision_refs
        (scope_id, position, event_id, event_type, object_id, object_version_id, object_scope_link_id)
    VALUES (NEW.scope_id, feed_position, NEW.event_id, NEW.event_type, NEW.target_id, version_id, link_id);

    IF previous_lock_timeout = 0 OR previous_lock_timeout > 1000 THEN
        PERFORM pg_catalog.set_config('lock_timeout', previous_lock_timeout::text || 'ms', true);
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER append_object_revision_ref
AFTER INSERT ON events.events
FOR EACH ROW
WHEN (NEW.event_type IN ('object.version.created', 'object.scope_linked')
      AND NEW.event_level = 'audit' AND NEW.visibility_class = 'internal' AND NEW.scope_id IS NOT NULL)
EXECUTE FUNCTION events.append_object_revision_ref();

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'object revision feed history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

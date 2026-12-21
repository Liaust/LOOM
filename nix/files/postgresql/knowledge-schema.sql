-- Run as the Knowledge role after the three schemas have been assigned to it.
BEGIN;
SET LOCAL search_path = pg_catalog;

CREATE TABLE IF NOT EXISTS shared.items (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    area text NOT NULL CHECK (area IN ('personal', 'company', 'shared')),
    kind text NOT NULL CHECK (btrim(kind) <> ''),
    name text NOT NULL CHECK (btrim(name) <> ''),
    identity_key text CHECK (btrim(identity_key) <> ''),
    UNIQUE (area, kind, identity_key)
);

CREATE TABLE IF NOT EXISTS shared.aliases (
    item_id text NOT NULL REFERENCES shared.items ON DELETE CASCADE,
    name text NOT NULL CHECK (btrim(name) <> ''),
    PRIMARY KEY (item_id, name)
);

CREATE TABLE IF NOT EXISTS shared.identifiers (
    item_id text NOT NULL REFERENCES shared.items ON DELETE CASCADE,
    namespace text NOT NULL,
    value text NOT NULL,
    PRIMARY KEY (item_id, namespace, value)
);

CREATE TABLE IF NOT EXISTS shared.definitions (
    key text NOT NULL CHECK (btrim(key) <> ''),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    subject_kind text NOT NULL CHECK (btrim(subject_kind) <> ''),
    object_kind text NOT NULL CHECK (btrim(object_kind) <> ''),
    PRIMARY KEY (key, version)
);

INSERT INTO shared.definitions (key, subject_kind, object_kind) VALUES
    ('worked_at', 'person', 'organization'),
    ('authored', 'person', 'publication')
ON CONFLICT (key, version) DO NOTHING;

CREATE TABLE IF NOT EXISTS shared.relationships (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    definition_key text NOT NULL,
    definition_version integer NOT NULL DEFAULT 1,
    subject_id text NOT NULL REFERENCES shared.items (id),
    object_id text NOT NULL REFERENCES shared.items (id),
    valid_from timestamptz,
    valid_until timestamptz,
    source jsonb CHECK (jsonb_typeof(source) = 'object'),
    certainty text,
    supersedes_id text REFERENCES shared.relationships (id),
    withdrawn boolean NOT NULL DEFAULT false,
    CHECK (subject_id <> object_id),
    CHECK (supersedes_id <> id),
    CHECK (valid_from IS NULL OR valid_until IS NULL OR valid_from < valid_until),
    FOREIGN KEY (definition_key, definition_version) REFERENCES shared.definitions (key, version)
);

CREATE INDEX IF NOT EXISTS knowledge_relationships_subject ON shared.relationships (subject_id);
CREATE INDEX IF NOT EXISTS knowledge_relationships_object ON shared.relationships (object_id);
CREATE INDEX IF NOT EXISTS knowledge_relationships_supersedes ON shared.relationships (supersedes_id);

CREATE OR REPLACE VIEW shared.current_relationships AS
    SELECT r.* FROM shared.relationships r
    WHERE NOT r.withdrawn AND NOT EXISTS (
        SELECT FROM shared.relationships replacement WHERE replacement.supersedes_id = r.id
    );

CREATE TABLE IF NOT EXISTS shared.collections (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    area text NOT NULL CHECK (area IN ('personal', 'company', 'shared')),
    name text NOT NULL,
    purpose text,
    aliases text[] NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS shared.collection_members (
    collection_id text NOT NULL REFERENCES shared.collections ON DELETE CASCADE,
    item_id text NOT NULL REFERENCES shared.items ON DELETE CASCADE,
    PRIMARY KEY (collection_id, item_id)
);

CREATE TABLE IF NOT EXISTS shared.skill_references (
    item_id text NOT NULL REFERENCES shared.items ON DELETE CASCADE,
    position bigint NOT NULL CHECK (position > 0),
    pack text NOT NULL,
    skill text NOT NULL,
    release text NOT NULL,
    revision text NOT NULL,
    PRIMARY KEY (item_id, position)
);

COMMIT;

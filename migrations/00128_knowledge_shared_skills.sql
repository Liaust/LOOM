-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE knowledge.entities
    DROP CONSTRAINT entities_entity_kind_check,
    ADD CONSTRAINT entities_entity_kind_check
        CHECK (entity_kind IN ('person', 'organization', 'publication', 'concept', 'skill'));

CREATE TABLE knowledge.shared_skill_revisions (
    box_id text NOT NULL,
    scope_id text NOT NULL,
    entity_id text COLLATE "C" NOT NULL,
    entity_kind text GENERATED ALWAYS AS ('skill'::text) STORED NOT NULL,
    position bigint NOT NULL CHECK (position > 0),
    pack_name text COLLATE "C" NOT NULL
        CHECK (octet_length(pack_name) BETWEEN 1 AND 63 AND pack_name ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    skill_name text COLLATE "C" NOT NULL
        CHECK (octet_length(skill_name) BETWEEN 1 AND 63 AND skill_name ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    pack_release text COLLATE "C" NOT NULL CHECK (pack_release ~ '^[0-9A-Za-z][0-9A-Za-z.+-]{0,62}$'),
    review_revision text COLLATE "C" NOT NULL CHECK (review_revision ~ '^sha256:[0-9a-f]{64}$'),
    PRIMARY KEY (box_id, scope_id, entity_id, position),
    UNIQUE (box_id, scope_id, pack_name, pack_release, skill_name),
    FOREIGN KEY (box_id, scope_id, entity_id, entity_kind)
        REFERENCES knowledge.entities (box_id, scope_id, entity_id, entity_kind)
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'shared skill review history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

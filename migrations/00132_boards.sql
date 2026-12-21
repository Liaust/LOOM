-- +goose Up
CREATE SCHEMA boards;

CREATE TABLE boards.boards (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    title text NOT NULL,
    purpose text NOT NULL DEFAULT '',
    tags text[] NOT NULL DEFAULT '{}',
    fields jsonb NOT NULL DEFAULT '{}',
    inbox boolean NOT NULL DEFAULT false,
    filed_at timestamptz,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (NOT inbox OR filed_at IS NULL)
);
CREATE UNIQUE INDEX boards_single_inbox ON boards.boards (inbox) WHERE inbox;
CREATE INDEX boards_title_order ON boards.boards (title COLLATE "C", id);
INSERT INTO boards.boards (title, inbox) VALUES ('Inbox', true);

CREATE TABLE boards.tasks (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    board_id bigint NOT NULL REFERENCES boards.boards(id),
    title text NOT NULL,
    body text NOT NULL DEFAULT '',
    assignee text NOT NULL DEFAULT '',
    due_date date,
    tags text[] NOT NULL DEFAULT '{}',
    values jsonb NOT NULL DEFAULT '{}',
    completed_at timestamptz,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tasks_home_state ON boards.tasks (board_id, (completed_at IS NULL), due_date, id);
CREATE INDEX tasks_assignee_state ON boards.tasks (assignee, (completed_at IS NULL), due_date, id);

CREATE TABLE boards.notes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    task_id bigint NOT NULL REFERENCES boards.tasks(id),
    kind text NOT NULL CHECK (kind IN ('note', 'question', 'answer', 'withdraw')),
    text text NOT NULL,
    author text NOT NULL,
    needs text,
    question_id bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (task_id, id),
    FOREIGN KEY (task_id, question_id) REFERENCES boards.notes(task_id, id),
    CHECK ((kind = 'question') = (needs IS NOT NULL)),
    CHECK ((kind IN ('answer', 'withdraw')) = (question_id IS NOT NULL))
);
CREATE INDEX notes_recipient ON boards.notes(needs, task_id) WHERE needs IS NOT NULL;
CREATE UNIQUE INDEX notes_one_resolution ON boards.notes(question_id) WHERE question_id IS NOT NULL;

CREATE TABLE boards.links (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_board bigint REFERENCES boards.boards(id),
    source_task bigint REFERENCES boards.tasks(id),
    target_board bigint REFERENCES boards.boards(id),
    target_task bigint REFERENCES boards.tasks(id),
    target_file jsonb,
    file_key text,
    target_url text,
    label text NOT NULL DEFAULT '',
    CHECK (num_nonnulls(source_board, source_task) = 1),
    CHECK (num_nonnulls(target_board, target_task, target_file, target_url) = 1),
    CHECK ((target_file IS NOT NULL) = (file_key IS NOT NULL)),
    CHECK (source_board <> target_board AND source_task <> target_task),
    UNIQUE NULLS NOT DISTINCT (source_board, source_task, target_board, target_task, file_key, target_url)
);
CREATE INDEX links_from_board ON boards.links (source_board, id) WHERE source_board IS NOT NULL;
CREATE INDEX links_from_task ON boards.links (source_task, id) WHERE source_task IS NOT NULL;
CREATE INDEX links_to_board ON boards.links (target_board, id) WHERE target_board IS NOT NULL;
CREATE INDEX links_to_task ON boards.links (target_task, id) WHERE target_task IS NOT NULL;

-- Keep only a scoped request fingerprint and the IDs/versions needed to replay
-- an acknowledged operation. The receipt and mutation commit together.
CREATE TABLE boards.receipts (
    client text NOT NULL,
    request_id text NOT NULL,
    fingerprint text NOT NULL,
    result jsonb,
    PRIMARY KEY (client, request_id)
);

ALTER TABLE security.workspace_client_invitations
    ADD COLUMN tasks boolean NOT NULL DEFAULT false;

-- Migration is intentionally forward-only. Older binaries ignore the tables.
-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Shared boards are forward-only; down migration refused'; END $$;
-- +goose StatementEnd

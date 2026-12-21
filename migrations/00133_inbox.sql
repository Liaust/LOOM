-- +goose Up
CREATE TABLE loom_inbox_messages (
    id uuid PRIMARY KEY,
    principal text NOT NULL,
    box_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    fingerprint text NOT NULL,
    content text NOT NULL,
    attachments jsonb NOT NULL,
    results jsonb NOT NULL DEFAULT '[]',
    filing_receipts jsonb NOT NULL DEFAULT '{}',
    filed boolean NOT NULL DEFAULT false
);

CREATE INDEX loom_inbox_box_timeline ON loom_inbox_messages (box_id, created_at DESC, id DESC);

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    RAISE EXCEPTION 'Retain the Inbox timeline when rolling back application code';
END
$$;
-- +goose StatementEnd

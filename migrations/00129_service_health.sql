-- +goose Up
SET LOCAL lock_timeout = '5s';

-- Service-owned Health is a bounded read model. Original receipts stay with the owner.
CREATE TABLE service_health_current (
    node TEXT NOT NULL,
    box_id TEXT NOT NULL,
    service TEXT NOT NULL,
    check_key TEXT NOT NULL,
    item JSONB NOT NULL,
    PRIMARY KEY (node, box_id, service, check_key)
);

CREATE TABLE service_health_transitions (
    node TEXT NOT NULL,
    box_id TEXT NOT NULL,
    service TEXT NOT NULL,
    check_key TEXT NOT NULL,
    sequence BIGINT GENERATED ALWAYS AS IDENTITY,
    item JSONB NOT NULL,
    PRIMARY KEY (node, box_id, service, check_key, sequence),
    FOREIGN KEY (node, box_id, service, check_key)
        REFERENCES service_health_current (node, box_id, service, check_key)
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'service health history is forward-only; down migration refused'; END $$;
-- +goose StatementEnd

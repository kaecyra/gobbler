-- +goose Up
-- The OpenRouter price sync is a task of the maintenance runner (ADR-00061),
-- and its last success and last failure are read from maintenance_runs, so
-- llm_price_sync (00043) has no reader and no writer left. Its status is not
-- carried over: the page shows no sync until the task's first run.
DROP TABLE llm_price_sync;

-- +goose Down
-- llm_price_sync as 00043 created it, empty.
CREATE TABLE llm_price_sync (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    last_success_at TEXT,
    last_failure_at TEXT,
    last_error      TEXT
);

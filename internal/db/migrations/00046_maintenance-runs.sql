-- +goose Up
-- Maintenance runs (ADR-00061): one row per run of a task of the in-app
-- maintenance runner, per deployment and not per household. The
-- internal/maintenance package owns the SQL.
--
-- run_id is the identifier the start and end log lines carry, so a row can be
-- found from the log. A row is written when the run ends, so every row has an
-- outcome: ok, or failed with the error. counts is a JSON object of named
-- counts the task reported, {} for none. Timestamps are RFC 3339 UTC text,
-- fixed width, so text comparison orders them. The runner deletes rows older
-- than 90 days after each run.
CREATE TABLE maintenance_runs (
    id          INTEGER PRIMARY KEY,
    run_id      TEXT NOT NULL UNIQUE CHECK (run_id <> ''),
    task        TEXT NOT NULL CHECK (task <> ''),
    started_at  TEXT NOT NULL,
    finished_at TEXT NOT NULL,
    outcome     TEXT NOT NULL CHECK (outcome IN ('ok', 'failed')),
    summary     TEXT NOT NULL,
    counts      TEXT NOT NULL CHECK (json_valid(counts) AND json_type(counts) = 'object'),
    error       TEXT NOT NULL,
    CHECK ((outcome = 'failed') = (error <> ''))
);

CREATE INDEX maintenance_runs_task ON maintenance_runs (task, started_at);
CREATE INDEX maintenance_runs_started ON maintenance_runs (started_at);

-- +goose Down
DROP TABLE maintenance_runs;

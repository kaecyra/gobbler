-- Maintenance runs (ADR-00061). Per deployment: no household column.

-- name: InsertRun :exec
INSERT INTO maintenance_runs (run_id, task, started_at, finished_at, outcome, summary, counts, error)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: PruneRuns :execrows
DELETE FROM maintenance_runs WHERE started_at < ?;

-- name: RecentRuns :many
SELECT run_id, task, started_at, finished_at, outcome, summary, counts, error
FROM maintenance_runs WHERE task = ?
ORDER BY started_at DESC, id DESC
LIMIT ?;

-- name: LastSuccess :one
SELECT run_id, task, started_at, finished_at, outcome, summary, counts, error
FROM maintenance_runs WHERE task = ? AND outcome = 'ok'
ORDER BY started_at DESC, id DESC
LIMIT 1;

-- name: LastFailure :one
SELECT run_id, task, started_at, finished_at, outcome, summary, counts, error
FROM maintenance_runs WHERE task = ? AND outcome = 'failed'
ORDER BY started_at DESC, id DESC
LIMIT 1;

-- ListForOperator is the operator's household list (ADR-00062): every
-- household's metadata, never its content. It is the only query that reads
-- households.operator_note; no member-facing query selects it. The
-- founder is the earliest-joined member still in the household, the lower
-- member id breaking a tie, and is NULL only for a household with no member.
-- LLM cost follows ADR-00058: an unpriced call (cost_micros NULL) is counted
-- apart, never as free, and every call is counted, so a cost whose calls were
-- all unpriced can be told from one that was priced at nothing. since is the
-- start of the recent window, in the llm_calls time format. id NULL lists
-- every household; an id lists that one alone, so one household's page reads
-- one row through the same SELECT.
-- name: ListForOperator :many
SELECT h.id, h.name, h.created_at, h.suspended_at, h.operator_note,
       f.email AS founder_email,
       p.display_name AS founder_display_name,
       (SELECT count(*) FROM household_members m WHERE m.household_id = h.id) AS members,
       (SELECT count(*) FROM recipes r WHERE r.household_id = h.id) AS recipes,
       CAST(COALESCE((SELECT max(m.last_seen_at) FROM household_members m WHERE m.household_id = h.id), '') AS TEXT) AS last_seen_at,
       CAST(COALESCE((SELECT SUM(c.cost_micros) FROM llm_calls c
                      WHERE c.household_id = h.id AND c.called_at >= sqlc.arg(since)), 0) AS INTEGER) AS recent_cost_micros,
       (SELECT count(*) FROM llm_calls c
        WHERE c.household_id = h.id AND c.called_at >= sqlc.arg(since) AND c.cost_micros IS NULL) AS recent_unpriced,
       (SELECT count(*) FROM llm_calls c
        WHERE c.household_id = h.id AND c.called_at >= sqlc.arg(since)) AS recent_calls,
       CAST(COALESCE((SELECT SUM(c.cost_micros) FROM llm_calls c WHERE c.household_id = h.id), 0) AS INTEGER) AS lifetime_cost_micros,
       (SELECT count(*) FROM llm_calls c WHERE c.household_id = h.id AND c.cost_micros IS NULL) AS lifetime_unpriced,
       (SELECT count(*) FROM llm_calls c WHERE c.household_id = h.id) AS lifetime_calls
FROM households h
LEFT JOIN household_members f ON f.id = (
    SELECT x.id FROM household_members x WHERE x.household_id = h.id ORDER BY x.joined_at, x.id LIMIT 1)
LEFT JOIN profiles p ON p.email = f.email
WHERE h.id = sqlc.narg(id) OR sqlc.narg(id) IS NULL
ORDER BY h.id;

-- name: RenameHousehold :execrows
UPDATE households SET name = sqlc.arg(name) WHERE id = sqlc.arg(id);

-- SuspendHousehold keeps the time of a suspension already in force, so
-- suspending twice does not move it.
-- name: SuspendHousehold :execrows
UPDATE households SET suspended_at = COALESCE(suspended_at, sqlc.arg(at)) WHERE id = sqlc.arg(id);

-- name: UnsuspendHousehold :execrows
UPDATE households SET suspended_at = NULL WHERE id = ?;

-- name: SetOperatorNote :execrows
UPDATE households SET operator_note = sqlc.arg(note) WHERE id = sqlc.arg(id);

-- name: GetSuspendedAt :one
SELECT suspended_at FROM households WHERE id = ?;

-- RecordMemberSeen sets the member's last_seen_at unless it was set after
-- stale, so however many processes or restarts the throttle in front of it
-- has, a member is written at most once per interval.
-- name: RecordMemberSeen :execrows
UPDATE household_members SET last_seen_at = sqlc.arg(at)
WHERE email = sqlc.arg(email) AND (last_seen_at IS NULL OR last_seen_at <= sqlc.arg(stale));

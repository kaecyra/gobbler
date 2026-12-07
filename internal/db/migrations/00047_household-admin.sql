-- +goose Up
-- The operator's household list (ADR-00062). The household store owns these
-- columns; timestamps are in its fixed-width UTC form, as joined_at is.
--
-- last_seen_at is when the member last made a request, written by the
-- membership middleware at most once an hour per member. NULL means not seen
-- since this column was added.
ALTER TABLE household_members ADD COLUMN last_seen_at TEXT;

-- suspended_at is set while the operator has suspended the household, and
-- NULL otherwise. Suspension deletes nothing.
ALTER TABLE households ADD COLUMN suspended_at TEXT;

-- operator_note is free text only an operator writes. It is never shown to
-- members, never returned over MCP or the API and never logged, so no
-- member-facing query selects it.
ALTER TABLE households ADD COLUMN operator_note TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE households DROP COLUMN operator_note;
ALTER TABLE households DROP COLUMN suspended_at;
ALTER TABLE household_members DROP COLUMN last_seen_at;

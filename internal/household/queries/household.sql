-- name: InsertHousehold :one
INSERT INTO households (name, created_at) VALUES (?, ?) RETURNING id;

-- name: GetHouseholdByMemberEmail :one
SELECT h.id, h.name, h.created_at
FROM households h
JOIN household_members m ON m.household_id = h.id
WHERE m.email = ?;

-- name: InsertMember :exec
INSERT INTO household_members (household_id, email, joined_at) VALUES (?, ?, ?);

-- name: GetHouseholdByID :one
SELECT id, name, created_at FROM households WHERE id = ?;

-- name: ListMemberEmails :many
SELECT email FROM household_members WHERE household_id = ? ORDER BY id;

-- name: InsertInvitation :one
INSERT INTO invitations (code, kind, email, household_id, issued_by, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING code;

-- name: GetInvitation :one
SELECT code, kind, email, household_id, issued_by, created_at, expires_at, accepted_at, revoked_at
FROM invitations WHERE code = ?;

-- ClaimInvitation marks an invitation accepted only while it is addressed to
-- email, unused, unrevoked and unexpired, and its household (for a join
-- invitation) is not suspended (ADR-00062), so single use holds under
-- concurrent accepts and a suspension that commits first always wins. It runs
-- first in the accepting transaction so a failed claim ends the accept before
-- anything else is read or written.
-- name: ClaimInvitation :one
UPDATE invitations SET accepted_at = sqlc.arg(now)
WHERE code = sqlc.arg(code) AND email = sqlc.arg(email)
  AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > sqlc.arg(now)
  AND NOT EXISTS (
    SELECT 1 FROM households h
    WHERE h.id = invitations.household_id AND h.suspended_at IS NOT NULL
  )
RETURNING kind, household_id;

-- RevokeInvitation withdraws an invitation its issuer has not yet seen
-- accepted.
-- name: RevokeInvitation :execrows
UPDATE invitations SET revoked_at = sqlc.arg(now)
WHERE code = sqlc.arg(code) AND issued_by = sqlc.arg(issued_by)
  AND accepted_at IS NULL AND revoked_at IS NULL;

-- name: GetHouseStyle :one
SELECT house_style FROM households WHERE id = ?;

-- name: SetHouseStyle :execrows
UPDATE households SET house_style = sqlc.arg(house_style) WHERE id = sqlc.arg(id);

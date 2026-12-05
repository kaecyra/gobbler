-- Share links (ADR-00060): a link anyone can open for 30 days, with its own
-- token, maker, expiry and revocation. Expiry is judged by the caller against
-- its clock, because the stored times are RFC 3339 text of varying width.

-- name: InsertShareLink :one
INSERT INTO share_links (household_id, recipe_id, token, created_by, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING id;

-- ListShareLinks reads the links of one recipe of the household that have not
-- been revoked, oldest first. Expired ones are included; the caller drops them.
-- name: ListShareLinks :many
SELECT id, recipe_id, token, created_by, created_at, expires_at
FROM share_links
WHERE household_id = sqlc.arg(household_id) AND recipe_id = sqlc.arg(recipe_id) AND revoked_at IS NULL
ORDER BY id;

-- GetShareLink reads one link of the household, whatever its state.
-- name: GetShareLink :one
SELECT id, recipe_id, token, created_by, created_at, expires_at, revoked_at
FROM share_links
WHERE id = sqlc.arg(id) AND household_id = sqlc.arg(household_id);

-- RevokeShareLink marks a link of the household revoked. Revoking is the claim
-- that happens once: a link already revoked affects no row.
-- name: RevokeShareLink :execrows
UPDATE share_links SET revoked_at = sqlc.arg(revoked_at)
WHERE id = sqlc.arg(id) AND household_id = sqlc.arg(household_id) AND revoked_at IS NULL;

-- ResolveShareLink finds the link a token names, in no household's scope: the
-- token is the whole credential of a public page.
-- name: ResolveShareLink :one
SELECT id, household_id, recipe_id, created_by, created_at, expires_at, revoked_at
FROM share_links
WHERE token = ?;

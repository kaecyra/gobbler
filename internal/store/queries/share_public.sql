-- The public shared page (ADR-00060) and adding from a link: what names the
-- sharer on it. Both are read by household id, which the caller took from a
-- live share token.

-- SharedOrigin reads the name of the household that made a link and the display
-- name of the person who made it, empty when they have set none or have no
-- profile (ADR-00032).
-- name: SharedOrigin :one
SELECT h.name AS household_name, COALESCE(p.display_name, '') AS display_name
FROM households h
LEFT JOIN profiles p ON p.email = sqlc.arg(email)
WHERE h.id = sqlc.arg(household_id);

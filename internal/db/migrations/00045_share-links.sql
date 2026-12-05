-- +goose Up
-- Share links (ADR-00060): a link anyone can open for 30 days. The
-- internal/store package owns the SQL.
--
-- A link belongs to a recipe and its household and is removed with either.
-- token is the only secret in the address: 22 base62 characters, unique across
-- every link and compared exactly. expires_at is fixed when the link is made
-- and never moves; revoked_at is set when a member revokes it. A revoked or
-- expired row stays, so a token is never issued twice and the history of what
-- was shared is kept. Timestamps are RFC 3339 UTC text. created_by is the
-- verified email of the member who made the link, kept as text so it survives
-- that member leaving.
CREATE TABLE share_links (
    id           INTEGER PRIMARY KEY,
    household_id INTEGER NOT NULL REFERENCES households (id) ON DELETE CASCADE,
    recipe_id    INTEGER NOT NULL REFERENCES recipes (id) ON DELETE CASCADE,
    token        TEXT NOT NULL UNIQUE CHECK (length(token) = 22),
    created_by   TEXT NOT NULL CHECK (created_by <> ''),
    created_at   TEXT NOT NULL,
    expires_at   TEXT NOT NULL,
    revoked_at   TEXT
);

CREATE INDEX share_links_recipe ON share_links (recipe_id);
CREATE INDEX share_links_household ON share_links (household_id);

-- +goose Down
DROP TABLE share_links;

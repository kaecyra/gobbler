-- +goose Up
-- A new ingredient completes itself (ADR-00064).
--
-- ingredient_completions holds one row per overlay ingredient that is not
-- finished: queued until the LLM has judged it, then, if it was not sure,
-- waiting for the operator. guess is the LLM's answer, the JSON of
-- catalog.Guess, NULL before there is one. attempts counts failed judgements.
-- restored marks one an undone merge brought back: no automatic step merges it
-- again.
CREATE TABLE ingredient_completions (
    ingredient_id INTEGER PRIMARY KEY REFERENCES ingredients (id) ON DELETE CASCADE,
    state         TEXT NOT NULL CHECK (state IN ('queued', 'waiting')),
    attempts      INTEGER NOT NULL DEFAULT 0,
    queued_at     TEXT NOT NULL,
    guess         TEXT,
    restored      INTEGER NOT NULL DEFAULT 0 CHECK (restored IN (0, 1))
);
CREATE INDEX ingredient_completions_state ON ingredient_completions (state);

-- ingredient_changes lists what completion settled by itself: an ingredient
-- added to the central catalog, or one merged into ingredient_id. A merge
-- keeps the household it came from and, in removed, the JSON of the ingredient
-- it removed, which undoing it restores.
CREATE TABLE ingredient_changes (
    id            INTEGER PRIMARY KEY,
    made_at       TEXT NOT NULL,
    kind          TEXT NOT NULL CHECK (kind IN ('added', 'merged')),
    ingredient_id INTEGER NOT NULL REFERENCES ingredients (id) ON DELETE CASCADE,
    household_id  INTEGER REFERENCES households (id) ON DELETE CASCADE,
    removed       TEXT,
    CHECK ((kind = 'merged') = (household_id IS NOT NULL AND removed IS NOT NULL))
);
CREATE INDEX ingredient_changes_ingredient_id ON ingredient_changes (ingredient_id);
CREATE INDEX ingredient_changes_household_id ON ingredient_changes (household_id);

-- The recipe lines a merge moved. Saving a recipe writes its lines anew, so a
-- line edited since drops out here and an undo leaves it alone.
CREATE TABLE ingredient_change_lines (
    change_id INTEGER NOT NULL REFERENCES ingredient_changes (id) ON DELETE CASCADE,
    line_id   INTEGER NOT NULL REFERENCES ingredient_lines (id) ON DELETE CASCADE,
    PRIMARY KEY (change_id, line_id)
);
CREATE INDEX ingredient_change_lines_line_id ON ingredient_change_lines (line_id);

-- Today's household ingredients. One suggested for central was asked about by a
-- person, so it waits for the operator. An unreviewed one with a real aisle or
-- an alias was edited by a person: it is marked reviewed, which from here on
-- means exactly that, and is not queued. The other unreviewed ones are queued.
-- Reviewed ones nobody suggested are left alone.
UPDATE ingredients SET reviewed = 1
WHERE household_id IS NOT NULL AND reviewed = 0
  AND (aisle <> 'uncategorised' OR id IN (SELECT a.ingredient_id FROM ingredient_aliases a));

INSERT INTO ingredient_completions (ingredient_id, state, queued_at)
SELECT id, CASE WHEN suggested_at IS NOT NULL THEN 'waiting' ELSE 'queued' END, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
FROM ingredients WHERE household_id IS NOT NULL AND (reviewed = 0 OR suggested_at IS NOT NULL);

-- Households no longer suggest ingredients. suggested_at is unused from here
-- on; removing the column would mean rebuilding ingredients and every table
-- that cascades from it.
UPDATE ingredients SET suggested_at = NULL WHERE suggested_at IS NOT NULL;

-- +goose Down
-- Which edited ingredients were still unreviewed is not kept.
UPDATE ingredients SET suggested_at = (SELECT queued_at FROM ingredient_completions c WHERE c.ingredient_id = ingredients.id)
WHERE household_id IS NOT NULL AND id IN (SELECT ingredient_id FROM ingredient_completions WHERE state = 'waiting');
DROP TABLE ingredient_change_lines;
DROP TABLE ingredient_changes;
DROP TABLE ingredient_completions;

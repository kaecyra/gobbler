-- +goose Up
-- Where a shared recipe came from (ADR-00060): who sent it, from which
-- household, and when. All three are text, not references, so the origin
-- survives the sender renaming, leaving or deleting their household. NULL on a
-- recipe that did not arrive by a share; a share writes the three together.
ALTER TABLE recipes ADD COLUMN shared_by_name TEXT;
ALTER TABLE recipes ADD COLUMN shared_by_household TEXT;
ALTER TABLE recipes ADD COLUMN shared_at TEXT;

-- Household shares used to record the origin as a note, "Shared by <household>
-- on <date>.", and the note held no sender name, so the household name stands
-- in for it. Only a note of exactly that form moves: the pattern is the whole
-- body, with a name and a YYYY-MM-DD date. A recipe takes the earliest such
-- note, and every matching note is deleted once its recipe has the columns.
UPDATE recipes SET
    shared_by_name = (SELECT substr(n.body, 11, length(n.body) - 25) FROM notes n
                      WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                        AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25
                      ORDER BY n.id LIMIT 1),
    shared_by_household = (SELECT substr(n.body, 11, length(n.body) - 25) FROM notes n
                      WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                        AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25
                      ORDER BY n.id LIMIT 1),
    shared_at = (SELECT n.created_at FROM notes n
                      WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                        AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25
                      ORDER BY n.id LIMIT 1)
WHERE EXISTS (SELECT 1 FROM notes n
              WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25);

DELETE FROM notes
WHERE body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(body) > 25
  AND EXISTS (SELECT 1 FROM recipes r WHERE r.id = notes.recipe_id AND r.household_id = notes.household_id
              AND r.shared_at IS NOT NULL);

-- +goose Down
-- The sender's own name has no place in the old form, so the note names the
-- household.
INSERT INTO notes (household_id, recipe_id, body, created_at, created_by)
SELECT household_id, id,
       'Shared by ' || shared_by_household || ' on ' || substr(shared_at, 1, 10) || '.',
       shared_at, created_by
FROM recipes WHERE shared_at IS NOT NULL AND shared_by_household <> '';

ALTER TABLE recipes DROP COLUMN shared_at;
ALTER TABLE recipes DROP COLUMN shared_by_household;
ALTER TABLE recipes DROP COLUMN shared_by_name;

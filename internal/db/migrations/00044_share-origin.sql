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
-- in for it. Only a note AcceptShare wrote moves. It wrote the note in the
-- accepting person's name (the recipe's created_by) with the date of the note's
-- own created_at, so a note typed by hand in the same words, with its own date
-- or another author, stays a note. A recipe takes its earliest such note, and
-- only that note is deleted.
UPDATE recipes SET
    shared_by_name = (SELECT substr(n.body, 11, length(n.body) - 25) FROM notes n
                      WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                        AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25
                        AND substr(n.body, -11, 10) = substr(n.created_at, 1, 10) AND n.created_by = recipes.created_by
                      ORDER BY n.id LIMIT 1),
    shared_by_household = (SELECT substr(n.body, 11, length(n.body) - 25) FROM notes n
                      WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                        AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25
                        AND substr(n.body, -11, 10) = substr(n.created_at, 1, 10) AND n.created_by = recipes.created_by
                      ORDER BY n.id LIMIT 1),
    shared_at = (SELECT n.created_at FROM notes n
                      WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                        AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25
                        AND substr(n.body, -11, 10) = substr(n.created_at, 1, 10) AND n.created_by = recipes.created_by
                      ORDER BY n.id LIMIT 1)
WHERE EXISTS (SELECT 1 FROM notes n
              WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                        AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25
                        AND substr(n.body, -11, 10) = substr(n.created_at, 1, 10) AND n.created_by = recipes.created_by);

DELETE FROM notes WHERE id IN (
    SELECT (SELECT n.id FROM notes n
            WHERE n.recipe_id = recipes.id AND n.household_id = recipes.household_id
                        AND n.body GLOB 'Shared by * on [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].' AND length(n.body) > 25
                        AND substr(n.body, -11, 10) = substr(n.created_at, 1, 10) AND n.created_by = recipes.created_by
            ORDER BY n.id LIMIT 1)
    FROM recipes WHERE shared_at IS NOT NULL);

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

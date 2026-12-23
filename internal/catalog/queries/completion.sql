-- The completion of new ingredients (ADR-00064): the queue, what waits for the
-- operator, and the record of what was settled without one.

-- name: QueueIngredient :exec
INSERT INTO ingredient_completions (ingredient_id, state, queued_at) VALUES (?, 'queued', ?);

-- name: ListQueuedIngredients :many
SELECT i.id, i.household_id, i.name, c.attempts
FROM ingredient_completions c JOIN ingredients i ON i.id = c.ingredient_id
WHERE c.state = 'queued' AND i.household_id IS NOT NULL
ORDER BY i.household_id, i.id;

-- name: GetCompletion :one
SELECT ingredient_id, state, attempts, queued_at, guess, restored FROM ingredient_completions WHERE ingredient_id = ?;

-- name: UnqueueIngredient :exec
DELETE FROM ingredient_completions WHERE ingredient_id = ? AND state = 'queued';

-- name: DeleteCompletion :exec
DELETE FROM ingredient_completions WHERE ingredient_id = ?;

-- name: SetIngredientWaiting :exec
UPDATE ingredient_completions SET state = 'waiting', guess = sqlc.arg(guess) WHERE ingredient_id = sqlc.arg(ingredient_id);

-- CountFailedCompletion counts one more failed judgement of a queued
-- ingredient, and hands it to the operator at the last one allowed.
-- name: CountFailedCompletion :exec
UPDATE ingredient_completions
SET attempts = attempts + 1, state = CASE WHEN attempts + 1 >= CAST(sqlc.arg(allowed) AS INTEGER) THEN 'waiting' ELSE state END
WHERE ingredient_id = sqlc.arg(ingredient_id) AND state = 'queued';

-- name: MarkIngredientRestored :exec
UPDATE ingredient_completions SET restored = 1 WHERE ingredient_id = ?;

-- name: MarkIngredientReviewed :exec
UPDATE ingredients SET reviewed = 1 WHERE id = ?;

-- ListWaitingIngredients is the operator's list, of every household's
-- ingredients and naming none. with_queued adds the ones still queued, for a
-- deployment with nothing to judge them; a suspended household's queue is only
-- held until it is unsuspended, so it is not added.
-- name: ListWaitingIngredients :many
SELECT sqlc.embed(ingredients), c.guess
FROM ingredient_completions c JOIN ingredients ON ingredients.id = c.ingredient_id
WHERE ingredients.household_id IS NOT NULL
  AND (c.state = 'waiting' OR (CAST(sqlc.arg(with_queued) AS INTEGER) = 1
       AND ingredients.household_id NOT IN (SELECT h.id FROM households h WHERE h.suspended_at IS NOT NULL)))
ORDER BY c.queued_at, ingredients.name;

-- name: CountWaitingIngredients :one
SELECT COUNT(*) FROM ingredient_completions c JOIN ingredients i ON i.id = c.ingredient_id
WHERE i.household_id IS NOT NULL
  AND (c.state = 'waiting' OR (CAST(sqlc.arg(with_queued) AS INTEGER) = 1
       AND i.household_id NOT IN (SELECT h.id FROM households h WHERE h.suspended_at IS NOT NULL)));

-- name: SetIngredientFacts :exec
UPDATE ingredients SET aisle = ?, density_g_per_ml = ?, usda_fdc_id = ? WHERE id = ?;

-- name: CountCentralWithFood :one
SELECT COUNT(*) FROM ingredients WHERE household_id IS NULL AND usda_fdc_id = ?;

-- name: CountHouseholdWithFood :one
SELECT COUNT(*) FROM ingredients WHERE household_id = sqlc.arg(household_id) AND usda_fdc_id = sqlc.arg(usda_fdc_id) AND id <> sqlc.arg(id);

-- name: AddIngredientChange :one
INSERT INTO ingredient_changes (made_at, kind, ingredient_id, household_id, removed) VALUES (?, ?, ?, ?, ?) RETURNING id;

-- name: ListIngredientChanges :many
SELECT ch.id, ch.made_at, ch.kind, ch.removed, sqlc.embed(ingredients)
FROM ingredient_changes ch JOIN ingredients ON ingredients.id = ch.ingredient_id
ORDER BY ch.id DESC LIMIT ?;

-- name: GetIngredientChange :one
SELECT id, made_at, kind, ingredient_id, household_id, removed FROM ingredient_changes WHERE id = ?;

-- name: DeleteIngredientChange :exec
DELETE FROM ingredient_changes WHERE id = ?;

-- name: DropHouseholdAlias :exec
DELETE FROM ingredient_aliases WHERE household_id = ? AND ingredient_id = ? AND alias = ?;

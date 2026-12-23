# ADR-00064: A new ingredient completes itself, and only one the LLM is unsure of reaches a person

**Status:** Accepted

**Date:** 2026-12-23

## Context

An ingredient the catalog lacks is created whenever a recipe is imported, edited
or received from another household. It is created with the placeholder aisle
`uncategorised`, no density and no FoodData Central (FDC) link, in the
household's overlay ([ADR-00018](00018-households-as-tenants.md)). Finishing it
takes a person several steps: the household's catalog lists it as needing review,
someone sets its aisle, someone flags it for the central catalog, and the
operator promotes it. Nothing tells the household or the operator that anything
is waiting. The owner, who is both, did not know the list existed.

The `catalog-densities` task ([ADR-00061](00061-maintenance-tasks.md)) fills a
density only for an ingredient with a curated FDC id or a name equal to a whole
FDC description, which an ingested name rarely is. On 2026-12-07, 86 of 203
ingredients had a density.

Three judgements would finish an ingredient: its aisle, the FDC food it is, and
whether it is an existing ingredient under another name. They were measured with
a small model (Claude Haiku) that could not see the answers:

| Judgement | Test | Result |
|---|---|---|
| Aisle | the 190 seed ingredients, against their curated aisles | 183 agree; the other 7 are defensible, such as peanut butter under snacks & nuts |
| FDC food | 85 seed ingredients with a curated FDC id and 25 without, each with 40 candidate foods | no sure answer gave a wrong density; 2 sure answers said "none" where a food exists |
| Same ingredient | 25 new names against the 190 | all 4 sure "same" answers right; "roma tomato", "tamari" and "san marzano tomatoes" were marked unsure |

The 40 candidates came from a deterministic word-overlap shortlist over the
2,307 foods of the shipped extract. On the ingredient's name alone it held the
curated food for 83 of the 85.

Options considered:

- **Improve the review lists and keep a person on every ingredient.** Rejected
  by the owner: new ingredients are common, and a person confirming what is
  already right is work with no result.
- **Rules only, by words shared with the seed.** Deterministic and free, but it
  files "peanut butter" with dairy and cannot tell "almond flour" from flour.
  Rejected.
- **A daily task, as densities are filled now.** A new ingredient would sit
  under `uncategorised` on that day's shopping list. Kept only as the retry.
- **The LLM settles what it is sure of, and a person gets the rest.** Chosen.

## Decision

### Completion

Creating an overlay ingredient that is not reviewed queues it for completion,
whichever path created it. The recipe is saved and usable without waiting.
Completion runs as a task of the maintenance runner, started when an ingredient
is queued and every hour for any left over, such as after a failed call.

One call to the text provider ([ADR-00056](00056-llm-provider-per-task.md))
carries a household's queued ingredients. It is recorded against that household
and refused for a suspended one, as every LLM call is. For each ingredient the
answer gives:

- an aisle, from the aisles the central catalog uses, or none;
- an FDC food, from the ingredient's shortlist, or none;
- the central ingredient it is the same as, or none;
- whether it is a plain grocery item, as opposed to a personal or brand-like
  name, or not a food;
- for each of these, whether the model is sure.

An answer outside the lists it was given is an error for that ingredient, not a
low-confidence result. **The LLM supplies no number.** The density is always the
extract's own for the chosen food.

### What happens to it

| Outcome | Result |
|---|---|
| Sure it is the same as a central ingredient | Merged into it |
| Sure it is new and a plain grocery item, sure of its aisle, and sure of its food or that there is none | Added to the central catalog |
| Anything else | Waits for the operator, filled in with the best guesses |

An ingredient whose completion has failed three times waits for the operator
with nothing filled in. With no text provider set, ingredients stay queued and
the operator sees them as waiting.

Completion never touches a value a person set, and an ingredient a person edited
while it was queued is left as they made it.

### Undo

An automatic merge records the ingredient it removed and the recipe lines it
moved. Undo restores that ingredient to its household and moves back the lines
that still point at the surviving one. It then waits for the operator and is not
merged automatically again. A recipe saved since the merge, and past revisions,
keep the surviving ingredient. A recipe line's original wording is never changed
by a merge or an undo.

### Where people see it

- **The operator** has one page, New ingredients: the waiting ones, each with
  its question and the guesses filled in, then what was added or merged
  automatically, with Edit and Undo. The menu's Operator entry shows the number
  waiting on every page.
- **A household** has nothing to review. Its catalog lists ingredients with
  their aisle and use. The review list, Mark reviewed, the household's merge,
  and suggesting an ingredient for the central catalog are removed.

The approved mockup is `docs/ui/ingredients-mockup.html`.

## Consequences

This amends [ADR-00018](00018-households-as-tenants.md): an overlay ingredient
is promoted without the operator when completion is sure, households no longer
suggest or merge, and the operator may merge a waiting overlay ingredient into a
central one. A name can therefore become visible to every household before a
person has seen it. The plain-grocery-item judgement is the guard, and it is
the model's.

It amends [ADR-00008](00008-ingredient-catalog.md): the catalog page no longer
lists unreviewed ingredients for cleanup. It amends ADR-00061: an FDC food may
be chosen by the LLM from the shortlist, which that ADR's rejection of looser
automatic matching did not consider, because there nobody would have seen a
wrong match.

It makes one exception to the boundary that LLM output never changes a recipe
without the review screen ([ADR-00006](00006-rule-first-ingestion.md)): a sure
merge changes which ingredient a line points at, and nothing else.

Ingestion stays deterministic. Completion runs after the recipe is saved and
changes no draft.

**Obligations:**

1. Tests show an unreviewed ingredient created by import, by the editor and by
   accepting a shared recipe is queued, and that saving the recipe does not wait
   for or fail with the LLM call.
2. A migration queues the overlay ingredients that are unreviewed today.
3. A test shows an ingredient's density equals the extract's for the chosen
   food, and that an answer naming a food, aisle or ingredient outside its list
   changes nothing.
4. Tests cover each row of the outcome table, three failures, no provider, a
   suspended household, and an ingredient edited while queued.
5. A test merges and undoes, and shows the moved lines return, a line edited
   since does not, and the ingredient is not merged automatically again.
6. The shortlist is a pure function, and a test pins that it holds the curated
   food for at least 83 of the seed's 85 linked ingredients.
7. An e2e test shows the count on the operator's menu, a decision made on the
   New ingredients page, and a household catalog with no review controls.
8. The household routes for reviewed, suggest, unsuggest and merge are removed.
9. `AGENTS.md`'s LLM boundary names the exception and links here. ADR-00006,
   ADR-00008, ADR-00018 and ADR-00061 each carry an amendment note pointing
   here, and `README.md`'s index marks them.
10. `docs/operations.md` lists the task, and `docs/ui/design.md` describes the
    New ingredients page and the count.

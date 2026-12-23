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

An FDC id belongs to one ingredient in the central catalog and one in each
household. When the chosen food's id is already taken there, the new ingredient
takes the food's density and no id, and the id stays where it is. Smoked paprika
gets the density of "Spices, paprika", which the seed links to paprika. This
holds for an automatic add and for the operator's decisions.

### What happens to it

| Outcome | Result |
|---|---|
| Sure it is the same as a central ingredient | Merged into it |
| Sure it is new and a plain grocery item, sure of its aisle, and sure of its food or that there is none | Added to the central catalog |
| Anything else | Waits for the operator, with the best guesses on the operator's page |

While an ingredient waits, its household's lists use the guessed aisle. The
guessed food and its density are only on the operator's page: completion puts
neither on the ingredient until the operator adds it or keeps it private, so
Weight never shows grams from a food nobody was sure of
([ADR-00005](00005-quantities-and-units.md), Conversion).

An ingredient whose completion has failed three times waits for the operator
with nothing filled in. With no text provider set, ingredients stay queued and
the operator sees them as waiting. A call refused because the household is
suspended is not a failure: its ingredients stay queued, do not reach the
operator, and complete once it is unsuspended.

Completion never touches a value a person set, and an ingredient a person edited
while it was queued is left as they made it.

An automatic add merges other households' duplicates as a promotion does
(ADR-00018, Promotion), but only those no person has reviewed or edited. Any
other duplicate stays in its household's overlay, where matching finds it before
the central entry. When the operator adds a waiting ingredient, every duplicate
is merged and the operator sees the count first, as today.

### What the operator decides

A waiting ingredient ends its wait in one of three ways:

- **Add to catalog** promotes it with the aisle and food on the page.
- **Same as** an existing central ingredient merges it into that one.
- **Keep private** leaves it in its household's overlay with the aisle and food
  on the page. It keeps working in that household's recipes and lists, no other
  household sees its name, and it is never queued or counted again. This is the
  answer for a personal name or something that is not a food.

Where the question is whether it is the same as a named ingredient, **Keep it
separate** rejects that match. The ingredient then waits with its guessed aisle
and food on the page and the three choices above.

### Ingredients that exist when this ships

- Unreviewed, with the placeholder aisle and no alias: queued.
- Unreviewed, with an aisle or an alias a person gave it: treated as edited, so
  it is not queued and stays as it is in its household.
- Already suggested for the central catalog, reviewed or not: waits for the
  operator, because a person asked for that decision.
- Reviewed and not suggested: left alone.

### Undo

An automatic merge into a central ingredient records the ingredient it removed
with its aliases, the recipe lines it moved, and the aliases it gave the
surviving one. Undo restores that ingredient to its household with its name and
aliases, takes the recorded aliases off the surviving one, and moves back the
lines that still point at it. The restored ingredient then waits for the
operator and is not merged automatically again.

Everything else that points at the surviving ingredient stays with it: recipes
saved since the merge, past revisions, pending proposals, shopping items and
their checks, and the pantry. A pantry row or check dropped because the
surviving ingredient already had one is not brought back. A recipe line's
original wording is never changed by a merge or an undo.

An automatic add cannot be undone, and neither can the duplicates it merged. The
operator corrects the central entry with Edit.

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

It also widens what ADR-00018 (Invitations) and
[ADR-00062](00062-operator-household-list.md) let the operator see. The New
ingredients page shows ingredients no household suggested, with their recipe
counts, and the unsure ones are the likeliest to be personal names. It does not
say which household an ingredient belongs to, and shows no recipe.

ADR-00018 merged duplicates automatically because the operator reviewed every
promotion first. An automatic add has no such review, so it merges only
duplicates that hold nothing a person entered.

It amends [ADR-00008](00008-ingredient-catalog.md): the catalog page no longer
lists unreviewed ingredients for cleanup. It amends ADR-00061: an FDC food may
be chosen by the LLM from the shortlist. That ADR rejected looser automatic
matching because it can attach a wrong density without anyone seeing it. Here no
sure answer gave a wrong density in the test above, and every automatic add is
listed for the operator with its density and Edit.

It makes one exception to the boundary that LLM output never changes a recipe
without the review screen ([ADR-00006](00006-rule-first-ingestion.md)): a sure
merge changes which ingredient a saved recipe's lines, its past revisions and
its pending proposals point at, and nothing else in them. Outside recipes, it
moves the household's shopping items, checks and pantry row to the surviving
ingredient.

Ingestion stays deterministic. Completion runs after the recipe is saved, and
the only change it makes to a waiting draft is the ingredient a merge moves.

**Obligations:**

1. Tests show an unreviewed ingredient created by import, by the editor and by
   accepting a shared recipe is queued, and that saving the recipe does not wait
   for or fail with the LLM call.
2. A migration treats the overlay ingredients that exist today as the Decision's
   list says, and a test covers each of its four cases.
3. A test shows an ingredient's density equals the extract's for the chosen
   food, and that an answer naming a food, aisle or ingredient outside its list
   changes nothing. It also shows that a food whose id is taken gives its
   density and no id, for an automatic add, Add to catalog and Keep private.
4. Tests cover each row of the outcome table, three failures, no provider, and
   an ingredient edited while queued. The one for a waiting ingredient shows its
   household gets the guessed aisle, no food and no density, and that Weight
   does not convert it. A test shows a suspended household's ingredients stay
   queued with no failure counted, and complete after it is unsuspended.
5. A test merges and undoes, and shows the moved lines return, a line edited
   since does not, and the ingredient is not merged automatically again. It also
   shows the restored name and aliases match the restored ingredient and no
   longer the surviving one, and that the pantry row, shopping items, checks and
   pending proposals stay with the surviving one.
6. The shortlist is a pure function, and a test pins that it holds the curated
   food for at least 83 of the seed's 85 linked ingredients.
7. An e2e test shows the count on the operator's menu, a decision made on the
   New ingredients page, and a household catalog with no review controls.
8. The household routes for reviewed, suggest, unsuggest and merge are removed.
9. `AGENTS.md`'s LLM boundary names the exception and links here. ADR-00006,
   ADR-00008, ADR-00018 (at Catalog, Promotion and the operator paragraph),
   ADR-00061 and ADR-00062 each carry an amendment note pointing here, and
   `README.md`'s index marks them.
10. `docs/operations.md` lists the task, and `docs/ui/design.md` describes the
    New ingredients page and the count.
11. A test shows an automatic add merges another household's unreviewed duplicate
    and leaves a reviewed or edited one unchanged, with its density, in that
    household's overlay.
12. A test shows the New ingredients page names no household and no recipe.
13. Tests cover the operator's three decisions and Keep it separate. The one for
    Keep private shows the ingredient still resolves in its household, is
    invisible to another, and is neither counted nor queued again.

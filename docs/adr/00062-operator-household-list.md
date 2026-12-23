# ADR-00062: The operator sees every household, and can rename, suspend and delete one

**Status:** Amended by [ADR-00064](00064-new-ingredients-complete-themselves.md)

**Date:** 2026-12-06

## Context

ADR-00018 (Operator) limits the operator's pages to invitations, the central
catalog and deployment settings, and rules that none of them shows a
household's data. It rejected keeping a memberless household partly because the
operator page would then have to list households.

Two later decisions changed the ground under that rule. ADR-00058 already shows
the operator LLM cost broken down by household. ADR-00060 lets anyone signed in
start a household from a shared recipe while the operator's sign-up setting is
on, with no invitation, so households can now exist that the operator never
issued and cannot see. The operator pays for every household's disk, backups
and LLM calls, and today has no way to find one, contact its people, or stop it.

Options considered for what the list shows:

- **Counts only:** name, created date, member count, recipe count. Not enough
  to reach anyone or to judge cost. Rejected.
- **Full access**, letting the operator open a household's recipes and lists.
  Drops ADR-00018's privacy line entirely, for no need the owner named.
  Rejected.
- **Metadata about the household, never its content.** Chosen.

Options considered for who the household's contact is, since ADR-00018 gives
members no roles:

- **An owner role.** Reverses "all members equal" and needs a rule for an owner
  who leaves. Rejected.
- **Every member.** Shown in the member count; the row needs one contact.
  Rejected as the row's column.
- **The founder:** the earliest-joined member still in the household. Chosen.
  It needs no new role or column, and when the founder leaves the next-earliest
  member takes the column.

Options considered for suspension:

- **Block only LLM use.** Answers runaway cost, but not abuse. Rejected.
- **Block the members, keep the data.** Chosen.

## Decision

### The list

An operator page lists every household with:

- its name and created date;
- its founder's display name and email;
- its member count and recipe count;
- its LLM cost over the last 30 days and over its lifetime, from `llm_calls`
  (ADR-00058), which holds every call the household has not lost with a
  deletion;
- its last activity: the most recent `last_seen_at` of its members;
- whether it is suspended;
- the operator's note.

The page shows nothing a household wrote except its name: no recipe names,
notes, lists, house style or share links.

`household_members` gains `last_seen_at`. The membership middleware sets it on
a request from that member, at most once an hour per member, so a busy session
does not write on every request.

`households` gains `operator_note`, free text written only by an operator. It is
never shown to members, never returned over MCP or the API, and never logged.

### Actions

- **Rename** sets the household's name, under the same rules as a member's
  rename.
- **Suspend** sets `households.suspended_at`. **Unsuspend** clears it.
- **Delete** runs the same deletion a member's "delete household" runs, after
  the operator types the household's name to confirm.

Every action logs the operator's email, the household's id and the action.

### Suspension

While `suspended_at` is set:

- A member who signs in reaches a page saying the household is suspended, their
  profile, and sign-out. Every household page answers with the suspended page.
- MCP and API requests from the household's members and keys are refused with
  403, before any handler runs.
- No LLM call runs for the household.
- The household's share links answer 404, as an unknown token does (ADR-00060),
  and its pending invitations cannot be accepted.
- Nothing is deleted. Unsuspending restores every path above with no other
  step.

An operator who is also a member of a suspended household keeps the operator
pages, which do not depend on household membership (ADR-00018).

## Consequences

This amends ADR-00018 (Operator): the operator's pages also list households with
the metadata above and rename, suspend and delete them. They still show no
household content. It amends ADR-00060: a suspended household's links resolve to
404.

> Amended by [ADR-00064](00064-new-ingredients-complete-themselves.md): the operator's
> New ingredients page shows household ingredients the LLM is unsure of, without
> naming the household.

**Obligations:**

1. A migration adds `household_members.last_seen_at`, `households.suspended_at`
   and `households.operator_note`.
2. A test shows the membership middleware writes `last_seen_at` at most once an
   hour for one member across many requests.
3. A test shows the household list renders the founder as the earliest-joined
   remaining member, and that after the founder leaves it shows the next one.
4. A test renders the list over a household with recipes, notes and a house
   style and finds none of their text on the page.
5. Tests show that for a suspended household: a member's household page answers
   with the suspended page, an MCP request with the member's token answers 403,
   a share link answers 404, an invitation cannot be accepted, and an LLM
   ingest is refused before the provider is called. After unsuspending, each of
   these works again.
6. A test shows `operator_note` is absent from every member-facing page and
   from MCP and API responses.
7. Operator delete refuses unless the typed name matches, and removes the same
   rows a member's delete removes.
8. ADR-00018 carries an amendment note at its Operator paragraph and ADR-00060
   at its link-resolution rule, both pointing here, and README.md's index marks
   them amended by 00062.
9. `docs/ui/design.md` lists the household page among the operator pages.

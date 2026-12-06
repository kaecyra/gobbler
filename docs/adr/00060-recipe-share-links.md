# ADR-00060: A recipe can be shared by a link that anyone can open for 30 days

**Status:** Amended by [ADR-00062](00062-operator-household-list.md)

**Date:** 2026-12-05

## Context

[ADR-00018](00018-households-as-tenants.md) (Sharing) allows one way to share
a recipe: a copy sent to a named member of another household. It rejected
public or link sharing on the grounds that sign-in admits any Google account,
so "anyone with the link" means anyone with an email address. The owner now
wants exactly that, and wider: a link that anyone can open, signed in or not,
so a recipe can be sent to a friend who has never heard of gobbler.

When a person who is not signed in opens such a link, the owner wants the
recipe shown blurred behind a dialog that offers to sign in, or to create an
account and household, and add the recipe to their library. The dialog can be
closed without doing either, and the recipe is then readable. The page says
who shared it. A recipe added this way records who it came from and when.

Three settled rules stand in the way, and this ADR amends each:

- ADR-00018 (Sharing) rejected link sharing.
- ADR-00018 (Invitations) lets nobody create a household without an operator's
  invitation, so "create an account and household" from a shared page is not
  possible today.
- [ADR-00029](00029-public-paths.md) keeps a fixed list of exact public paths
  and says a page that reads household data is never public.

The owner decided the following, one question at a time:

- **What the link shows.** A snapshot taken when the link is made was
  considered: it is what household-to-household shares store, and later edits
  or additions never reach a stranger. The owner chose the live recipe
  instead, so a correction made after sharing reaches everyone holding the
  link without sharing again.
- **Where the "shared by" box appears.** The options were the shared page, the
  sender's own recipe page, or both. The owner chose the shared page only.
- **How long a link lives.** The options were revocable with no expiry,
  revocable with an expiry, or permanent. The owner chose revocable with an
  expiry of 30 days, so a forgotten link stops exposing the live recipe on its
  own.
- **How many links a recipe has.** One live link per recipe was considered;
  it is simpler, but revoking it cuts off everyone at once. The owner chose
  several, each revocable on its own.
- **What name a stranger sees when the sharer has set none.** The email's
  local part reveals part of the email to anyone with the link, and requiring
  a display name before sharing adds a step. The owner chose the household's
  name.
- **How a copied recipe records its origin.** Household shares write it today
  as a note. Keeping notes for both kinds of share leaves origin as free text,
  and using columns for links alone gives two records of one fact. The owner
  chose columns for both.
- **Who may create a household from a shared page.** The options were anyone
  who opens a link, only while an operator setting allows it, or nobody (keep
  invitations as the only way in). Anyone-with-a-link is open sign-up for
  everyone a link is forwarded to, with LLM cost per household
  ([ADR-00058](00058-llm-usage-and-cost.md)) and no operator say. Keeping
  invitations only would drop half of what was asked. The owner chose the
  operator setting.

Options considered for the link's address:

- **The recipe id with a slug** ([ADR-00047](00047-recipe-view-urls.md)). Ids
  count up from one, so every recipe in every household could be read by
  guessing. Rejected.
- **An eight-character invitation code**
  ([ADR-00028](00028-invitation-codes.md)). That length is enough there
  because the invitation's email is the lock. Here the token is the only
  secret. Rejected.
- **A long random token in a table of its own.** Chosen.

## Decision

### Share links

A **share link** is a row in its own table: the household, the recipe, a
token, the person who made it, when it was made, when it expires, and when it
was revoked. A link expires 30 days after it is made; the expiry is set then
and is never extended. Any member of the recipe's household can make a link,
and any member can revoke one. A recipe can have several live links, each with
its own maker and its own revocation, so a link sent to one person can be cut
off without breaking the others. The recipe's page lists its live links, who
made each, when, and when it expires, with a revoke control on each. A revoked
or expired link stays in the table so that a reused token is impossible and
the history of what was shared is kept. Deleting the recipe or the household
deletes its links.

The token is 22 characters drawn uniformly from base62 with a
cryptographically secure source and rejection sampling, as in ADR-00028, which
gives about 131 bits. It is unique across all links, enforced by the schema. A
token is compared exactly. An unknown, a revoked and an expired token get the
same 404.

> Amended by [ADR-00062](00062-operator-household-list.md): a link of a suspended household gets the same 404.

### The shared page

The shared page is `/shared/{token}`. `/shared/` joins the public paths of
ADR-00029 as a second prefix match. The handler reads the token, and from it
the household and recipe, and nothing else; no other household data is
reachable from a public path.

The page shows the recipe as it is now: its document (title, picture, times,
yield, equipment, components, ingredients, steps, the author's notes and the
video), drawn with the recipe page's own components. It never shows the
household's notes, made-it log, rating, revisions, pending proposals,
source snapshots or anything that links into the household's private pages.
The recipe's picture is served under the share's own path, so the media routes
stay private. The YouTube player follows ADR-00021 as on any recipe page.

A box at the top of the shared page says who shared it, from the person who
made the link. That name is shown through the profile visibility rule of
[ADR-00032](00032-profiles.md), which gains an **anonymous** relation for a
viewer with no identity. An anonymous viewer sees a person's display name and
avatar. Where the person has set no display name, the name falls back to the
household's name, never to the email's local part.

### Who sees what on the shared page

- **No identity.** The recipe is drawn under a blurred overlay with a dialog
  offering to sign in and add the recipe to their library. The dialog says
  when the link expires, so the visitor knows the recipe will stop being
  readable unless they add it. The dialog closes
  without either, and the recipe is then readable. Sign-in returns to the
  shared page with the add pending, under ADR-00030's same-site return rule.
- **Signed in, a member of another household.** No dialog. The page offers to
  add the recipe to their recipes.
- **Signed in, a member of the recipe's own household.** Redirected to the
  recipe's own page.
- **Signed in, in no household.** If the operator setting below is on, the
  page offers to create a household and add the recipe to it. If it is off,
  the page says an invitation is needed, as the not-a-member page does.

### Creating a household from a shared page

An operator setting, **sign-up from shared recipes**, off by default, lives
with the other operator settings on the Deployment page
([ADR-00057](00057-integration-settings-in-the-database.md)). While it is on, a
signed-in person in no household who opens a live share link may create a
household. They name it, and they become its first member, exactly as accepting
an operator's household invitation does. Turning the setting off stops new
households being created this way and changes nothing about households
already made.

### Adding to a library

Adding a shared recipe copies it as accepting a household share does
(ADR-00018, Sharing): the recipe document and its source snapshots, taken at
the moment of adding, with ingredient lines re-matched against the
recipient's catalog. Nothing of the sender's notes, revisions, made-it log or
rating is carried. There is no pending step; pressing add is the acceptance.
Adding the same link again makes another copy.

### Where a recipe came from

A recipe that arrived by any share, a household share or a link, records its
origin in columns of its own: the sender's display name and household name as
they were at that moment, and the time. These are text, not references, so the
origin survives the sender renaming, leaving or deleting their household. The
recipe page shows the origin. The note that household shares write today
("Shared by … on …") is replaced by these columns, and existing notes of that
form are moved into them by the migration.

## Consequences

- ADR-00018 (Sharing): the rejection of link sharing is reversed by this ADR;
  sending a copy to a named household stays as it is.
- ADR-00018 (Invitations): "Nobody joins or creates a household without an
  invitation" gains one exception, the operator setting above.
- ADR-00018 (Admission): a signed-in person in no household may also reach
  the shared pages.
- ADR-00029 (Decision): `/shared/` is a second prefix on the public list, and
  the shared page is a public page that reads household data, limited to the
  one recipe its token names.
- ADR-00032 (Visibility): the rule gains the anonymous relation.
- A recipe's live content is readable by anyone holding a live link,
  including anything added to it after the link was made. That stops only
  when the link is revoked or expires.

**Obligations:**

1. A migration adds the share-link table with a `NOT NULL UNIQUE` token, the
   household, the recipe, the maker, the creation time and a nullable
   revocation time and an expiry time, deleting with its recipe and household.
2. A migration adds origin columns to recipes and moves existing "Shared by …
   on …" notes into them.
3. `layout`'s public list carries `/shared/` as a prefix, and its test checks
   that `/shared/{token}` is public and `/sharedx` is not.
4. A unit test checks that generated tokens are 22 base62 characters.
5. A store test proves that two live links on one recipe are revoked
   independently: revoking one leaves the other serving the page.
6. Handler tests prove that an unknown, a revoked and an expired token all
   answer 404 with the same body, and that the shared page's HTML contains
   none of the household's notes, journal, rating, revisions or private
   links.
7. End-to-end tests cover each viewer in "Who sees what on the shared page",
   including closing the dialog and the dialog showing the expiry date, and
   creating a household with the operator setting on and being refused with
   it off.
8. ADR-00018 carries notes at Sharing, Invitations and Admission pointing here;
   ADR-00029 and ADR-00032 carry notes at their Decision and Visibility
   sections pointing here; the README index lists them as amended.
9. `docs/design.md` names the share-link table, the `/shared/` route and the
   operator setting where it describes sharing.

# UI design

The visual specification for every page ([ADR-00022](../adr/00022-adopt-the-mockup-design.md)).
[`mockup.html`](mockup.html) is the reviewed mockup. Open it in a browser to
see the five drawn screens. Where the mockup and this file disagree, this file
wins.

## Principles

- **Bright and light, for an iPad on a kitchen counter.** Warm, sunny muted
  tones, never grey or overcast. Tablet first, then phone, then laptop. Touch
  targets are at least `--tap` (44px). Text is larger on the recipe and cook
  views, so it reads at arm's length.
- **Light always.** Nothing keys off `prefers-color-scheme`. Dark is opt-in
  from the toggle in the account menu, which sets `data-mode="dark"` on the root element
  and remembers the choice in `localStorage`. The page renders correctly when
  storage is unavailable.
- **Nothing remote.** Fonts are system stacks. Icons and mascots are SVG
  embedded in the binary. Scripts are embedded too
  ([ADR-00002](../adr/00002-single-binary-go-stack.md)).
- **No thick coloured left-border accents** on callouts, notes or cards. The
  owner rejected them. Use a quiet tint, an icon with a label, or a hairline.
- **No mockup or watermark labels** anywhere on a page.

## Tokens

Copy these from the `:root` block of [`mockup.html`](mockup.html), including its
`:root[data-mode="dark"]` overrides. The one exception is the corner radius:

| Token | Value | Use |
|---|---|---|
| `--paper` `--card` `--sunk` | `#fcfaf5` `#ffffff` `#f4f1e9` | page, card and inset backgrounds |
| `--ink` `--ink-2` `--ink-3` | `#2b3634` `#525d5a` `#636c69` | text, secondary text, tertiary text |
| `--line` | `#ebe6dc` | hairlines and borders |
| `--wattle` `--wattle-ink` `--wattle-soft` | `#e8836d` `#a64835` `#fdeae4` | the coral accent: primary action, tips, hands-on time |
| `--grain` `--grain-ink` `--grain-soft` | `#f2b85c` `#875a10` `#fef2d8` | timers, "needs a look" marks |
| `--slate` | `#a3adaa` | waiting time |
| `--ok` | `#3f8a57` | done, high confidence |
| `--maple` `--maple-ink` `--maple-soft` | `#dd2e44` `#a51d30` `#fde8ea` | Canadian red: the footer leaf and the Canada marks on `/canada` |
| `--spark-a` `--spark-b` `--spark-c` | `#8b7cf6` `#4fb3e8` `#f08ac2` | the LLM mark: shimmer border, sparkles gradient, glints |
| `--sheen` `--glint-white` | `rgba(255, 255, 255, 0.85)` `#ffffff` | the LLM mark: the sheen across a field, the white glints |
| `--f-display` | `ui-rounded`, then system stack | headings |
| `--f-body` | system stack | body text, 17px with 1.55 line height |
| `--r` | **6px** (the mockup's 12px is not carried over) | cards and inputs; never above 6px, never pill-shaped |

## Layout and chrome

- **Header.** The mascot stands free with no circle. His feet sit on the
  header's bottom line, with space before the wordmark "gobbler" and the line
  "Find it. Cook it. Gobble it." The nav sits on the right with line icons:
  Library, Shopping list, and Add recipe as the coral action. The other
  sections (catalog, shared, household and, for an operator, operator) sit
  behind one menu button at the end of the nav. Below 560px the nav becomes a fixed bottom
  bar. The account button ends the header (below).
- **Drafts waiting.** While the household has drafts waiting for review, Add
  recipe carries their count in a small `--grain` badge on its top corner, at
  every width and in the phone bar, with the count in its accessible name
  ([ADR-00049](../adr/00049-pending-drafts-listed-and-counted.md)). At zero
  there is no badge.
- **New ingredients waiting.** While new ingredients need a decision, the
  operator sees their count in the same badge on the Operator entry of the menu,
  and on the menu button, since the menu is closed on most pages
  ([ADR-00064](../adr/00064-new-ingredients-complete-themselves.md)).
- **Header spacing.** Every item in the header's right-hand group, the nav
  entries, the coral action and the account button, is separated by the same
  gap, the `--nav-gap` token (8px), at every width. No item adds a margin of
  its own to stand apart.
- **Account button and menu.** The person's avatar sits at the end of the
  header, where the light and dark button used to be. It is a `--tap` square
  with the `--r` corner, never a circle. Pressing it opens a menu, in this order:
  - the light and dark toggle, labelled with the mode it switches to ("Dark
    mode" or "Light mode");
  - **Profile**, the link to the person's own profile;
  - **Sign out**, shown where people sign in to the app
    ([ADR-00030](../adr/00030-google-sign-in.md)). It is not in the "More
    sections" menu.

  The avatar is the one the person uploaded or, until then, a default drawn in
  the app: a mirrored five by five pattern from a hash of the email, coloured by
  a pair of tokens (`av-bg-N`, `av-fg-N`), with nothing fetched from outside
  ([ADR-00032](../adr/00032-profiles.md)). The same avatar heads the profile
  page at 96px.
- **Signed-out figure.** A visitor with no identity, such as one on a public
  page ([ADR-00029](../adr/00029-public-paths.md)), gets a neutral figure in
  the account button's place: the same size and menu, holding the light and dark
  toggle and, where people sign in to the app, **Sign in**. The toggle works from
  both, remembers its choice in `localStorage` and never follows the system
  setting (see Principles).
- **Footer.** It links the repository, with the running version beside the
  link in muted text, and says "Made by kaecyra in Canada" with a red maple
  leaf.
- **Mascots.** Each drawing is its own embedded SVG file, served cached:
  `gob` in the header, plus `gob-full-rolling-pin`, `gob-full-mixing-bowl`,
  `gob-whisk`, `gob-herbs`, `gob-full-pie`, `gob-tasting` and `gob-wink` for
  the panels, timers and empty states. `gob-dough` and
  `gob-rolling-pin-bandana` ship too, though no screen uses them yet: every
  drawing is shipped, used or not. The source art for all nine drawings
  besides `gob`, six heads and three full bodies, is in `docs/ui/mascots/`. A mascot is never clipped. In a box he
  is shown whole, standing on a baseline.
- **Site icon.** `gob-whisk` is the browser tab's icon. On a home screen he is
  the same drawing on the paper colour, `apple-touch-icon.png`.

## Components

- **Time ribbon.** Shown large on the recipe page as "Ready in about…". A
  recipe card carries no ribbon: it shows only the recipe's total time, a small
  clock icon and the time in the card's meta line, the figure the library's
  time grouping uses, so a card never contradicts the group it sits under.
  - Each segment shows only an icon and its time: a hand for active, a clock
    for waiting. There is no legend and no words. The stage kinds go in the
    tooltip and the screen-reader label.
  - A segment is a stage kind, not a step: the time of every step of one kind
    is added up (`ribbon.Group`), in the order each kind first appears, so
    three rising steps read as one block. Unkinded hands-on and waiting steps
    are a group each.
  - Segments are soft and semi-transparent, with a 1px border in the same hue.
    They are never flat opaque blocks.
  - The server computes the segments. An embedded script only fits them to
    the ribbon's width: segment width grows with the square root of the
    duration, and neighbours of the same kind merge until the ribbon fits.
  - Hands-on is always coral. Each stage kind maps to a colour family:

    | Stage kind | Family |
    |---|---|
    | `prep`, `mix`, `serve`, or none on an active step | `active` (coral) |
    | `rise`, `rest` | `sky` |
    | `steep`, `marinate` | `mint` |
    | `chill` | `ice` |
    | `bake`, `roast` | `apricot` |
    | `simmer`, `braise`, `cook` | `butter` |
    | none on a passive step | `--slate` |

- **Recipe picture**
  ([ADR-00039](../adr/00039-recipe-pictures.md), mockup `.rpic` and `.rhero`).
  - A library or search card shows it full-bleed at the top, 150px tall,
    fading into the card colour over its lower 60%. The recipe page shows it
    as a header 210px tall (160px under 560px wide) with the title over the
    fade, fading into the page colour.
  - A recipe with no picture, or whose picture object is missing from the
    store, shows the placeholder band at the same height. The band is drawn
    from tokens only (`.ph0` to `.ph5` in `app.css`) and carries the meal
    type's icon in a small tile. Its variant is the recipe id modulo 6, so a
    recipe keeps its band. A recipe with no meal type has the band alone.
  - The picture is decoration: `alt=""`, and the card's title link is the way
    in. The band sits under the picture while it loads. A page script removes
    a picture that fails to load, which leaves the band; the server logs the
    missing object when the picture route answers 404.
  - Cook mode, the home side panels, shopping lists, the journal and history
    show no picture.
- **Picture picker on the edit page**
  ([ADR-00051](../adr/00051-edit-page-picture-picker.md)). It sits between the
  back link and the form, and uses the review screen's `.picker` and `.pick`
  tiles. The tiles are only choices: "Current picture" first and "No picture"
  last when the recipe has a picture, "No picture" first when it has none, with
  found ("Recipe image") and uploaded ("Uploaded picture") pictures between.
  "Search the source page again" (retry icon, absent without a source URL) and
  "Upload a picture" (upload icon) are quiet `--wattle-ink` links under the
  row. While a search runs the link reads "Searching the source page" with the
  icon spinning, and two shimmering placeholder tiles hold the results' place.
  A search that finds nothing, a search that fails ("Could not search the
  source page.") or a refused upload shows a `.pick-note` under the links, and
  the picker is back at rest. Nothing else is written in the picker.
  An offered picture's radio value is its ID, never its place in the row.
- **Meal type.** An icon with a label, centred on each other. The library
  groups its cards by meal.
- **Spice.** Zero to three chilis. Nothing is shown when the spice level is
  unset.
- **Rating.** Wooden spoons, never stars. An unrated recipe says "New".
- **Tips.** They float free, with no box or tint, but stand out: a coral icon
  and label, with the text at full recipe size.
- **Author notes.** They follow the last step on the recipe page, apart from
  the chain (ADR-00041, ADR-00045): extra vertical space separates them from
  the steps, and no connector line joins the last step to the first note or one
  note to the next. Each sits where a step number would, behind a bulb in a soft
  wattle circle. The text is a little smaller and
  lighter than step text, a bold title leads when the note has one, and a small
  grey "From the author" closes it. Cook mode reaches them through an
  "Author's Notes" button. Variant A of `#recipe` in the mockup is the target,
  except that ADR-00045 overrides it on the connectors and the gap: the mockup
  still draws dotted lines to and between notes.
- **Markdown in steps and notes**
  ([ADR-00046](../adr/00046-markdown-in-steps.md)). Step text and author-note
  text render through `layout.Markdown` inside an element with the `md` class.
  - Every block takes the size, line height and colour of the text it sits
    in: 18.5px `--ink-2` in a step, 17px `--ink-2` in an author note, and the
    callout's own size in a meanwhile item. Blocks sit 6px apart.
  - Lists are indented 1.4em, with discs for a bulleted list and numbers for
    a numbered one. Items sit 2px apart.
  - A blockquote is a `--sunk` panel with the `--r` radius and 8px by 14px of
    padding, and no border.
  - Strong text is `--ink` at weight 650, the weight of an author note's
    title. Inline code is `--f-mono` at 0.88em on a `--sunk` chip with the
    `--r-sm` radius.
  - Links keep the page's link colour.
  - In an author note, the bold title, a lone paragraph and the "From the
    author" credit share one line, as before. When the note holds a list, the
    list starts on a line of its own and the credit follows it on another.
- **Video.** On the recipe page it sits at the top of the steps column, under
  the title and above any tips and the first step, as a 16:9 box no wider than
  the column. It plays only when its button is pressed
  ([ADR-00021](../adr/00021-youtube-video-on-a-recipe.md)), and a playing video
  stays put when the recipe is scaled. A recipe without a video shows nothing.
- **Cook mode.** The entry is labelled "Cook mode", never "Start cooking". It
  sits in the recipe view's controls row, not as a big button under the title.
- **Controls row.** The scale rail (½×, 1×, 2×, 3×) ends with the servings
  box, after a hairline: no visible label, the placeholder "Serves", the
  accessible name "Servings", and a `layout.IconCheck` button named "Scale to
  servings" that submits it. Share, Add to shopping list and Cook mode are
  square icon buttons (`.btn iconbtn`) named by aria-label and title; Share is
  drawn with `layout.IconShare`.
- **Low confidence** (review screen). A grain-coloured mark on the source line
  and a dot on the parsed line, with a hint. No left border. A low recipe
  field (name, servings, calories and the rest) keeps its grain tint, and its
  label leads with the 15px alert triangle in grain-ink, read as "Check" by
  screen readers. No line goes under the field.
- **LLM mark** (review screen). Glitter, with no visible words, on the field
  the LLM changed: an ingredient line's name, a step's text (also when only
  its order came from the LLM), a note's text, an equipment row's name, or a
  metadata field's own input. A shimmer border in the three spark colours turns
  round the field, a sheen sweeps across it, the sparkles icon
  (`layout.IconSparkles`, filled with the spark gradient) sits on its
  top-right corner, and eleven glints in the spark colours and white flicker
  on its border, a few drifting outward as they fade. The sparkles carry the
  accessible name: "Filled by the LLM", "Cleared by the LLM" on a field the
  LLM emptied, which keeps its glitter, or "Order suggested by the LLM". A
  flagged item keeps its grain tint and hint under the glitter. No note above
  the form repeats what the marks say. Under
  `prefers-reduced-motion: reduce` nothing moves. The owner chose this look
  from the "H++" option of a glitter mockup.

- **Error pages.** Every error a person sees is one full page, centred with
  no card ([`errors-mockup.html`](errors-mockup.html), approved 2026-11-10).
  From the top: the mascot whole on a baseline hairline, a small label
  ("Error 404", or "Invitation" on an invitation's page), the heading, one
  line of text, an optional `.callout` detail panel, then the ways out as
  buttons. `layout.ErrorView` holds the parts and `layout.ErrorViewFor` gives
  each status its heading and mascot: `gob-tasting` for not found,
  `gob-herbs` for a link that no longer works, `gob-wink` for everything else,
  5xx included. A missing recipe (`gob-full-mixing-bowl`), a gone invitation
  and an invitation sent to another address have their own copy. Any other
  4xx shows its sentinel's text made into a sentence, and a 5xx shows fixed
  text, never the wrapped error. There is no retry button, since reloading
  is the retry.

## Operator area

Every operator page sits under `/operator`, and the header's menu has one
Operator entry that opens it. The pages used to link each other ad hoc, and the
equipment review was linked from nowhere.

- **Overview.** `/operator` has one card per section. Invitations, new
  ingredients and deployment say what is waiting there: pending invitations,
  ingredients that need a decision, and the last backup, shown as an alert when it failed.
- **Rail.** Every operator page is drawn in `layout.OperatorPage`, with a rail
  of the sections beside it: Overview, Invitations (`/operator/invitations`),
  Households (`/operator/households`), New ingredients (`/operator/new-ingredients`), Central ingredients
  (`/operator/ingredients`), Equipment (`/operator/equipment`), Deployment
  (`/operator/settings`) and LLM usage (`/operator/usage`). The section of the page is marked current, subpages
  included. Below 768px the rail becomes a strip above the page that scrolls
  sideways, since a rail beside the tables would leave them too little width.
- **Breadcrumb.** Every page but the overview opens with the same `.crumbs`
  trail the recipe pages use: Operator, the section and, on a page inside a
  section (an ingredient's edit page), that page.
- **New ingredients.** `/operator/new-ingredients` follows
  `docs/ui/ingredients-mockup.html`. Each ingredient that needs a decision is a
  card with its name, how many recipes use it and one question: whether it is
  the same as an ingredient the catalog has, or, when that is settled, its aisle
  and USDA food, with the guesses filled in and a `--grain` border on the ones
  in doubt. That card ends in Add to catalog, Same as another ingredient or Keep
  private, and says how many other households' duplicates adding it merges, when
  there are any. A food or density the household entered is filled in ahead of
  the guess. What a cup weighs follows the food and is never typed. Below, a
  table lists what was added or merged automatically, with Edit for an added one
  and Undo for a merge. On a phone each row is a block with its action beside the
  name.
- **Households.** `/operator/households` is a table of every household's
  metadata (ADR-00062): name and created date, founder, member and recipe
  counts, LLM cost over 30 days and lifetime, last activity, a Suspended mark,
  and the operator's note on a line under the row. Costs read as the usage page
  reads them: "Unpriced" when every call was unpriced, and a priced total with
  "N unpriced, not in this total" under it, never folded in as free
  (ADR-00058). The
  household's name opens its page, `/operator/households/{id}`, with the same
  metadata and the note, rename, suspend or unsuspend and delete forms; delete
  needs the household's name typed. The table scrolls sideways in its panel on
  a phone, as the usage page's do.
- **Deployment.** `/operator/settings` has three panels, Features,
  Integrations and Maintenance
  ([`deployment-mockup.html`](deployment-mockup.html), frames "B · Features:
  what is on, and why" and "B · Phone").
  - **Features** comes first, with one row per feature: its name in bold, a
    muted line saying what it does, and its state at the end of the row. On a
    phone the state wraps beside the description. Sign-up from shared recipes
    ([ADR-00060](../adr/00060-recipe-share-links.md)) is a pill switch,
    `--ok` when on and `--line` when off. It is a button with
    `role="switch"` in a form that posts the other state, so it works without
    scripts. Invitation email, LLM help on import and YouTube descriptions
    follow from the integrations' settings. Each shows a tinted On when it is
    on. Otherwise it shows a muted "Needs settings in Mail" (or "Needs a key in
    YouTube") that links to the integration's tab, and the LLM with one task
    set up names the other ("Vision needs settings in LLM"). A row whose
    settings cannot be read says Unknown on `--grain-soft`.
  - **Integrations** has one tab per integration in registration order (LLM,
    Mail, YouTube), drawn like the Maintenance tabs. Each tab has a dot,
    `--ok` when what the integration turns on is on, `--slate` when it is not
    and `--grain` when it cannot be read. A tab's panel is that integration's
    form. The LLM's provider and model selects sit two to a row, one to a row
    at 560px and narrower. The open tab is the integration just saved or
    cleared, otherwise the first. A save also redraws the Features panel.
  - The backup has no panel of its own. Where snapshots go, and the latest
    run's error when it failed, head the Backup task's tab in Maintenance.
- **Maintenance.** The Deployment page's Maintenance section shows one task at
  a time behind a tab strip, one tab per task in registration order
  ([`maintenance-mockup.html`](maintenance-mockup.html), frames "A · Tabs, one
  task at a time" and "A · Phone"). Each tab is the task's label and a dot for
  its last run: `--ok` when it succeeded, `--maple` when it failed, `--slate`
  when the task has not run; the tab's accessible name says the same. The strip
  sits on `--sunk`, the selected tab on `--card`; on a phone it scrolls
  sideways. A task's panel holds its schedule, its last success and Run now on
  one line, then its recent runs. The open tab is the task whose Run now was
  just pressed, otherwise the first task whose last run failed, otherwise the
  first task. Without scripts every task shows, stacked under its name, and
  so does every integration.
- **No cross-links.** A page links only within its own section (a review page
  back to its list). Moving between sections is the rail's job.
- `/settings`, the deployment page's old address, answers with a permanent
  redirect to `/operator/settings`.

## Screens

| Screen | Route | Mockup section |
|---|---|---|
| Home | `/` | `#library` (hero and side panels) |
| Library and search results | `/recipes`, `/recipes?q=` | `#library` |
| Recipe, journal and history | `/recipes/{id}-{slug}` and its subpages (`/recipes/{id}/…`) | `#recipe` |
| Cook mode | `/recipes/{id}/cook` | `#cook` |
| Shopping list | `/shopping` and its subpages | `#shop` |
| Add and review | `/ingest`, `/ingest/{token}`, `/ingest/photo` | `#add` |
| Shared recipe | `/shared/{token}` | [`share-mockup.html`](share-mockup.html), states "Not signed in", "Dialog closed" and "Other household" |
| Deployment | `/operator/settings` | [`deployment-mockup.html`](deployment-mockup.html), frames "B · Features: what is on, and why" and "B · Phone" |
| Deployment, Maintenance section | `/operator/settings` | [`maintenance-mockup.html`](maintenance-mockup.html), frames "A · Tabs, one task at a time" and "A · Phone" |

- **Waiting for review** on `/ingest`, above the import forms and only when a
  draft is waiting: one card-coloured row per draft, oldest first, with the
  name, then the source host ("Pasted text" or "Photo" when there is none) and
  the age in muted text, and a tinted "Re-import of …" mark
  (`--wattle-soft`). The whole row links to the
  review page ([ADR-00049](../adr/00049-pending-drafts-listed-and-counted.md)).
- **After a confirm or discard** the next draft's review page, or `/ingest`
  when none is left, opens with a page-level callout: "Saved" and the recipe's
  name as a link, or "Discarded" and the draft's name. It does not count the
  drafts left; the menu's Add recipe badge does.

- **Shared recipe** (`/shared/{token}`, [ADR-00060](../adr/00060-recipe-share-links.md)) is the
  recipe page drawn for someone who may have no identity.
  - A "Shared by" box with the sharer's avatar and name (their display name, or
    their household's name, never an email) sits where the breadcrumb would be,
    on `--sunk` with the `--r` radius. There is no breadcrumb, Share, shopping
    or cook control, rating, made count, tip, journal, history or edit link;
    scaling and units stay and keep the visitor on the shared address.
  - With no identity the recipe sits under a 7px blur behind a modal dialog:
    the mascot `gob-full-pie` on a baseline, "Keep this recipe", one line
    naming the sharer and the recipe, a `--grain-soft` pill "This link works
    until 4 January", "Sign in with Google" as the accent button and "Just read
    it" under it. The corner close button, "Just read it" and Escape close it,
    and the recipe is then readable with no control to add it.
  - A member of another household has no dialog; "Add to my recipes" is the
    accent button in the controls row.
  - A person signed in with no household has the same dialog frame, with the
    expiry pill and "Just read it". With the operator's sign-up setting on it
    reads "Start your household", a "Household name" field and the accent
    button "Start household and add recipe", which makes the household and adds
    the recipe (mockup state 4). With it off it reads "You need an invitation"
    and asks the sharer for one, with no field and no way to start a household
    (mockup state 5). Neither has a control in the controls row.
  - The picture and the sharer's uploaded avatar are served under the share's
    own path; the private media routes are not used.

- **Search** is Google-style: a big centred box on home with a `/` focus key.
  Typing moves to `/recipes?q=`, the library's existing search, through HTMX
  `hx-push-url`, so all of the state is in the URL and Back returns home.
- **Library side panels:** a suggestion with "Another idea", recently made,
  and haven't made in a while. They are read from the made-it log.
  - "A while" is more than 30 days since the recipe was last made. A recipe
    made more recently is neither suggested nor named as not made in a while.
  - The suggestion offers recipes never made first, by name, then those not
    made in a while, made longest ago first. On the library it skips the
    recipe the haven't-made-in-a-while panel names, so the two never repeat.
  - The suggestion is a library card, total time included: a small winking mascot
    head speaks the voice line above it.
  - Haven't made in a while shows the rating as spoons.
  - A panel with nothing to show is not drawn. With none to draw, the library
    drops its side and the results take the width, and an empty library shows
    only the empty state, on home and in the library.
- There are **no tag filters**.
- **Equipment** on the recipe page and in cook mode is a row of chips, each
  an icon and the name, with the size hint where one applies
  ([ADR-00024](../adr/00024-equipment-chips-icons-and-catalog.md)).
- **Cuisine** is plain text: in the recipe page's meta row and under a library
  card's source line, and absent when unset. The editor sets it from a select
  of the fixed list ([ADR-00025](../adr/00025-one-cuisine-per-recipe.md)).
- **Shopping list grouping:** a By aisle / By recipe toggle, two links to the
  same page with the choice in `?group=recipe`. By aisle is the default. By
  recipe shows each recipe's own share of a merged line; hand-added items sit
  in a last "Added by hand" group.
- **Shopping list rail:** a sunk bar under the list's name on the list page:
  Rename, Untick all (only while something is ticked), Refresh, Print, and
  Delete at the far end in the warning ink. Rename opens its field in the bar.
  Delete leads to a page that asks first. The phone view has no rail; Edit
  leads to it.
- **Shopping list phone view:** a phone icon at the right of the list's name,
  a filled red box when on, links between the list and its phone view. On a
  phone a list with items on it opens in the phone view, and an empty one on
  the list page, where items are added. Turning it off, Edit, or submitting a
  form on the list holds for the rest of the browser tab.
- **Ticking in the phone view** shows at once and is saved behind it. With no
  signal the tick stays, the status reads "Not saved yet. Retrying.", and it is
  sent again until it lands. A refused save puts the tick back.
- **Printed shopping list:** the Print button prints the list's name and the
  unticked items with their amounts, in two columns and the grouping on
  screen, with no header, forms or ticked items. Paper is always light.
- **Editor save bar:** Save and Cancel sit in a bar stuck to the bottom of the
  viewport while the form scrolls, above the bottom tab bar on a phone.
- **Parts:** every page calls a recipe component a "part" (Add a part, Part 2
  name, Parts of this recipe). The data model, the ADRs, field names and the
  MCP tools keep "component".
- **Ingredients.** A household's catalog is a search box and one table: the
  ingredient, its aisle and how many recipes use it. It has nothing to review
  (ADR-00064).
- **Pages with no mockup** take the same tokens and components: the editor,
  settings, household and invitations, the profile page, sharing, catalog, pantry, shopping
  build and export, and the operator pages. They are reviewed from screenshots
  in their pull requests.

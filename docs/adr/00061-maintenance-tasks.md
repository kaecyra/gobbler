# ADR-00061: Recurring maintenance runs as tasks in one in-app runner, and ingredient densities ship in the binary

**Status:** Amended by [ADR-00063](00063-health-check-reports-maintenance-tasks.md), [ADR-00064](00064-new-ingredients-complete-themselves.md)

**Date:** 2026-12-06

## Context

Weight display (ADR-00005) converts a volume to a mass only for an ingredient
with a density. Densities come from the USDA import (ADR-00008), an operator
command run against a FoodData Central download. On the deployment it was never
run, so water is the only catalog ingredient with a density and Weight shows the
same quantities as Metric. The owner wants densities loaded without a manual
step, on a schedule, with a record of what each run did.

`gobbler serve` already runs three recurring jobs, each with its own loop and
its own way of reporting: the nightly backup (ADR-00010), with its last success
in the health check and on the settings page; the proposal and picture sweeps
(ADR-00035, ADR-00039, ADR-00051), which only log; and the daily OpenRouter price sync
(ADR-00058), with its own one-row status table `llm_price_sync`. A fourth job
written the same way would be a fourth loop and a fourth status shape.

The deployment's lab already runs Loki and Grafana, fed by Grafana Alloy, and
alerts on a failed or silent job through an Uptime Kuma push monitor that
reports to Discord. Gobbler's logs currently stay in Docker's local log files.

Options considered for the densities:

- **The app downloads FoodData Central on a schedule and runs the import.** No
  data in the repository, but the app needs outbound access to the USDA site,
  the download is large, and two runs a release apart can produce different
  densities, which breaks determinism for the same input. Rejected.
- **A lab timer fetches the data and runs `gobbler import-usda`.** Leaves
  ADR-00008 as written, but the job, its schedule and its history live outside
  gobbler, and every deployment would need to rebuild the same timer. Rejected.
- **Ship an extract of FoodData Central in the binary, and fill missing
  densities from it on a schedule.** Chosen. The extract is small once reduced
  to foods with a usable volume portion, it needs no network, and it changes
  only when someone regenerates it.

Options considered for running recurring work:

- **Lab systemd timers, one per job, each running a `gobbler` subcommand.**
  Simple inside gobbler, but every new job is a lab change, and the history of
  runs is only in the logs. Rejected.
- **One runner inside `gobbler serve`, with every run recorded in the
  database.** Chosen.

## Decision

### The runner

A package under `internal/` provides a task runner, started by `gobbler serve`.
A task has a stable name, a schedule (daily at a configured `HH:MM` in the
container's time zone, or every fixed interval) and a run function that returns
a short summary and named counts, or an error.

- The runner runs one task at a time. A task that is due while another runs
  waits its turn; a task never overlaps itself.
- Every run is a row in a `maintenance_runs` table: task name, start and end
  time, outcome (`ok` or `failed`), summary, counts, and the error message on
  failure. Rows older than 90 days are deleted by the runner after each run.
- Every run logs a start and an end line through `log/slog`, with keys `task`,
  `run_id`, `outcome`, `duration_ms` and the counts. A failed run logs at
  `ERROR` with the error.
- The Deployment page lists every task with its schedule, its last run, its
  last success and its recent runs, and has a Run now button per task that
  queues the same run.
- A task may have an Uptime Kuma push URL. After each run the runner calls it
  with status `up` or `down` and the summary. The URL holds a token, so it is
  stored encrypted and set on the Deployment page like the other integration
  secrets (ADR-00057). A failed push is logged and does not fail the run.

  > Amended by [ADR-00063](00063-health-check-reports-maintenance-tasks.md): the
  > push is removed. `/healthz` reports each task and monitoring polls it.

The backup, the proposal and picture sweeps and the OpenRouter price sync
become tasks of this runner. Their schedules and their settings keep their
current meaning. The backup's last success in the health check and the price
sync's status on the LLM usage page are read from `maintenance_runs`, and
`llm_price_sync` is dropped.

### Densities

The repository holds an extract of one named FoodData Central release in the
import's own CSV layout (`food.csv`, `food_portion.csv`, `measure_unit.csv`),
reduced to the foods that have at least one volume portion the import can turn
into a density. A generator command produces it from the full download and
records the release name beside it, so the extract can be rebuilt and checked.
The extract is embedded in the binary.

A `catalog-densities` task runs the USDA import over the embedded extract,
daily. The import stays idempotent, never overwrites a curated field, and fills
only what is missing.

Matching by name alone does not reach the common ingredients, because
FoodData Central names its foods in its own terms ("Wheat flour, white,
all-purpose, enriched, bleached", "Sugars, granulated"). So the curated seed
carries the FoodData Central id (ADR-00008's optional field) for every seed
ingredient that has an unambiguous food in the release, and the import fills a
missing density from the food an ingredient's id names. The exact-name match
still applies to ingredients with no id, so an ingredient created by ingestion
can still get its density on the next run after it appears.

A cup portion that FoodData Central marks "packed" counts as a plain cup.
Brown sugar's only cup portions are packed and unpacked, and recipes measure it
packed.

Rejected: adding each USDA description to the seed as an alias, which fills the
catalog's alias lists with names nobody types and feeds them into recipe-line
matching; and a looser automatic name match, which can attach the wrong food's
density without anyone seeing it.

> Amended by [ADR-00064](00064-new-ingredients-complete-themselves.md): the LLM may
> choose a new ingredient's food from a shortlist of this extract, and an unsure
> choice waits for the operator.

The `import-usda` command stays, for an operator who wants to import from a full
download.

### Logs

Gobbler already writes JSON logs to standard error. The deployment ships the
container's logs to the lab's Loki through Grafana Alloy, with a writer
credential of its own. That is deployment configuration, recorded in the
operations documentation, and needs no change to gobbler.

## Consequences

This amends ADR-00008: the USDA import also runs on a schedule, inside the app,
over the shipped extract. The full download remains an offline, manual input.
It amends ADR-00010: the backup scheduler becomes a task of the runner, with the
same schedule setting, and "each run logs success or failure" is met by the run
record. It amends ADR-00057: Uptime Kuma push URLs join mail, LLM and YouTube
settings as integration secrets. It amends ADR-00058: the price sync's status
comes from the run records.

The binary grows by the size of the extract.

**Obligations:**

1. A migration creates `maintenance_runs`, and a later migration in the same
   track drops `llm_price_sync`.
2. The backup, the proposal and picture sweeps and the OpenRouter price sync
   each run as a runner task, and no other recurring loop remains in
   `gobbler serve`.
3. A test shows that two due tasks run one after the other, and that a failed
   task records `failed` with its error and does not stop the next task.
4. The Deployment page lists each task with its last run and last success, and
   Run now records a run.
5. A test shows that a failed Uptime Kuma push is logged and leaves the run's
   outcome unchanged.
6. The extract and the name of its FoodData Central release are in the
   repository, and running the generator command against that release
   reproduces the extract byte for byte.
7. A test shows that `catalog-densities` fills a missing density, leaves a
   curated density unchanged, and changes nothing on a second run.
8. `docs/operations.md` describes the runner's tasks and their settings, how to
   set an Uptime Kuma push URL, and shipping logs to Loki with Alloy.
9. ADR-00008, ADR-00010, ADR-00057 and ADR-00058 each carry an amendment note
   pointing here, and README.md's index marks them amended by 00061.
10. The seed names a FoodData Central id for at least all-purpose flour,
    granulated sugar, brown sugar, butter, milk, vegetable oil, olive oil, white
    rice and table salt, and a migration sets those ids on existing databases.
    A test renders a cup of each of those in Weight mode and gets grams.

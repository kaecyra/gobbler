# ADR-00063: The health check reports every maintenance task, and monitoring polls it instead of gobbler pushing

**Status:** Accepted

**Date:** 2026-12-08

## Context

[ADR-00061](00061-maintenance-tasks.md) has the runner call an Uptime Kuma push
URL after each run, one per task, each stored as an integration secret
([ADR-00057](00057-integration-settings-in-the-database.md)) and set on the
Deployment page. Kuma generates a push monitor's token, so gobbler cannot build
the URL from a base address and a task name. An operator creates a monitor in
Kuma for every task and copies its URL into gobbler, and gobbler carries a
secret field, a push client and its tests for a service the lab owns.

The lab already owns monitoring: Alloy, Loki, Grafana and Kuma with its Discord
route. The health check, `/healthz`, is a public path
([ADR-00029](00029-public-paths.md)) on a port published for the monitoring
stack ([ADR-00027](00027-publish-on-all-interfaces.md)). Its `details` report
the backup only, as `backup` (`ok`, `failed`, `never` or `unknown`) and
`backup_last_success`. The sweeps, the price sync and `catalog-densities` are
visible only on the Deployment page and in logs.

Options considered:

- **Keep push, one URL per task.** What ADR-00061 ruled. Rejected: it makes
  gobbler configure the monitoring stack, one monitor and one paste per task.
- **Base URL plus a token per task.** Rejected: it shortens each paste and still
  needs a Kuma monitor and a secret per task.
- **Gobbler creates the monitors through Kuma's API.** Rejected: an API client,
  a second credential with wide reach over monitoring, and drift when someone
  edits a monitor in Kuma.
- **Gobbler reports and monitoring polls.** Chosen by the owner. Gobbler
  exposes what it knows; creating the monitors is the lab's work.

A push cannot report a runner that has stopped. A poll can only if gobbler says
a task is late, so the report has to carry that.

## Decision

### What `/healthz` reports

The runner's registered tasks each appear in `details` under two keys, named by
the task's stable name (ADR-00061):

- `task.<name>`: one state.
  - `ok`: the last run succeeded and finished within the task's period plus one
    hour.
  - `failed`: the last run failed.
  - `overdue`: the last run succeeded, but it finished longer ago than the
    task's period plus one hour. The runner is not running the task.
  - `never`: no run is recorded.
  - `unknown`: the run records could not be read. The failure is logged.
- `task.<name>.last_success`: the end time of the last successful run, RFC 3339
  in UTC, absent when there has been none.

A task's period is its fixed interval, or 24 hours for a daily schedule.

`backup` and `backup_last_success` keep their keys and meaning, so existing
monitors keep working; the backup task also appears among the tasks.

Values are states and timestamps only. A run's error text, summary and counts
stay on the Deployment page and in the logs.

`/healthz` keeps answering `200` while a task is failed or overdue, and
`status` stays `ok`. The body carries the state, because a non-200 would also
mark the container unhealthy for anything watching it.

### Push is removed

The runner no longer calls Uptime Kuma, and the Deployment page has no push URL
field. Setting up the monitors, one per task matching on `task.<name>`, is a
deployment task for the lab and is not configured in gobbler. The saved push
URLs are deleted by a migration, so no token outlives the feature.

## Consequences

This amends [ADR-00061](00061-maintenance-tasks.md), which ruled the push, and
[ADR-00057](00057-integration-settings-in-the-database.md), which listed the
push URLs as integration secrets. Integration secrets are again mail, LLM and
the YouTube Data API key.

A freshly deployed task reports `never` until it first runs, so a monitor on a
daily task alerts for up to a day after a deploy. That is the same condition the
backup already shows today.

`/healthz` is public, so anyone who can reach it sees which tasks exist and when
they last succeeded. That is low-sensitivity and carries no error text.

**Obligations:**

1. `/healthz` returns `task.<name>` and `task.<name>.last_success` for every
   registered task, and a test table covers `ok`, `failed`, `overdue`, `never`
   and `unknown`, for a daily and an interval schedule, including a run due
   inside the grace hour.
2. A test shows `/healthz` answers `200` with `status` `ok` while a task is
   `failed`.
3. The runner's push client, its options and tests, and the Deployment page's
   Uptime Kuma push URL field are removed, and no `kuma` reference remains in
   non-test code.
4. A migration deletes the saved Uptime Kuma push URLs from the integration
   secrets.
5. `docs/operations.md`'s Uptime Kuma section describes polling `/healthz` with
   a monitor per task, in place of the push steps, and `docs/design.md` drops
   the push URLs from its integration-settings paragraph.
6. ADR-00061 and ADR-00057 each carry an amendment note pointing here, and
   `README.md`'s index marks them amended by 00063.

// Package settings is the operator's deployment page, at /operator/settings
// (ADR-00018): the state of the nightly backup, a
// "back up now" action that runs the same job, and the entries the
// unauthenticated health check reports about it (ADR-00010); the integration
// settings (ADR-00057); and the maintenance tasks with their runs, Run now and
// Uptime Kuma push URLs (ADR-00061). It depends on the backup job through the
// small Backup interface and on the maintenance runner through Maintenance,
// and imports no other web feature package (ADR-00012). It is mounted from
// internal/web.
package settings

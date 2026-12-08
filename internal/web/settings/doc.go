// Package settings is the operator's deployment page, at /operator/settings
// (ADR-00018): the Features panel, which says what is on and holds the
// sign-up switch (ADR-00060); the integration settings, one tab each
// (ADR-00057); and the maintenance tasks with their runs and Run now
// (ADR-00061), the backup's tab also saying where snapshots go and the latest
// backup's error. It also builds the entries the unauthenticated health check
// reports about the backup (ADR-00010) and each task (ADR-00063). It reads the
// backup's status through the small BackupReader interface and the
// maintenance runner through Maintenance, and imports no other web feature
// package (ADR-00012). It is mounted from internal/web.
package settings

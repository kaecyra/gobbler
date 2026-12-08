// Package settings is the operator's deployment page, at /operator/settings
// (ADR-00018): where backups go and the latest backup's error, and the entries
// the unauthenticated health check reports about the backup (ADR-00010); the
// integration settings (ADR-00057); and the maintenance tasks with their runs
// and Run now (ADR-00061), the backup's among them. The health check also
// reports each task (ADR-00063). It reads the backup's status through the
// small BackupReader interface and the maintenance runner through Maintenance,
// and imports no other web feature package (ADR-00012). It is mounted from
// internal/web.
package settings

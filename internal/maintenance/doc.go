// Package maintenance runs the deployment's recurring maintenance tasks inside
// `gobbler serve` (ADR-00061). A Task has a stable name, a Schedule (daily at
// HH:MM in the container's time zone, or every fixed interval) and a run
// function that returns a summary and named counts, or an error.
//
// The Runner runs one task at a time: a task that is due while another runs
// waits its turn, and a task never overlaps itself. Every run is a row in
// maintenance_runs, written by the Store, and rows older than RetainRuns are
// deleted after each run. Every run logs a start and an end line. After each
// run the Runner pushes the outcome to the task's Uptime Kuma push monitor
// when one is set; the push URL holds a token, so it is an integration secret
// (ADR-00057) kept under KumaIntegration. The SQL is in queries/, generated
// into maintenancedb (ADR-00014).
package maintenance

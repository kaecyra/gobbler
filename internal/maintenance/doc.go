// Package maintenance runs the deployment's recurring maintenance tasks inside
// `gobbler serve` (ADR-00061). A Task has a stable name, a Schedule (daily at
// HH:MM in the container's time zone, or every fixed interval) and a run
// function that returns a summary and named counts, or an error.
//
// The Runner runs one task at a time: a task that is due while another runs
// waits its turn, and a task never overlaps itself. Every run is a row in
// maintenance_runs, written by the Store, and rows older than RetainRuns are
// deleted after each run. Every run logs a start and an end line. Health says
// whether each task is ok, failed, overdue or has never run, for the health
// check that monitoring polls (ADR-00063). The SQL is in queries/, generated
// into maintenancedb (ADR-00014).
package maintenance

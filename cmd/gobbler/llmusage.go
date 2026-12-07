package main

import (
	"github.com/kaecyra/gobbler/internal/llmusage"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// priceSyncTask syncs the model prices from OpenRouter at start-up and then
// once a day (ADR-00058). A sync that fails, or that had no model to price
// yet, runs again an hour later, as the hourly check before the runner did, so
// a newly chosen model is priced within the hour; Sync now on the usage page
// runs this same task.
func priceSyncTask(s *llmusage.Syncer) (maintenance.Task, error) {
	every, err := maintenance.Every(llmusage.SyncEvery)
	if err != nil {
		return maintenance.Task{}, err
	}
	return maintenance.Task{
		Name: llmusage.TaskName, Label: "LLM price sync", Schedule: every,
		RetryAfter: llmusage.SyncRetryAfter, Run: s.Run,
	}, nil
}

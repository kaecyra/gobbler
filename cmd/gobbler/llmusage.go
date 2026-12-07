package main

import (
	"github.com/kaecyra/gobbler/internal/llmusage"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// priceSyncTask syncs the model prices from OpenRouter at start-up and then
// once a day (ADR-00058). A failed sync is recorded and the prices stay as
// they were until the next run, or until the operator syncs now on the usage
// page, which runs this same task.
func priceSyncTask(s *llmusage.Syncer) (maintenance.Task, error) {
	every, err := maintenance.Every(llmusage.SyncEvery)
	if err != nil {
		return maintenance.Task{}, err
	}
	return maintenance.Task{Name: llmusage.TaskName, Schedule: every, Run: s.Run}, nil
}

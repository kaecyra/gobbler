package maintenance

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

// Task is one recurring piece of maintenance.
type Task struct {
	// Name is stable: it keys the task's runs, its Run now address and its
	// Uptime Kuma push URL. Lowercase letters, digits and single hyphens.
	Name string
	// Label is the task as a person reads it, such as "Backup"; empty shows
	// Name.
	Label    string
	Schedule Schedule
	// RetryAfterFailure, when positive, is how soon a failed run is tried
	// again, instead of at the next scheduled time when that is later.
	RetryAfterFailure time.Duration
	// Run does the work. It returns a short summary and named counts, or an
	// error, which records the run as failed. It must stop when ctx ends.
	Run func(ctx context.Context) (Result, error)
}

// Result is what a successful run reports.
type Result struct {
	// Summary is one short line, such as "filled 12 densities".
	Summary string
	// Counts are named numbers, such as {"filled": 12}; nil for none.
	Counts map[string]int64
}

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func (t Task) validate() error {
	if !namePattern.MatchString(t.Name) {
		return fmt.Errorf("task name %q: want lowercase letters, digits and single hyphens", t.Name)
	}
	if err := t.Schedule.valid(); err != nil {
		return fmt.Errorf("task %s: %w", t.Name, err)
	}
	if t.Run == nil {
		return fmt.Errorf("task %s: no run function", t.Name)
	}
	if t.RetryAfterFailure < 0 {
		return fmt.Errorf("task %s: retry after failure %s is negative", t.Name, t.RetryAfterFailure)
	}
	return nil
}

func (t Task) label() string {
	if t.Label == "" {
		return t.Name
	}
	return t.Label
}

package maintenance

import (
	"errors"
	"fmt"
	"time"
)

// Schedule says when a task is due: daily at a time of day in the location of
// the clock's times (the container's time zone), or every fixed interval.
// Build one with Daily or Every; the zero Schedule is invalid.
type Schedule struct {
	// hour and minute are the time of day of a daily schedule.
	hour, minute int
	// every is the interval of an interval schedule; zero for a daily one.
	every time.Duration
	daily bool
}

// Daily is a schedule that is due once a day at hhmm, "HH:MM" on the 24-hour
// clock.
func Daily(hhmm string) (Schedule, error) {
	tod, err := time.Parse("15:04", hhmm)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid schedule %q (want HH:MM, 24-hour): %w", hhmm, err)
	}
	return Schedule{hour: tod.Hour(), minute: tod.Minute(), daily: true}, nil
}

// Every is a schedule that is due at start-up and then every d after the end
// of the previous run. d must be positive.
func Every(d time.Duration) (Schedule, error) {
	if d <= 0 {
		return Schedule{}, fmt.Errorf("invalid schedule: interval %s is not positive", d)
	}
	return Schedule{every: d}, nil
}

func (s Schedule) valid() error {
	if !s.daily && s.every <= 0 {
		return errors.New("no schedule: build one with Daily or Every")
	}
	return nil
}

// period is how often the schedule runs the task: 24 hours for a daily one.
func (s Schedule) period() time.Duration {
	if s.daily {
		return 24 * time.Hour
	}
	return s.every
}

// first is when the task is first due, for a runner started at now. An
// interval task is due at once, as the sweeps were before the runner; a daily
// task waits for its time of day, as the backup did.
func (s Schedule) first(now time.Time) time.Time {
	if s.daily {
		return s.next(now)
	}
	return now
}

// next is when the task is due again after a run that ended at now: the first
// occurrence of the time of day strictly after now, or now plus the interval.
func (s Schedule) next(now time.Time) time.Time {
	if !s.daily {
		return now.Add(s.every)
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), s.hour, s.minute, 0, 0, now.Location())
	if !at.After(now) {
		at = time.Date(now.Year(), now.Month(), now.Day()+1, s.hour, s.minute, 0, 0, now.Location())
	}
	return at
}

// String is the schedule as the Deployment page shows it: "Daily at 03:00",
// "Every hour", "Every 15 minutes".
func (s Schedule) String() string {
	if s.daily {
		return fmt.Sprintf("Daily at %02d:%02d", s.hour, s.minute)
	}
	switch d := s.every; {
	case d == time.Hour:
		return "Every hour"
	case d%time.Hour == 0:
		return fmt.Sprintf("Every %d hours", d/time.Hour)
	case d == time.Minute:
		return "Every minute"
	case d%time.Minute == 0:
		return fmt.Sprintf("Every %d minutes", d/time.Minute)
	default:
		return "Every " + d.String()
	}
}

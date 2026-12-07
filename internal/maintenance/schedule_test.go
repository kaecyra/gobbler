package maintenance

import (
	"testing"
	"time"
)

func at(h, m int) time.Time { return time.Date(2026, 3, 9, h, m, 0, 0, time.UTC) }

func TestDailyNext(t *testing.T) {
	s, err := Daily("03:30")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{"before today's time", at(1, 0), at(3, 30)},
		{"after today's time", at(5, 0), at(3, 30).AddDate(0, 0, 1)},
		{"exactly at the time waits a day", at(3, 30), at(3, 30).AddDate(0, 0, 1)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := s.next(tc.now); !got.Equal(tc.want) {
				t.Fatalf("next = %v, want %v", got, tc.want)
			}
			if got := s.first(tc.now); !got.Equal(tc.want) {
				t.Fatalf("first = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEveryIsDueAtOnceThenAfterTheInterval(t *testing.T) {
	s, err := Every(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.first(at(1, 0)); !got.Equal(at(1, 0)) {
		t.Fatalf("first = %v, want now", got)
	}
	if got := s.next(at(1, 5)); !got.Equal(at(2, 5)) {
		t.Fatalf("next = %v, want an hour after the run ended", got)
	}
}

func TestScheduleErrors(t *testing.T) {
	for _, hhmm := range []string{"25:00", "3:30pm", ""} {
		if _, err := Daily(hhmm); err == nil {
			t.Errorf("Daily(%q): want error", hhmm)
		}
	}
	for _, d := range []time.Duration{0, -time.Second} {
		if _, err := Every(d); err == nil {
			t.Errorf("Every(%s): want error", d)
		}
	}
	if err := (Schedule{}).valid(); err == nil {
		t.Error("zero schedule: want error")
	}
}

func TestScheduleString(t *testing.T) {
	daily, err := Daily("03:05")
	if err != nil {
		t.Fatal(err)
	}
	every := func(d time.Duration) Schedule {
		s, err := Every(d)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	tests := []struct {
		s    Schedule
		want string
	}{
		{daily, "Daily at 03:05"},
		{every(time.Hour), "Every hour"},
		{every(6 * time.Hour), "Every 6 hours"},
		{every(time.Minute), "Every minute"},
		{every(15 * time.Minute), "Every 15 minutes"},
		{every(90 * time.Second), "Every 1m30s"},
	}
	for _, tc := range tests {
		if got := tc.s.String(); got != tc.want {
			t.Errorf("String = %q, want %q", got, tc.want)
		}
	}
}

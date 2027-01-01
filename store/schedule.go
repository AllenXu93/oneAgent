package store

import (
	"context"
	"errors"
	"strings"
	"time"
	_ "time/tzdata"
)

var ErrScheduleNotFound = errors.New("schedule not found")

const ScheduleGrace = 15 * time.Minute

// ScheduleRequest and ScheduleReply carry a single operation over the desktop socket.
// The gateway remains the sole owner of rules and dispatch history.
type ScheduleRequest struct {
	Action string    `json:"action"`
	ID     string    `json:"id,omitempty"`
	Rule   *Schedule `json:"rule,omitempty"`
}
type ScheduleReply struct {
	Rules []Schedule    `json:"rules,omitempty"`
	Rule  Schedule      `json:"rule,omitempty"`
	Runs  []ScheduleRun `json:"runs,omitempty"`
}

type Schedule struct {
	ID        string     `json:"id"`
	Owner     string     `json:"-"`
	Name      string     `json:"name"`
	Machine   string     `json:"machine"`
	Session   string     `json:"session,omitempty"`
	Workspace string     `json:"workspace,omitempty"`
	Engine    string     `json:"engine,omitempty"`
	Prompt    string     `json:"prompt"`
	Repeat    string     `json:"repeat"`
	Zone      string     `json:"zone"`
	StartsAt  time.Time  `json:"starts_at"`
	NextAt    *time.Time `json:"next_at,omitempty"`
	Paused    bool       `json:"paused"`
	Deleted   bool       `json:"-"`
}

type ScheduleRun struct {
	ScheduledAt time.Time `json:"scheduled_at"`
	State       string    `json:"state"`
	Detail      string    `json:"detail,omitempty"`
	Result      string    `json:"result,omitempty"`
}

// Prepare validates the clock and recurrence. Weekly and daily rules retain
// their original wall-clock time through daylight saving changes.
func (s *Schedule) Prepare(now time.Time) error {
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" || len(s.Name) > 120 || strings.TrimSpace(s.Prompt) == "" || len(s.Prompt) > 20000 {
		return errors.New("name and prompt are required (up to 120 and 20000 bytes)")
	}
	switch s.Repeat {
	case "once", "daily", "weekly":
	default:
		return errors.New("repeat must be once, daily or weekly")
	}
	if s.Zone == "" || s.Zone == "Local" {
		return errors.New("an IANA time zone is required")
	}
	if _, err := time.LoadLocation(s.Zone); err != nil {
		return errors.New("invalid IANA time zone")
	}
	if s.StartsAt.Before(now) || s.StartsAt.After(now.AddDate(5, 0, 0)) {
		return errors.New("starts_at must be in the next five years")
	}
	next := s.StartsAt.UTC()
	s.NextAt = &next
	return nil
}

// After returns the next occurrence strictly after now from the original rule.
func (s Schedule) After(now time.Time) *time.Time {
	if s.StartsAt.After(now) {
		next := s.StartsAt.UTC()
		return &next
	}
	if s.Repeat == "once" {
		return nil
	}
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		return nil
	}
	start, current := s.StartsAt.In(loc), now.In(loc)
	year, month, day := current.Date()
	step := 1
	if s.Repeat == "weekly" {
		step = 7
		day += (int(start.Weekday()) - int(current.Weekday()) + 7) % 7
	}
	matchingTime := func(day int) time.Time {
		want := time.Date(year, month, day, start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), time.UTC)
		got := time.Date(year, month, day, start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), loc)
		local := time.Date(got.Year(), got.Month(), got.Day(), got.Hour(), got.Minute(), got.Second(), got.Nanosecond(), time.UTC)
		// Some zones resolve a missing wall time to the earlier side of the
		// clock change. Shift by the actual gap, which can be under an hour.
		if gap := want.Sub(local); gap > 0 {
			return got.Add(gap)
		}
		return got
	}
	candidate := matchingTime(day)
	if !candidate.After(now) {
		candidate = matchingTime(day + step)
	}
	next := candidate.UTC()
	return &next
}

type ScheduleStore interface {
	CreateSchedule(context.Context, Schedule) error
	ListSchedules(ctx context.Context, owner string) ([]Schedule, error)
	ChangeSchedule(ctx context.Context, owner, id, action string, allowed []string, now time.Time) (Schedule, error)
	ScheduleRuns(ctx context.Context, owner, id string, allowed []string, now time.Time) ([]ScheduleRun, error)
	DispatchSchedules(ctx context.Context, allowed, owners []string, now time.Time) error
}

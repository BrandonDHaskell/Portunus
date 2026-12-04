// Package schedule holds a door grant's weekly schedule and decides whether
// it is open at a given instant. It is pure logic: no storage, no transport.
package schedule

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// MinutesPerDay bounds a start time (0 to MinutesPerDay-1) and a duration
// (1 to MinutesPerDay).
const MinutesPerDay = 1440

// DayNames are the days in ISO 8601 week order, Monday first. A day's index
// in Schedule.Days is its position here (Monday = 0).
var DayNames = [7]string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// ErrInvalid is returned by Validate for a start or duration out of range.
var ErrInvalid = errors.New("invalid schedule")

// Day is one day's window. A day that is on but lacks a start or a duration
// opens nothing. The start and duration are kept while the day is off, so
// turning it back on restores them.
type Day struct {
	On              bool
	StartMinute     *int // minutes after local midnight, 0 to 1439
	DurationMinutes *int // 1 to 1440
}

// usable reports whether the day opens a window.
func (d Day) usable() bool {
	return d.On && d.StartMinute != nil && d.DurationMinutes != nil
}

// Schedule is a door grant's weekly schedule. When Applies is false the
// schedule is ignored and the grant is open at all times.
type Schedule struct {
	Applies bool
	Days    [7]Day // ISO order: Monday = 0 ... Sunday = 6
}

// Validate checks every stored start and duration, on or off.
func (s Schedule) Validate() error {
	for i, d := range s.Days {
		if d.StartMinute != nil && (*d.StartMinute < 0 || *d.StartMinute >= MinutesPerDay) {
			return fmt.Errorf("%w: %s start must be 00:00 to 23:59", ErrInvalid, DayNames[i])
		}
		if d.DurationMinutes != nil && (*d.DurationMinutes < 1 || *d.DurationMinutes > MinutesPerDay) {
			return fmt.Errorf("%w: %s duration must be 1 to %d minutes", ErrInvalid, DayNames[i], MinutesPerDay)
		}
	}
	return nil
}

// Result is what a schedule says about one instant.
type Result int

const (
	// Open: the schedule does not apply, or a window covers the instant.
	Open Result = iota
	// Empty: the schedule applies but no day opens a window, so the grant
	// never opens.
	Empty
	// Closed: the schedule has windows, and none covers the instant.
	Closed
)

// Check decides whether the schedule is open at t, reading the schedule's
// days and times in loc.
//
// Each usable day opens one window, [start, start+duration), that belongs to
// the day it starts on: Monday 22:00 for 480 minutes covers Monday 22:00 to
// Tuesday 06:00 whatever Tuesday's own setting. The duration counts elapsed
// minutes, so across a daylight saving change the window keeps its length
// and its end moves on the wall clock. A start time a spring-forward change
// skips is normalized by time.Date (02:30 in a 02:00 to 03:00 gap opens at
// 03:30).
func (s Schedule) Check(t time.Time, loc *time.Location) Result {
	if !s.Applies {
		return Open
	}
	opens := false
	for _, d := range s.Days {
		if d.usable() {
			opens = true
			break
		}
	}
	if !opens {
		return Empty
	}
	local := t.In(loc)
	// A window lasts at most 1440 elapsed minutes, so only a window that
	// starts today or yesterday can cover t.
	for back := 0; back <= 1; back++ {
		day := local.AddDate(0, 0, -back)
		d := s.Days[isoIndex(day.Weekday())]
		if !d.usable() {
			continue
		}
		y, m, dd := day.Date()
		start := time.Date(y, m, dd, *d.StartMinute/60, *d.StartMinute%60, 0, 0, loc)
		end := start.Add(time.Duration(*d.DurationMinutes) * time.Minute)
		if !t.Before(start) && t.Before(end) {
			return Open
		}
	}
	return Closed
}

// isoIndex maps a time.Weekday (Sunday = 0) to ISO order (Monday = 0).
func isoIndex(w time.Weekday) int {
	return (int(w) + 6) % 7
}

// String summarizes the schedule for people: "24/7" when it does not apply,
// "No access" when it applies with no window, otherwise each window, e.g.
// "Mon 08:00-18:00, Mon 22:00-06:00 (+1 day)". Times are wall-clock times on
// the window's start day.
func (s Schedule) String() string {
	if !s.Applies {
		return "24/7"
	}
	var parts []string
	for i, d := range s.Days {
		if !d.usable() {
			continue
		}
		end := *d.StartMinute + *d.DurationMinutes
		p := fmt.Sprintf("%s %s-%s", dayLabels[i], clock(*d.StartMinute), clock(end%MinutesPerDay))
		if end > MinutesPerDay {
			p += " (+1 day)"
		} else if end == MinutesPerDay && *d.StartMinute == 0 {
			p = dayLabels[i] + " all day"
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return "No access"
	}
	return strings.Join(parts, ", ")
}

var dayLabels = [7]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

// clock formats minutes after midnight as HH:MM.
func clock(m int) string {
	return fmt.Sprintf("%02d:%02d", m/60, m%60)
}

// Clock formats minutes after midnight as ISO 8601 HH:MM.
func Clock(m int) string { return clock(m) }

// ParseClock parses an ISO 8601 HH:MM time into minutes after midnight.
func ParseClock(v string) (int, error) {
	t, err := time.Parse("15:04", v)
	if err != nil || len(v) != 5 {
		return 0, fmt.Errorf("%w: time %q must be HH:MM", ErrInvalid, v)
	}
	return t.Hour()*60 + t.Minute(), nil
}

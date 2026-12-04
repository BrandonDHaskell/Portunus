package httpapi

import (
	"fmt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// scheduleFromAPI turns an API schedule into the domain schedule. nil means
// none: open at all hours. An unknown day key or a malformed time is an
// error, never ignored, so a typo cannot widen access.
func scheduleFromAPI(in *types.Schedule) (schedule.Schedule, error) {
	var out schedule.Schedule
	if in == nil {
		return out, nil
	}
	out.Applies = in.Applies
	index := map[string]int{}
	for i, name := range schedule.DayNames {
		index[name] = i
	}
	for name, d := range in.Days {
		i, ok := index[name]
		if !ok {
			return out, fmt.Errorf("%w: unknown day %q (use mon to sun)", schedule.ErrInvalid, name)
		}
		day := schedule.Day{On: d.On, DurationMinutes: d.DurationMinutes}
		if d.Start != "" {
			m, err := schedule.ParseClock(d.Start)
			if err != nil {
				return out, err
			}
			day.StartMinute = &m
		}
		out.Days[i] = day
	}
	return out, out.Validate()
}

// scheduleToAPI is the response form of a schedule: every day that has any
// setting, its derived end, and a summary.
func scheduleToAPI(s schedule.Schedule) types.Schedule {
	out := types.Schedule{Applies: s.Applies, Summary: s.String()}
	for i, d := range s.Days {
		if !d.On && d.StartMinute == nil && d.DurationMinutes == nil {
			continue
		}
		day := types.ScheduleDay{On: d.On, DurationMinutes: d.DurationMinutes}
		if d.StartMinute != nil {
			day.Start = schedule.Clock(*d.StartMinute)
			if d.DurationMinutes != nil {
				day.End = schedule.Clock((*d.StartMinute + *d.DurationMinutes) % schedule.MinutesPerDay)
			}
		}
		if out.Days == nil {
			out.Days = map[string]types.ScheduleDay{}
		}
		out.Days[schedule.DayNames[i]] = day
	}
	return out
}

package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

// UIScheduleDay is one row of the grant schedule editor.
type UIScheduleDay struct {
	Name     string // form field prefix: mon ... sun
	Label    string
	On       bool
	Start    string // HH:MM, or "" when unset
	Duration string // minutes, or "" when unset
	End      string // derived HH:MM, shown read-only
}

var dayFullNames = [7]string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}

// handleUIGrantSchedule serves the schedule editor for one active grant.
func (s *Server) handleUIGrantSchedule(w http.ResponseWriter, r *http.Request) {
	doorID, credentialID := r.PathValue("door_id"), r.PathValue("credential_id")
	rec, err := s.doorGrantService.ActiveGrant(r.Context(), credentialID, doorID)
	if err != nil {
		if errors.Is(err, service.ErrAuthorizationNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui grant schedule %s/%s: %v", doorID, credentialID, err)
		flashRedirect(w, r, "/admin/ui/doors/"+doorID, "Failed to load the grant.", "error")
		return
	}
	d := newUIPageData(r, "doors")
	info := doorGrantRecordToInfo(rec)
	d.Grant = &info
	for i, day := range rec.Schedule.Days {
		row := UIScheduleDay{Name: schedule.DayNames[i], Label: dayFullNames[i], On: day.On}
		if day.StartMinute != nil {
			row.Start = schedule.Clock(*day.StartMinute)
		}
		if day.DurationMinutes != nil {
			row.Duration = strconv.Itoa(*day.DurationMinutes)
			if day.StartMinute != nil {
				row.End = schedule.Clock((*day.StartMinute + *day.DurationMinutes) % schedule.MinutesPerDay)
			}
		}
		d.ScheduleDays = append(d.ScheduleDays, row)
	}
	render.render(w, "door_grant_schedule", d)
}

// handleUIGrantScheduleSave saves the schedule editor's form.
func (s *Server) handleUIGrantScheduleSave(w http.ResponseWriter, r *http.Request) {
	doorID, credentialID := r.PathValue("door_id"), r.PathValue("credential_id")
	page := "/admin/ui/doors/" + doorID + "/grants/" + credentialID + "/schedule"
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, page, "Invalid form submission.", "error")
		return
	}
	sched, err := scheduleFromForm(r)
	if err != nil {
		msg := err.Error()
		flashRedirect(w, r, page, strings.ToUpper(msg[:1])+msg[1:]+".", "error")
		return
	}
	if err := s.doorGrantService.SetSchedule(r.Context(), grantActorFrom(r), credentialID, doorID, sched); err != nil {
		if errors.Is(err, service.ErrAuthorizationNotFound) {
			http.NotFound(w, r)
			return
		}
		flashRedirect(w, r, page, s.grantErrorMessage("set grant schedule", err), "error")
		return
	}
	flashRedirect(w, r, "/admin/ui/doors/"+doorID, "Schedule saved: "+sched.String()+".", "success")
}

// scheduleFromForm reads the editor: "applies", then per day "<day>_on",
// "<day>_start" (HH:MM) and "<day>_duration" (minutes). Blank fields are
// unset; a malformed one is an error, never ignored.
func scheduleFromForm(r *http.Request) (schedule.Schedule, error) {
	sched := schedule.Schedule{Applies: r.FormValue("applies") == "1"}
	for i, name := range schedule.DayNames {
		day := schedule.Day{On: r.FormValue(name+"_on") == "1"}
		if v := strings.TrimSpace(r.FormValue(name + "_start")); v != "" {
			m, err := schedule.ParseClock(v)
			if err != nil {
				return sched, errors.New(dayFullNames[i] + ": start must be a time, HH:MM")
			}
			day.StartMinute = &m
		}
		if v := strings.TrimSpace(r.FormValue(name + "_duration")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return sched, errors.New(dayFullNames[i] + ": duration must be a number of minutes")
			}
			day.DurationMinutes = &n
		}
		sched.Days[i] = day
	}
	if err := sched.Validate(); err != nil {
		return sched, errors.New("check the schedule: start times run 00:00 to 23:59 and durations 1 to 1440 minutes")
	}
	return sched, nil
}

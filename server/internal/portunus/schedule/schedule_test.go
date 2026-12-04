package schedule

import (
	"errors"
	"testing"
	"time"
)

func ip(n int) *int { return &n }

// window turns one day on with a start ("HH:MM" as minutes) and duration.
func window(s *Schedule, day, start, dur int) {
	s.Days[day] = Day{On: true, StartMinute: ip(start), DurationMinutes: ip(dur)}
}

const (
	mon = iota
	tue
	wed
	thu
	fri
	sat
	sun
)

func at(t *testing.T, loc *time.Location, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCheck(t *testing.T) {
	utc := time.UTC
	// 2026-12-07 is a Monday.
	if w := at(t, utc, "2026-12-07 00:00").Weekday(); w != time.Monday {
		t.Fatalf("fixture date is a %s", w)
	}

	weekday := Schedule{Applies: true}
	window(&weekday, mon, 8*60, 600) // Monday 08:00 to 18:00
	window(&weekday, sat, 10*60, 240)

	overnight := Schedule{Applies: true}
	window(&overnight, mon, 22*60, 480) // Monday 22:00 to Tuesday 06:00
	window(&overnight, sun, 23*60, 120) // Sunday 23:00 to Monday 01:00

	wholeDay := Schedule{Applies: true}
	window(&wholeDay, wed, 0, MinutesPerDay)

	off := Schedule{Applies: true}
	off.Days[mon] = Day{On: false, StartMinute: ip(0), DurationMinutes: ip(MinutesPerDay)}

	noStart := Schedule{Applies: true}
	noStart.Days[mon] = Day{On: true, DurationMinutes: ip(60)}

	noDuration := Schedule{Applies: true}
	noDuration.Days[mon] = Day{On: true, StartMinute: ip(60)}

	ignored := off
	ignored.Applies = false

	cases := []struct {
		name string
		s    Schedule
		at   string
		want Result
	}{
		{"not applying is 24/7", Schedule{}, "2026-12-08 03:00", Open},
		{"not applying ignores the days", ignored, "2026-12-08 03:00", Open},
		{"applies with no day on", Schedule{Applies: true}, "2026-12-07 09:00", Empty},
		{"a day off opens nothing", off, "2026-12-07 09:00", Empty},
		{"a day on without a start opens nothing", noStart, "2026-12-07 00:30", Empty},
		{"a day on without a duration opens nothing", noDuration, "2026-12-07 01:30", Empty},

		{"before the window", weekday, "2026-12-07 07:59", Closed},
		{"at the start", weekday, "2026-12-07 08:00", Open},
		{"inside", weekday, "2026-12-07 17:59", Open},
		{"at the end (exclusive)", weekday, "2026-12-07 18:00", Closed},
		{"a day that is off", weekday, "2026-12-08 09:00", Closed},
		{"another day's own window", weekday, "2026-12-12 13:59", Open},
		{"another day's own window ends", weekday, "2026-12-12 14:00", Closed},

		{"overnight, before it starts", overnight, "2026-12-07 21:59", Closed},
		{"overnight, after midnight", overnight, "2026-12-08 05:59", Open},
		{"overnight, at its end", overnight, "2026-12-08 06:00", Closed},
		{"Sunday's window runs into Monday", overnight, "2026-12-07 00:59", Open},
		{"Sunday's window ends Monday", overnight, "2026-12-07 01:00", Closed},

		{"a whole day, first minute", wholeDay, "2026-12-09 00:00", Open},
		{"a whole day, last minute", wholeDay, "2026-12-09 23:59", Open},
		{"a whole day ends at midnight", wholeDay, "2026-12-10 00:00", Closed},
	}
	for _, tc := range cases {
		if got := tc.s.Check(at(t, utc, tc.at), utc); got != tc.want {
			t.Errorf("%s: Check(%s) = %d, want %d", tc.name, tc.at, got, tc.want)
		}
	}
}

// Days and times are read in the site's zone, not UTC.
func TestCheck_SiteZone(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	s := Schedule{Applies: true}
	window(&s, mon, 18*60, 120) // Monday 18:00 to 20:00 Pacific

	// Monday 19:00 PST is Tuesday 03:00 UTC.
	if got := s.Check(time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC), la); got != Open {
		t.Errorf("Monday evening Pacific: %d, want Open", got)
	}
	// The same instant read in UTC is Tuesday, which is off.
	if got := s.Check(time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC), time.UTC); got != Closed {
		t.Errorf("same instant in UTC: %d, want Closed", got)
	}
}

// A window keeps its length in elapsed minutes across a daylight saving
// change, so its wall-clock end moves.
func TestCheck_DaylightSaving(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}

	// Spring forward, Sunday 2026-03-08: 02:00 PST jumps to 03:00 PDT.
	spring := Schedule{Applies: true}
	window(&spring, sun, 60, 120) // 01:00 PST plus two hours ends 04:00 PDT
	if got := spring.Check(at(t, la, "2026-03-08 03:59"), la); got != Open {
		t.Errorf("spring forward, 03:59 PDT: %d, want Open", got)
	}
	if got := spring.Check(at(t, la, "2026-03-08 04:00"), la); got != Closed {
		t.Errorf("spring forward, 04:00 PDT: %d, want Closed", got)
	}

	// Fall back, Sunday 2026-11-01: 02:00 PDT returns to 01:00 PST.
	fall := Schedule{Applies: true}
	window(&fall, sun, 0, 180)                                       // 00:00 PDT plus three hours ends 02:00 PST
	firstOneThirty := time.Date(2026, 11, 1, 8, 30, 0, 0, time.UTC)  // 01:30 PDT
	secondOneThirty := time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC) // 01:30 PST
	twoPST := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)          // 02:00 PST
	for name, tc := range map[string]struct {
		t    time.Time
		want Result
	}{
		"fall back, first 01:30":  {firstOneThirty, Open},
		"fall back, second 01:30": {secondOneThirty, Open},
		"fall back, 02:00 PST":    {twoPST, Closed},
	} {
		if got := fall.Check(tc.t, la); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

func TestValidate(t *testing.T) {
	good := Schedule{Applies: true}
	window(&good, mon, 0, 1)
	window(&good, sun, MinutesPerDay-1, MinutesPerDay)
	if err := good.Validate(); err != nil {
		t.Errorf("valid schedule: %v", err)
	}
	for name, d := range map[string]Day{
		"negative start":   {StartMinute: ip(-1)},
		"start past 23:59": {StartMinute: ip(MinutesPerDay)},
		"zero duration":    {DurationMinutes: ip(0)},
		"over a day":       {DurationMinutes: ip(MinutesPerDay + 1)},
	} {
		s := Schedule{}
		s.Days[tue] = d // checked even while the day is off
		if err := s.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

func TestString(t *testing.T) {
	s := Schedule{Applies: true}
	window(&s, mon, 8*60, 600)
	window(&s, tue, 22*60, 480)
	window(&s, wed, 0, MinutesPerDay)
	window(&s, thu, 23*60, 60)
	s.Days[fri] = Day{On: true, StartMinute: ip(60)} // no duration: not shown
	for name, tc := range map[string]struct {
		s    Schedule
		want string
	}{
		"not applying": {Schedule{}, "24/7"},
		"no window":    {Schedule{Applies: true}, "No access"},
		"windows":      {s, "Mon 08:00-18:00, Tue 22:00-06:00 (+1 day), Wed all day, Thu 23:00-00:00"},
	} {
		if got := tc.s.String(); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestParseClock(t *testing.T) {
	for in, want := range map[string]int{"00:00": 0, "08:05": 485, "23:59": 1439} {
		if got, err := ParseClock(in); err != nil || got != want {
			t.Errorf("ParseClock(%q) = %d, %v; want %d", in, got, err, want)
		}
		if Clock(want) != in {
			t.Errorf("Clock(%d) = %q, want %q", want, Clock(want), in)
		}
	}
	for _, bad := range []string{"", "8:05", "24:00", "12:60", "12:00:00", "noon"} {
		if _, err := ParseClock(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseClock(%q): %v, want ErrInvalid", bad, err)
		}
	}
}

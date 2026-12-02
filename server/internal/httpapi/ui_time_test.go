package httpapi

import (
	"testing"
	"time"
)

func TestRelativeTime(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		ago  time.Duration
		want string
	}{
		{0, "just now"},
		{59 * time.Second, "just now"},
		{time.Minute, "1 min ago"},
		{3*time.Minute + 30*time.Second, "3 min ago"},
		{59 * time.Minute, "59 min ago"},
		{time.Hour, "1 hour ago"},
		{23 * time.Hour, "23 hours ago"},
		{24 * time.Hour, "1 day ago"},
		{2*24*time.Hour + time.Hour, "2 days ago"},
		{29 * 24 * time.Hour, "29 days ago"},
		{30 * 24 * time.Hour, "2026-11-01"},
		{-90 * time.Minute, "in 1 hour"},
		{-3 * 24 * time.Hour, "in 3 days"},
		{-30 * time.Second, "just now"},
		{-400 * 24 * time.Hour, "2028-01-05"},
	}
	for _, tt := range tests {
		if got := relativeTime(now.Add(-tt.ago), now); got != tt.want {
			t.Errorf("relativeTime(now-%v) = %q, want %q", tt.ago, got, tt.want)
		}
	}
}

func TestRelTimeHTML(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := now.Add(-3 * time.Minute)
	want := `<time datetime="2026-12-01T11:57:00Z" title="2026-12-01 11:57:00 UTC">3 min ago</time>`
	if got := string(relTimeAt(at, now)); got != want {
		t.Errorf("time.Time: %s", got)
	}
	if got := string(relTimeAt(&at, now)); got != want {
		t.Errorf("*time.Time: %s", got)
	}
	// Displayed in UTC whatever the zone of the stored value.
	if got := string(relTimeAt(at.In(time.FixedZone("X", -5*3600)), now)); got != want {
		t.Errorf("non-UTC zone: %s", got)
	}
	var nilTime *time.Time
	for _, v := range []any{nilTime, time.Time{}} {
		if got := string(relTimeAt(v, now)); got != `<span class="text-muted">never</span>` {
			t.Errorf("%#v: %s", v, got)
		}
	}
	if got := string(relTimeAt("<b>", now)); got != "string &lt;b&gt;" {
		t.Errorf("wrong type not escaped: %s", got)
	}
	if got := string(relTimeAt("", now)); got != "string " {
		t.Errorf("empty wrong-type value shown as %q, want its type", got)
	}
}

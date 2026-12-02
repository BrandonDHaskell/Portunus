package httpapi

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseListQuery(t *testing.T) {
	day := func(s string) time.Time {
		v, err := time.Parse("2006-01-02T15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	access := []string{"granted", "denied"}
	tests := []struct {
		name    string
		query   string
		results []string
		want    listQuery
		wantErr bool
	}{
		{name: "defaults", query: "", want: listQuery{Limit: 50}},
		{name: "numeric cursor", query: "before=42", want: listQuery{Before: &pageCursor{Key: 42}, Limit: 50}},
		{name: "door ID tie", query: "before=17.back_door%2Fnorth",
			want: listQuery{Before: &pageCursor{Key: 17, Tie: "back_door/north"}, Limit: 50}},
		{name: "composite cursor", query: "before=1733000000000.0d6b-ff",
			want: listQuery{Before: &pageCursor{Key: 1733000000000, Tie: "0d6b-ff"}, Limit: 50}},
		{name: "limit", query: "limit=10", want: listQuery{Limit: 10}},
		{name: "limit capped", query: "limit=100000", want: listQuery{Limit: 200}},
		{name: "date range covers the until day", query: "since=2026-11-01&until=2026-11-30",
			want: listQuery{Limit: 50, Since: day("2026-11-01T00:00"), Until: day("2026-12-01T00:00")}},
		{name: "datetime-local", query: "since=2026-11-01T08:30", want: listQuery{Limit: 50, Since: day("2026-11-01T08:30")}},
		{name: "rfc3339 to utc", query: "until=2026-11-01T08:30:00-05:00", want: listQuery{Limit: 50, Until: day("2026-11-01T13:30")}},
		{name: "result", query: "result=denied", results: access, want: listQuery{Limit: 50, Result: "denied"}},
		{name: "unknown params ignored", query: "door=front&x=1", want: listQuery{Limit: 50}},

		{name: "cursor not a number", query: "before=abc", wantErr: true},
		{name: "negative cursor", query: "before=-1", wantErr: true},
		{name: "cursor tie with a control character", query: "before=1.x%1bz", wantErr: true},
		{name: "cursor tie too long", query: "before=1." + strings.Repeat("x", 129), wantErr: true},
		{name: "cursor empty tie", query: "before=1.", wantErr: true},
		{name: "zero limit", query: "limit=0", wantErr: true},
		{name: "bad limit", query: "limit=ten", wantErr: true},
		{name: "bad time", query: "since=yesterday", wantErr: true},
		{name: "inverted range", query: "since=2026-12-01&until=2026-11-01", wantErr: true},
		{name: "empty range", query: "since=2026-11-01T10:00&until=2026-11-01T10:00", wantErr: true},
		{name: "result not allowed", query: "result=success", results: access, wantErr: true},
		{name: "result with no allowed values", query: "result=denied", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q, err := url.ParseQuery(tt.query)
			if err != nil {
				t.Fatal(err)
			}
			got, err := parseListQuery(q, tt.results...)
			if tt.wantErr {
				var lqe *listQueryError
				if !errors.As(err, &lqe) {
					t.Fatalf("err = %v, want a listQueryError", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (got.Before == nil) != (tt.want.Before == nil) || (got.Before != nil && *got.Before != *tt.want.Before) {
				t.Errorf("Before = %v, want %v", got.Before, tt.want.Before)
			}
			if got.Limit != tt.want.Limit || !got.Since.Equal(tt.want.Since) || !got.Until.Equal(tt.want.Until) || got.Result != tt.want.Result {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPageCursorRoundTrip(t *testing.T) {
	for _, c := range []pageCursor{{Key: 7}, {Key: 1733000000000, Tie: "3f2c-9a"}} {
		got, err := parsePageCursor(c.String())
		if err != nil || got != c {
			t.Errorf("%v: got %v, %v", c, got, err)
		}
	}
}

func TestPageOf(t *testing.T) {
	ids := func(n int) []int64 {
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(100 - i) // newest first
		}
		return out
	}
	cur := func(id int64) pageCursor { return pageCursor{Key: id} }

	page, next := pageOf(ids(3), 3, cur) // exactly a page: no extra row fetched
	if len(page) != 3 || next != nil {
		t.Errorf("full last page: len %d, next %v", len(page), next)
	}
	page, next = pageOf(ids(4), 3, cur) // limit+1 rows: more exist
	if len(page) != 3 || next == nil || next.Key != 98 {
		t.Errorf("more pages: len %d, next %v (want cursor at the last shown row, 98)", len(page), next)
	}
	page, next = pageOf(ids(0), 3, cur)
	if len(page) != 0 || next != nil {
		t.Errorf("empty: len %d, next %v", len(page), next)
	}
}

func TestNextPageURL(t *testing.T) {
	u, _ := url.Parse("/admin/ui/access-events?door=front&result=denied&before=50")
	got := nextPageURL(u, &pageCursor{Key: 20})
	want := "/admin/ui/access-events?before=20&door=front&result=denied"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if nextPageURL(u, nil) != "" {
		t.Error("last page should have no next URL")
	}
}

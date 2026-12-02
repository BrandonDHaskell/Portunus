package httpapi

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// List pages show newest first and page with a keyset cursor, not an offset:
// the event tables only grow (nothing is ever deleted), so an offset gets
// slower with every page and shifts as new rows arrive.

const (
	defaultPageLimit = 50
	maxPageLimit     = 200
)

// pageCursor marks where a page ends; the next page holds only rows that
// sort strictly after it in newest-first order. Key is the descending sort
// key and Tie breaks equal keys:
//   - access events: Key = access_event_id, Tie empty (the id is unique);
//   - audit log:     Key = occurred_at_ms, Tie = id (a UUID, so not ordered
//     by insertion), queried as (occurred_at_ms, id) < (Key, Tie).
type pageCursor struct {
	Key int64
	Tie string
}

// maxTieLen bounds a cursor's tiebreak. The tiebreak is a row's ID (a UUID,
// a module ID, a door ID), and door IDs have no character rules, so any
// printable text is allowed: it only ever reaches SQL as a bound argument
// and a URL through url.Values encoding.
const maxTieLen = 128

func validTie(tie string) bool {
	if tie == "" || len(tie) > maxTieLen || !utf8.ValidString(tie) {
		return false
	}
	for _, r := range tie {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// String encodes the cursor for a ?before= value: "123" or "1733000000000.uuid".
func (c pageCursor) String() string {
	s := strconv.FormatInt(c.Key, 10)
	if c.Tie != "" {
		s += "." + c.Tie
	}
	return s
}

func parsePageCursor(s string) (pageCursor, error) {
	keyStr, tie, hasTie := strings.Cut(s, ".")
	key, err := strconv.ParseInt(keyStr, 10, 64)
	if err != nil || key < 0 {
		return pageCursor{}, errors.New("invalid page cursor")
	}
	if hasTie && !validTie(tie) {
		return pageCursor{}, errors.New("invalid page cursor")
	}
	return pageCursor{Key: key, Tie: tie}, nil
}

// listQuery holds the parameters every log and list page shares. Page
// specific filters (door, actor, ...) are read by the page's handler.
type listQuery struct {
	Before *pageCursor // nil: start at the newest row
	Limit  int
	// Since is inclusive and Until exclusive; a zero value is unbounded.
	Since, Until time.Time
	// Result is one of the values the caller allows, or "" for any.
	Result string
}

// listQueryError is a malformed parameter; handlers answer it with 400 and
// may show Error() to the user.
type listQueryError struct{ msg string }

func (e *listQueryError) Error() string { return e.msg }

func badParam(format string, args ...any) error {
	return &listQueryError{msg: fmt.Sprintf(format, args...)}
}

// parseListQuery reads before, limit, since, until and result. results lists
// the accepted result values ("granted", "denied" for access events; "success",
// "failure" for the audit log); with none, a result parameter is rejected.
//
// since and until take a date (2006-01-02, as an <input type="date"> sends),
// a minute (2006-01-02T15:04, as <input type="datetime-local"> sends) or
// RFC 3339. Values without a zone are UTC, the zone the UI displays. A date
// in until includes that whole day.
func parseListQuery(q url.Values, results ...string) (listQuery, error) {
	lq := listQuery{Limit: defaultPageLimit}

	if s := q.Get("before"); s != "" {
		c, err := parsePageCursor(s)
		if err != nil {
			return listQuery{}, badParam("before: %v", err)
		}
		lq.Before = &c
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return listQuery{}, badParam("limit must be a positive whole number")
		}
		lq.Limit = min(n, maxPageLimit)
	}

	var err error
	if lq.Since, err = parseTimeParam(q.Get("since"), false); err != nil {
		return listQuery{}, badParam("since: %v", err)
	}
	if lq.Until, err = parseTimeParam(q.Get("until"), true); err != nil {
		return listQuery{}, badParam("until: %v", err)
	}
	if !lq.Since.IsZero() && !lq.Until.IsZero() && !lq.Since.Before(lq.Until) {
		return listQuery{}, badParam("since must be before until")
	}

	if s := q.Get("result"); s != "" {
		if !slices.Contains(results, s) {
			return listQuery{}, badParam("result must be one of: %s", strings.Join(results, ", "))
		}
		lq.Result = s
	}
	return lq, nil
}

func parseTimeParam(s string, endOfDay bool) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.UTC); err == nil {
		if endOfDay {
			t = t.AddDate(0, 0, 1)
		}
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04", s, time.UTC); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, errors.New("use a date (2006-01-02) or a time (2006-01-02T15:04)")
}

// pageOf trims rows, which the store fetched with limit+1, to one page and
// returns the cursor for the next page, or nil when this is the last one.
// Fetching one extra row tells whether more exist without a COUNT.
func pageOf[T any](rows []T, limit int, cursorOf func(T) pageCursor) ([]T, *pageCursor) {
	if len(rows) <= limit {
		return rows, nil
	}
	rows = rows[:limit]
	c := cursorOf(rows[limit-1])
	return rows, &c
}

// nextPageURL is the current URL with before set to the next page's cursor,
// keeping every filter; "" when there is no next page.
func nextPageURL(u *url.URL, next *pageCursor) string {
	if next == nil {
		return ""
	}
	q := u.Query()
	q.Set("before", next.String())
	return u.Path + "?" + q.Encode()
}

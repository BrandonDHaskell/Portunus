package httpapi

import (
	"fmt"
	"html/template"
	"strings"
	"time"
)

// absoluteTimeLayout is how the UI writes a full timestamp.
const absoluteTimeLayout = "2006-01-02 15:04:05 UTC"

// relTimeTmpl escapes every value it writes, so relTime never hand-builds
// markup from its input.
var relTimeTmpl = template.Must(template.New("relTime").Parse(
	`{{if .Never}}<span class="text-muted">never</span>` +
		`{{else if .BadType}}{{.Bad}}` +
		`{{else}}<time datetime="{{.ISO}}" title="{{.Abs}}">{{.Rel}}</time>{{end}}`))

// relTimeHTML backs the relTime template func. It accepts a time.Time or a
// *time.Time; a nil pointer or zero time renders as "never", so a module that
// has not reported yet is not shown as reporting in 0001.
func relTimeHTML(v any) template.HTML {
	return relTimeAt(v, time.Now())
}

func relTimeAt(v any, now time.Time) template.HTML {
	var data struct {
		Never, BadType bool
		Bad            string
		ISO, Abs, Rel  string
	}
	var t time.Time
	switch x := v.(type) {
	case time.Time:
		t = x
	case *time.Time:
		if x != nil {
			t = *x
		}
	default:
		// A template passing the wrong type is a programming error; make it
		// visible on the page rather than rendering a plausible time.
		data.BadType, data.Bad = true, fmt.Sprintf("%T %v", v, v)
	}
	switch {
	case data.BadType:
	case t.IsZero():
		data.Never = true
	default:
		t = t.UTC()
		data.ISO, data.Abs, data.Rel = t.Format(time.RFC3339), t.Format(absoluteTimeLayout), relativeTime(t, now)
	}
	var b strings.Builder
	if err := relTimeTmpl.Execute(&b, data); err != nil {
		return template.HTML(template.HTMLEscapeString(err.Error())) //nolint:gosec // G203: escaped
	}
	return template.HTML(b.String()) //nolint:gosec // G203: html/template output, already escaped
}

// relativeTime says how far t is from now in the coarsest useful unit. Past
// a month it gives the date instead, since "14 months ago" is harder to place.
func relativeTime(t, now time.Time) string {
	d := now.Sub(t)
	future := d < 0
	if future {
		d = -d
	}
	var s string
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		s = plural(int(d/time.Minute), "min", "min")
	case d < 24*time.Hour:
		s = plural(int(d/time.Hour), "hour", "hours")
	case d < 30*24*time.Hour:
		s = plural(int(d/(24*time.Hour)), "day", "days")
	default:
		return t.UTC().Format("2006-01-02")
	}
	if future {
		return "in " + s
	}
	return s + " ago"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

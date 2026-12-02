package httpapi

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

var (
	tagRe        = regexp.MustCompile(`<[a-zA-Z][^>]*>`)
	tagNameRe    = regexp.MustCompile(`^<([a-zA-Z0-9]+)`)
	inlineAttrRe = regexp.MustCompile(`(?i)\s(on[a-z]+|style)\s*=`)
)

// InlineCodeProblems lists everything in an HTML document or template that
// the admin UI's Content-Security-Policy would block: inline scripts, event
// handler attributes, style attributes or elements, and javascript: URLs.
// Exported for the httpapi_test package, which checks rendered pages.
func InlineCodeProblems(doc string) []string {
	var out []string
	for _, tag := range tagRe.FindAllString(doc, -1) {
		name := strings.ToLower(tagNameRe.FindStringSubmatch(tag)[1])
		switch {
		case name == "script" && !strings.Contains(tag, "src="):
			out = append(out, "inline <script>: "+tag)
		case name == "style":
			out = append(out, "<style> element: "+tag)
		}
		if m := inlineAttrRe.FindStringSubmatch(tag); m != nil {
			out = append(out, m[1]+" attribute: "+tag)
		}
		if strings.Contains(strings.ToLower(tag), "javascript:") {
			out = append(out, "javascript: URL: "+tag)
		}
	}
	return out
}

func TestInlineCodeProblems(t *testing.T) {
	bad := []string{
		`<script>alert(1)</script>`,
		`<button onclick="go()">`,
		`<BUTTON ONCLICK="go()">`,
		`<div style="color:red">`,
		`<style>p{}</style>`,
		`<a href="javascript:go()">`,
		"<input\n  onfocus=\"go()\">",
	}
	for _, doc := range bad {
		if len(InlineCodeProblems(doc)) == 0 {
			t.Errorf("not caught: %s", doc)
		}
	}
	good := `<script src="/admin/ui/static/ui.js"></script><button data-confirm="Revoke?" class="btn">` +
		`<meta name="htmx-config" content='{"allowEval":false}'><p>Turn it on=off</p>`
	if p := InlineCodeProblems(good); len(p) != 0 {
		t.Errorf("false positives: %v", p)
	}
}

// Every template, including branches the page tests may not render, must be
// free of inline code, so a new onclick or style= fails here.
func TestTemplatesHaveNoInlineCode(t *testing.T) {
	names, err := fs.Glob(uiFS, "templates/*.html")
	if err != nil || len(names) == 0 {
		t.Fatalf("no templates found: %v", err)
	}
	partials, err := fs.Glob(uiFS, "templates/partials/*.html")
	if err != nil || len(partials) == 0 {
		t.Fatalf("no partials found: %v", err)
	}
	names = append(names, partials...)
	for _, name := range names {
		b, err := fs.ReadFile(uiFS, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range InlineCodeProblems(string(b)) {
			t.Errorf("%s: %s", name, p)
		}
	}
}

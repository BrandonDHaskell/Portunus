package httpapi

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every reason in the docs table must have text. docs:check already holds
// the docs table to every reason the decision code can produce (including
// each member_<status>), so together the two cover the code.
func TestReasonTexts(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/database.md")
	if err != nil {
		t.Fatal(err)
	}
	const heading = "#### Current decision reasons seen in code"
	_, section, ok := strings.Cut(string(doc), heading)
	if !ok {
		t.Fatalf("docs/database.md has no %q section", heading)
	}
	section, _, _ = strings.Cut(section, "\n---")

	// Codes are the backticked words in the first (Reason) column; the
	// Condition column mentions table and column names the same way. The
	// one exception is the member_<status> row, whose Condition column lists
	// each status reason (docs:check requires all of them there).
	codeRe := regexp.MustCompile("`([a-z_]+)`")
	var codes []string
	for _, line := range strings.Split(section, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 3 {
			continue
		}
		where := cells[1]
		if strings.Contains(where, "`member_<status>`") {
			where = cells[2]
		}
		for _, m := range codeRe.FindAllStringSubmatch(where, -1) {
			if strings.Contains(cells[1], "`member_<status>`") && !strings.HasPrefix(m[1], "member_") {
				continue // e.g. `active` in "status is not `active`"
			}
			codes = append(codes, m[1])
		}
	}
	if len(codes) < 10 {
		t.Fatalf("found only %d reason codes in the docs table; did its format change?", len(codes))
	}
	for _, code := range codes {
		if _, ok := reasonTexts[code]; !ok {
			t.Errorf("reason %q is documented but has no entry in reasonTexts", code)
		}
	}
}

func TestReasonText(t *testing.T) {
	if got := reasonText("credential_not_authorized"); got != "Card not authorized for this door" {
		t.Errorf("known code: %q", got)
	}
	if got := reasonText("some_new_reason"); got != "some_new_reason" {
		t.Errorf("unknown code should pass through: %q", got)
	}
}

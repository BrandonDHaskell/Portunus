package httpapi

import (
	"slices"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

// Every reason the access decision can produce must have text. The service
// test TestDecisionReasons_AreTheOnlyReasons holds Decide to that list.
func TestReasonTexts(t *testing.T) {
	reasons := service.DecisionReasons()
	for _, code := range reasons {
		if _, ok := reasonTexts[code]; !ok {
			t.Errorf("reason %q has no entry in reasonTexts", code)
		}
	}
	// An entry for a reason Decide no longer produces is dead text.
	for code := range reasonTexts {
		if !slices.Contains(reasons, code) {
			t.Errorf("reasonTexts has %q, which is not in service.DecisionReasons", code)
		}
	}
}

func TestReasonText(t *testing.T) {
	if got := reasonText(service.ReasonCredentialNotAuthorized); got != "Card not authorized for this door" {
		t.Errorf("known code: %q", got)
	}
	if got := reasonText("some_new_reason"); got != "some_new_reason" {
		t.Errorf("unknown code should pass through: %q", got)
	}
}

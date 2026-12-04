package service_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// reasonShaped matches a string that looks like a decision reason.
var reasonShaped = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func parseGoFile(t *testing.T, path string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// stringConsts returns the string constants declared in a file, by name,
// optionally only those declared with the given type.
func stringConsts(t *testing.T, f *ast.File, typeName string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			if typeName != "" {
				if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != typeName {
					continue
				}
			}
			for i, name := range vs.Names {
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out[name.Name] = v
			}
		}
	}
	return out
}

// Decide must take every reason from decision_reasons.go, and
// DecisionReasons must list every one of them, so the UI and the docs see
// every reason the door can record. A reason written as a literal in the
// decision code, or a constant or credential status left out of the list,
// fails here.
func TestDecisionReasons_AreTheOnlyReasons(t *testing.T) {
	all := service.DecisionReasons()

	// No reason-shaped literal in the decision code's function bodies.
	for _, decl := range parseGoFile(t, "access_service.go").Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if v, err := strconv.Unquote(lit.Value); err == nil && reasonShaped.MatchString(v) {
				t.Errorf("%s: literal %q looks like a decision reason; use a constant from decision_reasons.go", fn.Name.Name, v)
			}
			return true
		})
	}

	consts := stringConsts(t, parseGoFile(t, "decision_reasons.go"), "")
	if len(consts) < 10 {
		t.Fatalf("found only %d constants in decision_reasons.go; did its layout change?", len(consts))
	}
	for name, v := range consts {
		if !slices.Contains(all, v) {
			t.Errorf("%s (%q) is missing from DecisionReasons", name, v)
		}
	}

	states := stringConsts(t, parseGoFile(t, "../store/credential_store.go"), "CredentialState")
	if len(states) != len(store.CredentialStates()) {
		t.Fatalf("found %d CredentialState constants, CredentialStates lists %d; did their declaration change?", len(states), len(store.CredentialStates()))
	}
	for name, v := range states {
		st := store.CredentialState(v)
		reason := service.CredentialStateReason(st)
		if st.CanOpenDoors() {
			if slices.Contains(all, reason) {
				t.Errorf("%s is listed, but a credential in %s is never denied for its state", reason, st)
			}
			continue
		}
		if !slices.Contains(all, reason) {
			t.Errorf("store.%s: %s is missing from DecisionReasons", name, reason)
		}
	}

	seen := map[string]bool{}
	for _, r := range all {
		if seen[r] {
			t.Errorf("%s is listed twice", r)
		}
		seen[r] = true
		// Nanopb reason max_size:33 in proto/nanopb/portunus.options, NUL included.
		if len(r) > 32 {
			t.Errorf("%s is %d characters; the device decodes at most 32", r, len(r))
		}
	}
}

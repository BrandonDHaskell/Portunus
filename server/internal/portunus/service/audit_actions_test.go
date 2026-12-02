package service_test

import (
	"go/ast"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

// Every audit entry the services write must name a constant from
// audit_actions.go, and AuditActions must list them all, so the audit log
// viewer has text for every action. A literal action (in an Action: field or
// as the action argument of an audit helper), or a constant missing from the
// list, fails here.
func TestAuditActions_AreTheOnlyActions(t *testing.T) {
	all := service.AuditActions()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "audit_actions.go" {
			continue
		}
		f := parseGoFile(t, name)
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.KeyValueExpr:
				if k, ok := x.Key.(*ast.Ident); ok && k.Name == "Action" {
					if lit, ok := x.Value.(*ast.BasicLit); ok {
						t.Errorf("%s: Action: %s is a literal; use a constant from audit_actions.go", name, lit.Value)
					}
				}
			case *ast.CallExpr:
				// s.audit(ctx, actor, action, ...) and s.recordAudit(ctx, actor, action, ...)
				sel, ok := x.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "audit" && sel.Sel.Name != "recordAudit") || len(x.Args) < 3 {
					return true
				}
				if lit, ok := x.Args[2].(*ast.BasicLit); ok {
					t.Errorf("%s: %s(..., %s, ...) passes a literal action", name, sel.Sel.Name, lit.Value)
				}
			}
			return true
		})
	}

	consts := stringConsts(t, parseGoFile(t, "audit_actions.go"), "")
	if len(consts) < 20 {
		t.Fatalf("found only %d constants in audit_actions.go; did its layout change?", len(consts))
	}
	for name, v := range consts {
		if !slices.Contains(all, v) {
			t.Errorf("%s (%q) is missing from AuditActions", name, v)
		}
	}
	seen := map[string]bool{}
	for _, a := range all {
		if seen[a] {
			t.Errorf("%s is listed twice", a)
		}
		seen[a] = true
	}
}

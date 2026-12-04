package service_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// A card already enrolled, in every state, gets a reply the PEU can decode.
// The provision helper checks the detail length on every reply.
func TestProvision_DuplicateRepliesFitThePEU(t *testing.T) {
	cases := []struct {
		state store.CredentialState
		want  types.ProvisionStatus
	}{
		{store.CredentialStateCreated, types.ProvisionStatusDuplicatePending},
		{store.CredentialStatePendingPermission, types.ProvisionStatusDuplicatePending},
		{store.CredentialStateActive, types.ProvisionStatusDuplicateActive},
		{store.CredentialStateArchived, types.ProvisionStatusDuplicateInactive},
	}
	for _, tc := range cases {
		t.Run(string(tc.state), func(t *testing.T) {
			f := newProvFixture(t)
			f.credential(t, "5a5a5a5a-0000-4000-8000-0000000000d1", provUID, tc.state)
			resp := f.provision(t, sponsorReq(sponsorUID, provUID))
			if resp.Status != tc.want || resp.Detail == "" {
				t.Fatalf("reply = %+v, want status %s with a detail", resp, tc.want)
			}
		})
	}
}

func TestClampDetail(t *testing.T) {
	long := strings.Repeat("a", service.MaxProvisionDetailLen-1) + "é" // é straddles the limit
	cases := map[string]string{
		"":   "",
		"ok": "ok",
		strings.Repeat("x", service.MaxProvisionDetailLen):   strings.Repeat("x", service.MaxProvisionDetailLen),
		strings.Repeat("x", service.MaxProvisionDetailLen+5): strings.Repeat("x", service.MaxProvisionDetailLen),
		long: strings.Repeat("a", service.MaxProvisionDetailLen-1),
	}
	for in, want := range cases {
		got := service.ClampDetail(in)
		if got != want || len(got) > service.MaxProvisionDetailLen || !utf8.ValidString(got) {
			t.Errorf("ClampDetail(%q) = %q, want %q", in, got, want)
		}
	}
}

// The clamp hides an over-long detail from the PEU, so check the source:
// no string literal in the provisioning service may exceed what the PEU can
// decode. Every detail it sends is a literal there.
func TestProvision_SourceDetailsFitThePEU(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "provision_service.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			continue
		}
		checkLiterals(t, decl)
	}
}

func checkLiterals(t *testing.T, decl ast.Decl) {
	t.Helper()
	ast.Inspect(decl, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		v, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatalf("unquote %s: %v", lit.Value, err)
		}
		if len(v) > service.MaxProvisionDetailLen {
			t.Errorf("string %q is %d bytes; a PEU detail must be at most %d", v, len(v), service.MaxProvisionDetailLen)
		}
		return true
	})
}

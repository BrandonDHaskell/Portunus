package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

func TestMemberAccessService_SetLabel(t *testing.T) {
	f := newBranchFixture(t)
	ms := service.NewMemberAccessService(f.ma, nil)
	ctx := context.Background()
	label := func() string {
		t.Helper()
		rec, err := ms.GetMember(ctx, f.member)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Label
	}

	for _, tt := range []struct {
		name, in, want string
	}{
		{"trimmed", "  Ada Lovelace \t", "Ada Lovelace"},
		{"100 multibyte characters", strings.Repeat("é", 100), strings.Repeat("é", 100)},
		{"badge number", "#4471", "#4471"},
		{"empty clears", "", ""},
		{"spaces only clear", "   ", ""},
	} {
		if err := ms.SetLabel(ctx, "adm", f.member, tt.in); err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if got := label(); got != tt.want {
			t.Errorf("%s: label = %q, want %q", tt.name, got, tt.want)
		}
	}

	if err := ms.SetLabel(ctx, "adm", f.member, "Kept"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, in string }{
		{"101 characters", strings.Repeat("x", 101)},
		{"escape sequence", "Ada\x1b[2J"},
		{"newline", "Ada\nLovelace"},
		{"invalid UTF-8", "Ada\xff"},
	} {
		if err := ms.SetLabel(ctx, "adm", f.member, tt.in); !errors.Is(err, service.ErrInvalidLabel) {
			t.Errorf("%s: err = %v, want ErrInvalidLabel", tt.name, err)
		}
		if got := label(); got != "Kept" {
			t.Errorf("%s: rejected label changed it to %q", tt.name, got)
		}
	}

	if err := ms.SetLabel(ctx, "adm", "no-such-member", "x"); !errors.Is(err, service.ErrMemberNotFound) {
		t.Errorf("unknown member: %v", err)
	}
	// A label is display data only: the door decision ignores it.
	if d := f.door(t); !d.granted {
		t.Errorf("labeled member denied at the door: %+v", d)
	}
}

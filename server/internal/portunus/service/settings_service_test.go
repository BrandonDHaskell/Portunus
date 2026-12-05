package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// The start time defaults to 02:00, changes only to a valid HH:MM, tells
// the runner, and every attempt is audited with the old and new values.
func TestSettings_NightlyStartTime(t *testing.T) {
	conn, w := openSvcTestDB(t)
	audit := sqlitestore.NewAuditStore(conn, w)
	svc := service.NewSettingsService(sqlitestore.NewSettingsStore(conn, w), audit)
	told := 0
	svc.OnStartTimeChange(func() { told++ })
	ctx := context.Background()

	if v, err := svc.NightlyStartTime(ctx); err != nil || v != "02:00" {
		t.Fatalf("default = %q, %v; want 02:00", v, err)
	}
	for _, bad := range []string{"24:00", "2:00", "02:60", "ab:cd", "", "02-00", "+2:00"} {
		if err := svc.SetNightlyStartTime(ctx, "adm", bad); !errors.Is(err, service.ErrStartTimeFormat) {
			t.Errorf("%q: %v, want ErrStartTimeFormat", bad, err)
		}
	}
	if err := svc.SetNightlyStartTime(ctx, "adm", "03:30"); err != nil {
		t.Fatal(err)
	}
	if v, _ := svc.NightlyStartTime(ctx); v != "03:30" || told != 1 {
		t.Fatalf("after change: %q, told %d; want 03:30 and 1", v, told)
	}

	entries := auditTrail(t, audit)
	ok := entries[len(entries)-1]
	var d map[string]string
	_ = json.Unmarshal([]byte(ok.Details), &d)
	if ok.Action != "settings.update" || ok.Result != "success" || d["previous"] != "02:00" || d["value"] != "03:30" {
		t.Fatalf("last entry = %+v", ok)
	}
	failures := 0
	for _, e := range entries {
		if e.Action == "settings.update" && e.Result == "failure" {
			failures++
		}
	}
	if failures != 7 {
		t.Fatalf("%d refused changes audited, want 7", failures)
	}
}

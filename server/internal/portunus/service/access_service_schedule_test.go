package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// windowFrom returns a schedule with one window that starts offset from now
// (in loc) and lasts dur minutes, on the day that start falls on. Decide
// reads the wall clock, so the tests place windows relative to it.
func windowFrom(now time.Time, loc *time.Location, offset time.Duration, dur int) schedule.Schedule {
	start := now.In(loc).Add(offset)
	minute := start.Hour()*60 + start.Minute()
	s := schedule.Schedule{Applies: true}
	s.Days[(int(start.Weekday())+6)%7] = schedule.Day{On: true, StartMinute: &minute, DurationMinutes: &dur}
	return s
}

// The grant's schedule decides the tap, after every other check passes.
func TestDecide_GrantSchedule(t *testing.T) {
	cases := []struct {
		name    string
		sched   func(now time.Time) schedule.Schedule
		granted bool
		reason  string
	}{
		{"no schedule: open at all hours", func(time.Time) schedule.Schedule { return schedule.Schedule{} },
			true, service.ReasonCredentialAllowed},
		{"inside today's window", func(now time.Time) schedule.Schedule { return windowFrom(now, time.UTC, -5*time.Minute, 30) },
			true, service.ReasonCredentialAllowed},
		{"window starts later", func(now time.Time) schedule.Schedule { return windowFrom(now, time.UTC, time.Hour, 30) },
			false, service.ReasonOutsideSchedule},
		{"window already ended", func(now time.Time) schedule.Schedule { return windowFrom(now, time.UTC, -2*time.Hour, 30) },
			false, service.ReasonOutsideSchedule},
		{"applies with no day on", func(time.Time) schedule.Schedule { return schedule.Schedule{Applies: true} },
			false, service.ReasonScheduleEmpty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDoorFixture(t)
			f.commissionACU(t, "ac-0000000000f1", "front")
			if err := f.auth.SetSchedule(context.Background(), grantActor(), doorCredential, "front", tc.sched(time.Now())); err != nil {
				t.Fatalf("SetSchedule: %v", err)
			}
			wantDecision(t, f.tap(t, "ac-0000000000f1"), tc.granted, tc.reason)
		})
	}
}

// The schedule is read in the site zone: the same instant can be inside the
// window in one zone and outside it in another.
func TestDecide_ScheduleUsesSiteZone(t *testing.T) {
	f := newDoorFixture(t)
	f.commissionACU(t, "ac-0000000000f1", "front")
	tokyo, err := time.LoadLocation("Asia/Tokyo") // UTC+9, no daylight saving
	if err != nil {
		t.Fatal(err)
	}
	// A window around now as Tokyo reads it.
	if err := f.auth.SetSchedule(context.Background(), grantActor(), doorCredential, "front", windowFrom(time.Now(), tokyo, -5*time.Minute, 30)); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.tap(t, "ac-0000000000f1"), false, service.ReasonOutsideSchedule) // read in UTC
	f.access.SetTimeZone(tokyo)
	wantDecision(t, f.tap(t, "ac-0000000000f1"), true, service.ReasonCredentialAllowed)
}

// The schedule runs last: a card refused for another reason is refused for
// that reason, so a deny never reveals the grant's schedule.
func TestDecide_ScheduleCheckedLast(t *testing.T) {
	f := newDoorFixture(t)
	ctx := context.Background()
	f.commissionACU(t, "ac-0000000000f1", "front")
	if err := f.auth.SetSchedule(ctx, grantActor(), doorCredential, "front", windowFrom(time.Now(), time.UTC, time.Hour, 30)); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlitestore.NewCredentialStore(f.conn, f.w).ArchiveCredential(ctx, doorCredential, ""); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.tap(t, "ac-0000000000f1"), false, service.CredentialStateReason(store.CredentialStateArchived))
}

// A missing time zone fails loudly at startup and, if Validate was skipped,
// denies instead of guessing a zone.
func TestAccessService_TimeZoneRequired(t *testing.T) {
	conn, w := openSvcTestDB(t)
	svc := service.NewAccessService(
		service.NewDeviceRegistry(sqlitestore.NewDeviceStore(conn, w)),
		service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(sqlitestore.NewCredentialStore(conn, w))
	svc.SetDoorGrantStore(sqlitestore.NewDoorGrantStore(conn, w))
	if err := svc.Validate(); err == nil || !strings.Contains(err.Error(), "SetTimeZone") {
		t.Fatalf("Validate without a time zone: %v, want an error naming SetTimeZone", err)
	}

	f := newDoorFixture(t)
	f.commissionACU(t, "ac-0000000000f1", "front")
	f.access.SetTimeZone(nil)
	wantDecision(t, f.tap(t, "ac-0000000000f1"), false, service.ReasonServiceMisconfigured)
}

// Setting a schedule needs the grant permission, an active grant and valid
// times, and is audited with the old and new schedule.
func TestDoorGrant_SetSchedule(t *testing.T) {
	conn, w := openSvcTestDB(t)
	ctx := context.Background()
	credentials := sqlitestore.NewCredentialStore(conn, w)
	grants := sqlitestore.NewDoorGrantStore(conn, w)
	audit := sqlitestore.NewAuditStore(conn, w)
	svc := service.NewDoorGrantService(grants, credentials, audit)
	seedDoor(t, conn, "lab")
	if err := credentials.CreateCredential(ctx, "c-1", "", testHash("c-1"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.GrantAuthorization(ctx, grantActor(), "c-1", "lab", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}

	weekday := schedule.Schedule{Applies: true}
	start, dur := 8*60, 600
	weekday.Days[0] = schedule.Day{On: true, StartMinute: &start, DurationMinutes: &dur}

	if err := svc.SetSchedule(ctx, service.GrantActor{AdminUUID: "nobody"}, "c-1", "lab", weekday); !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Errorf("without permission: %v", err)
	}
	if err := svc.SetSchedule(ctx, grantActor(), "c-1", "other", weekday); !errors.Is(err, service.ErrAuthorizationNotFound) {
		t.Errorf("no grant there: %v", err)
	}
	bad := weekday
	badDur := 0
	bad.Days[1] = schedule.Day{DurationMinutes: &badDur}
	if err := svc.SetSchedule(ctx, grantActor(), "c-1", "lab", bad); !errors.Is(err, service.ErrInvalidSchedule) {
		t.Errorf("invalid schedule: %v", err)
	}
	if err := svc.SetSchedule(ctx, grantActor(), "c-1", "lab", weekday); err != nil {
		t.Fatal(err)
	}
	rec, err := svc.ActiveGrant(ctx, "c-1", "lab")
	if err != nil || rec.Schedule.String() != "Mon 08:00-18:00" {
		t.Fatalf("stored schedule = %v, %v", rec, err)
	}

	got := auditTrail(t, audit)
	var success bool
	for _, e := range got {
		if e.Result == "success" && strings.Contains(e.Details, `"schedule":"Mon 08:00-18:00"`) && strings.Contains(e.Details, `"previous_schedule":"24/7"`) {
			success = true
		}
	}
	if !success {
		t.Errorf("no success audit with old and new schedule: %+v", got)
	}
}

// Restoring an archived credential gives its doors back with the schedules
// archiving revoked with them: restore never widens access.
func TestRestore_KeepsGrantSchedules(t *testing.T) {
	conn, w := openSvcTestDB(t)
	ctx := context.Background()
	credentials := sqlitestore.NewCredentialStore(conn, w)
	grants := sqlitestore.NewDoorGrantStore(conn, w)
	seedDoor(t, conn, "lab")
	if err := credentials.CreateCredential(ctx, "c-2", "", testHash("c-2"), nil, nil); err != nil {
		t.Fatal(err)
	}
	start, dur := 22*60, 480
	night := schedule.Schedule{Applies: true}
	night.Days[4] = schedule.Day{On: true, StartMinute: &start, DurationMinutes: &dur}
	if _, err := grants.GrantAuthorization(ctx, "c-2", "lab", "adm", nil, night); err != nil {
		t.Fatal(err)
	}
	if _, err := credentials.ArchiveCredential(ctx, "c-2", "adm"); err != nil {
		t.Fatal(err)
	}
	if _, err := credentials.RestoreCredential(ctx, "c-2", "adm"); err != nil {
		t.Fatal(err)
	}
	rec, err := grants.GetAuthorization(ctx, "c-2", "lab")
	if err != nil || rec.RevokedAt != nil {
		t.Fatalf("restored grant = %+v, %v", rec, err)
	}
	if got := rec.Schedule.String(); got != night.String() {
		t.Errorf("restored schedule = %q, want %q", got, night.String())
	}
}

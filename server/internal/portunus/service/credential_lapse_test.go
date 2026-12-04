package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// A credential past its hard expiry or inactivity limit is denied at the
// first scan after the limit, not at the next sweep, and that scan moves it to
// inactive and audits it once.

const lapseModule = "ac-00000000a1a1"

// lapseFixture is a door fixture whose credential is active, with audit on.
func lapseFixture(t *testing.T) (doorFixture, *sqlitestore.CredentialStore, *sqlitestore.AuditStore) {
	t.Helper()
	f := newDoorFixture(t)
	f.commissionACU(t, lapseModule, "front")
	audit := sqlitestore.NewAuditStore(f.conn, f.w)
	f.access.SetAuditStore(audit)
	creds := sqlitestore.NewCredentialStore(f.conn, f.w)
	wantDecision(t, f.tap(t, lapseModule), true, "credential_allowed")
	return f, creds, audit
}

func expireEntries(t *testing.T, audit *sqlitestore.AuditStore) []map[string]any {
	t.Helper()
	entries, err := audit.ListAuditEntries(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range entries {
		if e.Action != service.ActionCredentialExpire || e.ResourceID != doorCredential {
			continue
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(e.Details), &d); err != nil {
			t.Fatalf("details %q: %v", e.Details, err)
		}
		out = append(out, d)
	}
	return out
}

func TestLapse_ScanDeniesAndInactivates(t *testing.T) {
	cases := []struct {
		name   string
		lapse  func(t *testing.T, fx doorFixture, creds *sqlitestore.CredentialStore)
		reason store.InactiveReason
		audit  string
	}{
		{
			name: "hard expiry",
			lapse: func(t *testing.T, fx doorFixture, creds *sqlitestore.CredentialStore) {
				past := time.Now().Add(-time.Minute)
				if err := creds.UpdateCredentialPolicy(context.Background(), doorCredential, &past, nil); err != nil {
					t.Fatal(err)
				}
			},
			reason: store.InactiveReasonHardExpiry,
			audit:  "hard_deadline",
		},
		{
			name: "inactivity",
			lapse: func(t *testing.T, fx doorFixture, creds *sqlitestore.CredentialStore) {
				ctx := context.Background()
				days := 1
				if err := creds.UpdateCredentialPolicy(ctx, doorCredential, nil, &days); err != nil {
					t.Fatal(err)
				}
				// Last scan and the state change both well past the limit.
				old := time.Now().Add(-72 * time.Hour).UnixMilli()
				if _, err := fx.conn.Exec(`UPDATE credentials SET last_access_at_ms = ?, state_changed_at_ms = ? WHERE credential_id = ?`,
					old, old, doorCredential); err != nil {
					t.Fatal(err)
				}
			},
			reason: store.InactiveReasonInactivity,
			audit:  "inactivity",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx, creds, audit := lapseFixture(t)
			tc.lapse(t, fx, creds)

			wantDecision(t, fx.tap(t, lapseModule), false, "credential_inactive")

			rec, err := creds.GetCredential(context.Background(), doorCredential)
			if err != nil {
				t.Fatal(err)
			}
			if rec.State != store.CredentialStateInactive || rec.InactiveReason != tc.reason {
				t.Fatalf("after scan: state %s reason %q, want inactive %q", rec.State, rec.InactiveReason, tc.reason)
			}

			// A second scan is denied by state and writes no second entry;
			// the sweep finds nothing left to move.
			wantDecision(t, fx.tap(t, lapseModule), false, "credential_inactive")
			if got, err := creds.InactivateByHardDeadline(context.Background(), time.Now()); err != nil || len(got) != 0 {
				t.Fatalf("sweep after scan moved %v, %v", got, err)
			}
			if got, err := creds.InactivateByInactivity(context.Background(), time.Now()); err != nil || len(got) != 0 {
				t.Fatalf("sweep after scan moved %v, %v", got, err)
			}
			entries := expireEntries(t, audit)
			if len(entries) != 1 || entries[0]["reason"] != tc.audit || entries[0]["via"] != "scan" {
				t.Fatalf("credential.expire entries = %v, want one with reason %q via scan", entries, tc.audit)
			}
		})
	}
}

// A credential the sweep already moved is denied by its state; the scan does
// not audit it again.
func TestLapse_SweepFirstThenScan(t *testing.T) {
	fx, creds, audit := lapseFixture(t)
	past := time.Now().Add(-time.Minute)
	if err := creds.UpdateCredentialPolicy(context.Background(), doorCredential, &past, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := creds.InactivateByHardDeadline(context.Background(), time.Now()); err != nil || len(got) != 1 {
		t.Fatalf("sweep moved %v, %v", got, err)
	}
	wantDecision(t, fx.tap(t, lapseModule), false, "credential_inactive")
	if entries := expireEntries(t, audit); len(entries) != 0 {
		t.Fatalf("scan audited a credential the sweep had moved: %v", entries)
	}
}

// Not yet lapsed: a limit in the future changes nothing.
func TestLapse_NotYetLapsedIsGranted(t *testing.T) {
	fx, creds, _ := lapseFixture(t)
	future := time.Now().Add(time.Hour)
	days := 30
	if err := creds.UpdateCredentialPolicy(context.Background(), doorCredential, &future, &days); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, fx.tap(t, lapseModule), true, "credential_allowed")
}

// A sponsor past its expiry cannot enroll anyone, and is moved to inactive.
func TestLapse_SponsorPastExpiryRefused(t *testing.T) {
	f := newProvFixture(t)
	ctx := context.Background()
	past := time.Now().Add(-time.Minute)
	if err := f.ms.UpdateCredentialPolicy(ctx, sponsorCredential, &past, nil); err != nil {
		t.Fatal(err)
	}

	resp := f.provision(t, sponsorReq(sponsorUID, provUID))
	if resp.Status != types.ProvisionStatusSponsorNotActive {
		t.Fatalf("status = %s, want sponsor_not_active", resp.Status)
	}
	rec, err := f.ms.GetCredential(ctx, sponsorCredential)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != store.CredentialStateInactive || rec.InactiveReason != store.InactiveReasonHardExpiry {
		t.Fatalf("sponsor after refusal: %s %q, want inactive hard_expiry", rec.State, rec.InactiveReason)
	}
	if _, err := f.ms.GetCredentialByHash(ctx, service.HashCardUID(provUID, testSecret)); err == nil {
		t.Fatal("a lapsed sponsor enrolled a card")
	}
}

// The scan-time rule (Go) and the sweep (SQL) must agree to the millisecond,
// or a scan could grant a credential the sweep is about to move, or deny one
// it never would.
func TestLapse_GoRuleMatchesSweepSQL(t *testing.T) {
	base := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	cases := []struct {
		name      string
		expiresAt *time.Time
		limitDays *int
		changed   time.Time
		lastScan  *time.Time
		now       time.Time
	}{
		{name: "expiry one ms ahead", expiresAt: ptr(base.Add(time.Millisecond)), now: base},
		{name: "expiry exactly now", expiresAt: ptr(base), now: base},
		{name: "expiry sub-ms before now", expiresAt: ptr(base), now: base.Add(500 * time.Microsecond)},
		{name: "inactivity one ms short", limitDays: ptr(2), changed: base.Add(-2*day + time.Millisecond), now: base},
		{name: "inactivity exactly", limitDays: ptr(2), changed: base.Add(-2 * day), now: base},
		{name: "recent scan restarts clock", limitDays: ptr(2), changed: base.Add(-10 * day), lastScan: ptr(base.Add(-day)), now: base},
		{name: "old scan, recent state change", limitDays: ptr(2), changed: base.Add(-day), lastScan: ptr(base.Add(-10 * day)), now: base},
		{name: "no limits", changed: base.Add(-100 * day), now: base},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, w := openSvcTestDB(t)
			creds := sqlitestore.NewCredentialStore(conn, w)
			ctx := context.Background()
			id := "eeeeeeee-0000-4000-8000-0000000000" + string(rune('a'+i/10)) + string(rune('a'+i%10))
			if err := creds.CreateCredential(ctx, id, "", service.HashCardUID([]byte{0x04, byte(i)}, nil), tc.expiresAt, tc.limitDays); err != nil {
				t.Fatal(err)
			}
			var last any
			if tc.lastScan != nil {
				last = tc.lastScan.UnixMilli()
			}
			if _, err := conn.Exec(`UPDATE credentials SET lifecycle_state = 'pending_permission_assignment', state_changed_at_ms = ?, last_access_at_ms = ? WHERE credential_id = ?`,
				tc.changed.UnixMilli(), last, id); err != nil {
				t.Fatal(err)
			}
			rec, err := creds.GetCredential(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			goSays := service.CredentialLapse(rec, tc.now)
			sqlSays, err := creds.InactivateIfLapsed(ctx, id, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			if goSays != sqlSays {
				t.Fatalf("Go rule says %q, sweep SQL says %q", goSays, sqlSays)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

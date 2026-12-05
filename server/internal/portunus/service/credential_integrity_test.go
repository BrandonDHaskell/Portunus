package service_test

import (
	"context"
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// Archiving twice is refused, and does not move the first archive's time,
// so a restore still gives back the grants the first archive revoked
// (DB-BL-02, Q6).
func TestArchive_TwiceIsRefusedAndRestoreStillWorks(t *testing.T) {
	f, creds, audit := lapseFixture(t)
	svc := service.NewCredentialService(creds, audit, nil)
	ctx := context.Background()

	if _, err := svc.Archive(ctx, doorCredential, "adm"); err != nil {
		t.Fatal(err)
	}
	first, _ := creds.GetCredential(ctx, doorCredential)
	time.Sleep(2 * time.Millisecond)
	if _, err := svc.Archive(ctx, doorCredential, "adm"); !errors.Is(err, service.ErrCredentialAlreadyArchived) {
		t.Fatalf("second archive = %v, want ErrCredentialAlreadyArchived", err)
	}
	again, _ := creds.GetCredential(ctx, doorCredential)
	if !again.ArchivedAt.Equal(*first.ArchivedAt) {
		t.Fatalf("archived_at moved from %v to %v", first.ArchivedAt, again.ArchivedAt)
	}

	res, err := svc.Restore(ctx, doorCredential, "adm")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restored) != 1 || res.Restored[0] != "front" {
		t.Fatalf("restore gave back %v, want [front]", res.Restored)
	}
	wantDecision(t, f.tap(t, lapseModule), true, "credential_allowed")
}

// forgeArchiveMismatch writes the contradiction directly: an active
// credential with an archive that was never restored.
func forgeArchiveMismatch(t *testing.T, f doorFixture) {
	t.Helper()
	if _, err := f.conn.Exec(`UPDATE credentials SET archived_at_ms = ? WHERE credential_id = ?`,
		time.Now().Add(-time.Hour).UnixMilli(), doorCredential); err != nil {
		t.Fatal(err)
	}
}

// The decision treats a contradictory record as archived and raises it.
func TestIntegrity_DecisionTreatsMismatchAsArchived(t *testing.T) {
	f, _, _ := lapseFixture(t)
	mon := service.NewIntegrityMonitor()
	f.access.SetIntegrityMonitor(mon)
	forgeArchiveMismatch(t, f)

	wantDecision(t, f.tap(t, lapseModule), false, "credential_archived")
	if s := mon.Snapshot(); s.Errors != 1 || s.LastError == nil {
		t.Fatalf("integrity snapshot = %+v, want one error", s)
	}
}

// The sweep settles both kinds of contradiction as archived, raises each,
// and leaves the record so that a restore works. The database refuses an
// illegal state change outright (migration 0003), so the contradiction left
// to forge is an archive time on an active credential; settling it archives
// the credential, which leaves its grant active on an archived credential,
// the second kind, which the same sweep then revokes.
func TestIntegrity_SweepRepairsAsArchived(t *testing.T) {
	f, creds, audit := lapseFixture(t)
	ctx := context.Background()
	mon := service.NewIntegrityMonitor()
	forgeArchiveMismatch(t, f)

	w := service.NewExpiryWorker(creds, audit, service.ExpiryWorkerConfig{}, log.New(io.Discard, "", 0))
	w.SetIntegrityMonitor(mon)
	service.SweepNow(ctx, w)

	rec, _ := creds.GetCredential(ctx, doorCredential)
	if rec.State != store.CredentialStateArchived {
		t.Fatalf("state after sweep = %s, want archived", rec.State)
	}
	var revokedAt, archivedAt int64
	var reason string
	if err := f.conn.QueryRow(`SELECT g.revoked_at_ms, g.revoked_reason, c.archived_at_ms FROM door_grants g JOIN credentials c USING (credential_id) WHERE credential_id = ?`,
		doorCredential).Scan(&revokedAt, &reason, &archivedAt); err != nil {
		t.Fatal(err)
	}
	if revokedAt != archivedAt || reason != "credential_archived" {
		t.Fatalf("grant revoked at %d (%s), archived at %d; want revoked at the archive time", revokedAt, reason, archivedAt)
	}
	if s := mon.Snapshot(); s.Errors != 2 {
		t.Fatalf("integrity errors = %d, want 2 (the credential, then its grant)", s.Errors)
	}
	// Nothing left to repair: another sweep raises nothing.
	service.SweepNow(ctx, w)
	if s := mon.Snapshot(); s.Errors != 2 {
		t.Fatalf("integrity errors after a clean sweep = %d, want 2", s.Errors)
	}

	res, err := service.NewCredentialService(creds, audit, nil).Restore(ctx, doorCredential, "adm")
	if err != nil || len(res.Restored) != 1 {
		t.Fatalf("restore after repair = %+v, %v; want the door back", res, err)
	}
}

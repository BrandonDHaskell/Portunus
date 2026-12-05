package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// unwritableAudit is the real audit store, except that a change's entries
// can never be written: inside the transaction, after the change ran, it
// fails as a full disk or a broken table would.
type unwritableAudit struct{ store.AuditStore }

var errAuditDown = errors.New("audit table unwritable")

func (u unwritableAudit) Atomic(ctx context.Context, change func(context.Context) ([]store.AuditEntry, error)) error {
	return u.AuditStore.Atomic(ctx, func(ctx context.Context) ([]store.AuditEntry, error) {
		if _, err := change(ctx); err != nil {
			return nil, err
		}
		return nil, errAuditDown
	})
}

// A change whose audit entry cannot be written is not made (audit Q14): the
// caller gets ErrAuditWrite and the record is as it was.
func TestAudited_UnwritableEntryUndoesTheChange(t *testing.T) {
	conn, w := openSvcTestDB(t)
	creds := sqlitestore.NewCredentialStore(conn, w)
	audit := sqlitestore.NewAuditStore(conn, w)
	ctx := context.Background()
	const id = "c0c0c0c0-0000-4000-8000-000000000001"
	if err := creds.CreateCredential(ctx, id, "", testHash(id), nil, nil); err != nil {
		t.Fatal(err)
	}

	svc := service.NewCredentialService(creds, unwritableAudit{audit}, nil)
	if _, err := svc.Archive(ctx, id, "adm"); !errors.Is(err, service.ErrAuditWrite) {
		t.Fatalf("Archive = %v, want ErrAuditWrite", err)
	}
	rec, err := creds.GetCredential(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State == store.CredentialStateArchived || rec.ArchivedAt != nil {
		t.Fatalf("credential archived without its audit entry: %+v", rec)
	}
	if got := auditTrail(t, audit); len(got) != 0 {
		t.Fatalf("entries written for a change that was not made: %+v", got)
	}

	// With the audit log writable the same change goes through, with its entry.
	if _, err := service.NewCredentialService(creds, audit, nil).Archive(ctx, id, "adm"); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	got := auditTrail(t, audit)
	if len(got) != 1 || got[0].Action != service.ActionCredentialArchive || got[0].Result != "success" {
		t.Fatalf("entries = %+v, want one credential.archive success", got)
	}
}

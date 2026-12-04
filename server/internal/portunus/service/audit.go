package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type requestIPKey struct{}

// WithRequestIP attaches the client address to ctx so audit entries written
// deeper in the service layer record where an action came from. The HTTP
// transport sets it once per request.
func WithRequestIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, requestIPKey{}, ip)
}

func requestIP(ctx context.Context) string {
	ip, _ := ctx.Value(requestIPKey{}).(string)
	return ip
}

// audited makes a change and its audit record one write (audit Q14).
//
// change runs inside a write transaction: store writes it makes with the ctx
// it is given join that transaction. record builds the entries for the
// outcome; it is called with nil after change succeeds, and with change's
// error after it fails. On success the entries are written in the same
// transaction, and if they cannot be written the change is undone and the
// error returned, so a privileged change never exists without its record. On
// failure nothing change wrote is kept and the failure entries are written on
// their own.
//
// change may run more than once (the write is retried when SQLite is busy),
// so it should only set results the caller reads afterward. Keep slow work
// such as bcrypt out of it: it holds the single writer.
func audited(ctx context.Context, as store.AuditStore,
	change func(ctx context.Context) error, record func(err error) []store.AuditEntry,
) error {
	if as == nil {
		return change(ctx)
	}
	var changeErr error
	err := as.Atomic(ctx, func(ctx context.Context) ([]store.AuditEntry, error) {
		if changeErr = change(ctx); changeErr != nil {
			return nil, changeErr
		}
		return fillAudit(ctx, record(nil)), nil
	})
	if changeErr != nil {
		for _, e := range fillAudit(ctx, record(changeErr)) {
			_ = as.RecordAuditEntry(ctx, e)
		}
		return changeErr
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAuditWrite, err)
	}
	return nil
}

// ErrAuditWrite means a change was refused because its audit entry could not
// be written; the change was not made.
var ErrAuditWrite = errors.New("audit entry could not be written; change not made")

// recordEvent writes an entry for something that changed nothing else: a
// sign-in attempt, a refused request. There is no change to undo when it
// cannot be written, so it is best effort.
func recordEvent(ctx context.Context, as store.AuditStore, e store.AuditEntry) {
	if as == nil {
		return
	}
	_ = as.RecordAuditEntry(ctx, fillAudit(ctx, []store.AuditEntry{e})[0])
}

// fillAudit fills in what callers leave blank: the actor type (system when
// there is no actor), the client address from ctx, and a success result.
func fillAudit(ctx context.Context, es []store.AuditEntry) []store.AuditEntry {
	for i := range es {
		e := &es[i]
		if e.ActorType == "" {
			e.ActorType = store.ActorTypeAdmin
			if e.ActorUUID == "" {
				e.ActorType = store.ActorTypeSystem
			}
		}
		if e.IPAddress == "" {
			e.IPAddress = requestIP(ctx)
		}
		if e.Result == "" {
			e.Result = "success"
		}
	}
	return es
}

// auditDetails encodes audit details as JSON. Values are escaped properly,
// unlike hand-built format strings.
func auditDetails(kv map[string]any) string {
	if len(kv) == 0 {
		return ""
	}
	b, err := json.Marshal(kv)
	if err != nil {
		return ""
	}
	return string(b)
}

// auditReason pairs a sentinel error with the reason recorded for it.
type auditReason struct {
	err    error
	reason string
}

// resultOf maps an operation's error to an audit result and, on failure, a
// short machine-readable reason. Reasons are checked in order, so the first
// matching sentinel wins.
func resultOf(err error, reasons ...auditReason) (result, reason string) {
	if err == nil {
		return "success", ""
	}
	for _, r := range reasons {
		if errors.Is(err, r.err) {
			return "failure", r.reason
		}
	}
	return "failure", "error"
}

// Why a credential.state change happened (the "why" in its details).
const (
	stateWhyDoorGranted     = "door_granted"
	stateWhyLastDoorRevoked = "last_door_revoked"
	stateWhyDoorRetired     = "door_retired"
	stateWhyFirstScan       = "first_scan"
)

// credentialStateEntry is the entry for a credential's lifecycle state change
// that has no audit action of its own (credential.state): a first door making
// it pending, its last door going, its first scan making it active. actorUUID
// is empty for a system change.
func credentialStateEntry(actorUUID, credentialID string, from, to store.CredentialState, why string) store.AuditEntry {
	return store.AuditEntry{
		ActorUUID:    actorUUID,
		Action:       ActionCredentialState,
		ResourceType: "credential",
		ResourceID:   credentialID,
		Details:      auditDetails(map[string]any{"from": string(from), "to": string(to), "why": why}),
	}
}

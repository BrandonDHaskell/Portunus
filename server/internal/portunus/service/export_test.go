package service

import "context"

// SwapCompareHash replaces the bcrypt comparison used by Login and returns a
// function that restores it. Tests use it to observe whether every login path
// pays the bcrypt cost (F-2) without relying on wall-clock timing.
func SwapCompareHash(f func(hash, password []byte) error) (restore func()) {
	orig := compareHashAndPassword
	compareHashAndPassword = f
	return func() { compareHashAndPassword = orig }
}

// DummyHash exposes the decoy hash compared on the unknown-username path.
func DummyHash() []byte { return getDummyHash() }

// CredentialLapse exposes the scan-time lapse rule so tests can check it
// against the sweep's SQL.
var CredentialLapse = credentialLapse

// ClampDetail exposes the PEU detail clamp.
var ClampDetail = clampDetail

// SweepNow runs one expiry worker sweep synchronously.
func SweepNow(ctx context.Context, w *ExpiryWorker) { w.sweep(ctx) }

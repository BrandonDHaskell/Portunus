package service_test

import (
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

func TestDeviceAuthMonitor_CountsPerModule(t *testing.T) {
	logs := &syncBuffer{}
	m := service.NewDeviceAuthMonitor(log.New(logs, "", 0))

	m.RecordFailure("ac-0000000001d1", "10.0.0.7:4000", "grpc", service.ReasonBadSignature)
	m.RecordFailure("ac-0000000001d1", "10.0.0.7:4001", "http", service.ReasonBadSignature)
	m.RecordFailure("ac-0000000001d2", "10.0.0.8:4000", "grpc", service.ReasonMissingSignature)

	f, ok := m.ForModule("ac-0000000001d1")
	if !ok || f.Count != 2 || f.LastPeer != "10.0.0.7:4001" || f.LastTransport != "http" || f.LastReason != service.ReasonBadSignature {
		t.Fatalf("door-1 = %+v, %v", f, ok)
	}
	if f.FirstAt.IsZero() || f.LastAt.Before(f.FirstAt) {
		t.Errorf("timestamps first=%v last=%v", f.FirstAt, f.LastAt)
	}
	if _, ok := m.ForModule("door-3"); ok {
		t.Error("module with no failures reported")
	}

	out := logs.String()
	for _, want := range []string{`module="ac-0000000001d1"`, "peer=10.0.0.7:4000", "transport=grpc", "reason=bad_signature", `module="ac-0000000001d2"`, "reason=missing_signature"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
}

// Module ids come from unauthenticated requests, so they are bounded in
// count, and anything but a chip-derived id is one "unknown" entry: a flood
// of forged ids cannot grow memory, evict a real module's entry, or fill the
// log (SRV-DEV-05).
func TestDeviceAuthMonitor_BoundedAgainstForgedIDs(t *testing.T) {
	logs := &syncBuffer{}
	m := service.NewDeviceAuthMonitor(log.New(logs, "", 0))
	m.RecordFailure("ac-00000000beef", "1.2.3.4:1", "http", service.ReasonBadSignature)
	for i := 0; i < 1000; i++ {
		m.RecordFailure(fmt.Sprintf("forged-%d", i), "1.2.3.4:1", "http", service.ReasonBadSignature)
	}
	m.RecordFailure("", "1.2.3.4:1", "http", service.ReasonBadSignature)
	m.RecordFailure(strings.Repeat("x", 500), "1.2.3.4:1", "http", service.ReasonBadSignature)
	if n := len(m.Snapshot()); n != 2 {
		t.Fatalf("tracking %d entries, want 2 (the real module and unknown)", n)
	}
	if f, ok := m.ForModule("unknown"); !ok || f.Count != 1002 {
		t.Fatalf("unknown = %+v, %v; want 1002 failures", f, ok)
	}
	if _, ok := m.ForModule("ac-00000000beef"); !ok {
		t.Error("the real module's entry was evicted by forged ids")
	}
	if lines := strings.Count(logs.String(), "\n"); lines > 12 {
		t.Errorf("%d log lines for 1003 failures, want one per power of two", lines)
	}

	// The cap still holds for chip-form ids.
	for i := 0; i < 1000; i++ {
		m.RecordFailure(fmt.Sprintf("ac-%012x", i), "1.2.3.4:1", "http", service.ReasonBadSignature)
	}
	if n := len(m.Snapshot()); n != service.MaxTrackedDevices {
		t.Fatalf("tracking %d modules, want the cap of %d", n, service.MaxTrackedDevices)
	}
	if _, ok := m.ForModule(fmt.Sprintf("ac-%012x", 999)); !ok {
		t.Error("newest failure was evicted instead of the oldest")
	}
}

func TestDeviceAuthMonitor_SnapshotNewestFirst(t *testing.T) {
	m := service.NewDeviceAuthMonitor(log.New(&syncBuffer{}, "", 0))
	m.RecordFailure("ac-00000000000a", "p", "grpc", service.ReasonBadSignature)
	time.Sleep(2 * time.Millisecond)
	m.RecordFailure("ac-00000000000b", "p", "grpc", service.ReasonBadSignature)
	s := m.Snapshot()
	if len(s) != 2 || s[0].ModuleID != "ac-00000000000b" || s[1].ModuleID != "ac-00000000000a" {
		t.Fatalf("snapshot order = %+v", s)
	}
}

func TestDeviceAuthMonitor_NilIsSafe(t *testing.T) {
	var m *service.DeviceAuthMonitor
	m.RecordFailure("ac-0000000001d1", "p", "grpc", service.ReasonBadSignature)
	if s := m.Snapshot(); s != nil {
		t.Fatalf("nil monitor snapshot = %v", s)
	}
	if _, ok := m.ForModule("ac-0000000001d1"); ok {
		t.Fatal("nil monitor reported a failure")
	}
}

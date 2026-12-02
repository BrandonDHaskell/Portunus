package service_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// The server and the firmware agree on the module ID derivation through
// proto/testdata/module_id_vectors.txt. The server never computes an ID, but
// checking the derivation here keeps the vectors honest for third-party
// builders, and every vector's ID must commission as the type its prefix
// names.
func TestModuleIDVectors(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(self), "..", "..", "..", "..", "proto", "testdata", "module_id_vectors.txt")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 5 {
			t.Fatalf("malformed vector %q", line)
		}
		prefix, mac, input, digest, id := fields[0], fields[1], fields[2], fields[3], fields[4]
		n++

		if want := prefix + "|" + mac; input != want {
			t.Errorf("%s: hash input %q, want %q", id, input, want)
		}
		sum := sha256.Sum256([]byte(input))
		if got := hex.EncodeToString(sum[:]); got != digest {
			t.Errorf("%s: SHA-256(%q) = %s, vector says %s", id, input, got, digest)
		}
		if want := prefix + "-" + digest[:12]; id != want {
			t.Errorf("module ID %q, want %q", id, want)
		}

		if !service.IsChipModuleID(id) {
			t.Errorf("%s is not accepted as a chip-derived ID", id)
		}
		wantType := map[string]store.ModuleType{"ac": store.ModuleTypeACU, "pm": store.ModuleTypePEU}[prefix]
		if got, ok := service.ModuleTypeFromID(id); !ok || got != wantType {
			t.Errorf("ModuleTypeFromID(%s) = %q, %v; want %q", id, got, ok, wantType)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if n < 10 {
		t.Fatalf("read %d vectors, want at least 10", n)
	}
}

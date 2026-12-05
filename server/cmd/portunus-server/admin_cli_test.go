package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

const cliOldPassword = "the-old-password-1" // never used to sign in; only its hash is compared

// newCLIDB creates a migrated database file with one admin, "root".
func newCLIDB(t *testing.T) (path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "portunus.db")
	conn, err := db.Open(context.Background(), db.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	w := db.NewWorker(conn)
	defer w.Close()
	hash, _ := bcrypt.GenerateFromPassword([]byte(cliOldPassword), bcrypt.MinCost)
	if err := sqlitestore.NewAdminUserStore(conn, w).CreateAdminUser(context.Background(), "uuid-root", "root", string(hash), "admin"); err != nil {
		t.Fatal(err)
	}
	return path
}

// cliState reads back what the tests check, through a fresh connection.
func cliState(t *testing.T, path string) (*store.AdminUserRecord, []store.AuditEntry) {
	t.Helper()
	conn, err := db.OpenExisting(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	w := db.NewWorker(conn)
	defer w.Close()
	u, err := sqlitestore.NewAdminUserStore(conn, w).GetAdminUserByUsername(context.Background(), "root")
	if err != nil {
		t.Fatal(err)
	}
	a, err := sqlitestore.NewAuditStore(conn, w).ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return u, a
}

func runCLI(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = runAdmin(context.Background(), args, &o, &e)
	return code, o.String(), e.String()
}

var passwordLine = regexp.MustCompile(`(?m)^temporary password: ([0-9a-f]+)$`)

func TestAdminCLI_ResetsPassword(t *testing.T) {
	dbPath := newCLIDB(t)
	out := filepath.Join(t.TempDir(), "root.txt")

	code, stdout, stderr := runCLI("reset-password", "--db", dbPath, "--username", "root", "--out", out)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("output file mode %v, want 0600", info.Mode().Perm())
	}
	b, _ := os.ReadFile(out)
	m := passwordLine.FindSubmatch(b)
	if m == nil || len(m[1]) < 32 {
		t.Fatalf("no temporary password in the output file: %q", b)
	}
	pw := string(m[1])
	if strings.Contains(stdout+stderr, pw) {
		t.Error("the temporary password was printed")
	}
	if !strings.Contains(stdout, out) {
		t.Errorf("stdout does not name the output file: %q", stdout)
	}

	u, audit := cliState(t, dbPath)
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(pw)) != nil {
		t.Error("the stored hash does not match the temporary password")
	}
	if !u.MustChangePW {
		t.Error("the account is not forced to change its password")
	}
	if len(audit) != 1 || audit[0].ActorType != store.ActorTypeCLI || audit[0].Action != "admin_user.password_reset" || audit[0].Result != "success" {
		t.Fatalf("audit = %+v", audit)
	}
	if strings.Contains(audit[0].Details, pw) || !strings.Contains(audit[0].Details, `"os_user"`) {
		t.Errorf("audit details = %s", audit[0].Details)
	}
}

func TestAdminCLI_Enable(t *testing.T) {
	dbPath := newCLIDB(t)
	{
		conn, _ := db.OpenExisting(context.Background(), dbPath)
		w := db.NewWorker(conn)
		us := sqlitestore.NewAdminUserStore(conn, w)
		past := time.Now().UTC().Add(-time.Hour)
		_ = us.ArchiveAdminUser(context.Background(), "uuid-root", "", "")
		_ = us.SetAdminUserExpiry(context.Background(), "uuid-root", &past)
		w.Close()
		conn.Close()
	}
	code, stdout, stderr := runCLI("reset-password", "--db", dbPath, "--username", "root", "--out", filepath.Join(t.TempDir(), "pw"), "--enable")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "has been restored") || !strings.Contains(stdout, "expiry had passed") {
		t.Errorf("stdout = %q", stdout)
	}
	u, _ := cliState(t, dbPath)
	if u.Archived || u.ExpiresAt != nil {
		t.Errorf("after --enable: archived=%v expires=%v", u.Archived, u.ExpiresAt)
	}
}

// Every refusal leaves the account as it was and creates nothing.
func TestAdminCLI_Refusals(t *testing.T) {
	dbPath := newCLIDB(t)
	dir := t.TempDir()
	before, _ := cliState(t, dbPath)
	unchanged := func(name string) {
		t.Helper()
		u, _ := cliState(t, dbPath)
		if u.PasswordHash != before.PasswordHash || u.MustChangePW != before.MustChangePW {
			t.Errorf("%s: the account was changed", name)
		}
	}

	// A database that does not exist is not created, nor its directory.
	missing := filepath.Join(dir, "nowhere", "portunus.db")
	out := filepath.Join(dir, "a.txt")
	if code, _, stderr := runCLI("reset-password", "--db", missing, "--username", "root", "--out", out); code != exitError || !strings.Contains(stderr, "does not exist") {
		t.Errorf("missing database: exit %d, %q", code, stderr)
	}
	if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
		t.Error("the missing database's directory was created")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("the output file was left behind after a refusal")
	}

	// An existing --out is never overwritten, a symlink included.
	existing := filepath.Join(dir, "existing.txt")
	_ = os.WriteFile(existing, []byte("keep"), 0o600)
	if code, _, stderr := runCLI("reset-password", "--db", dbPath, "--username", "root", "--out", existing); code != exitError || !strings.Contains(stderr, "already exists") {
		t.Errorf("existing --out: exit %d, %q", code, stderr)
	}
	if b, _ := os.ReadFile(existing); string(b) != "keep" {
		t.Error("an existing --out file was overwritten")
	}
	link := filepath.Join(dir, "link.txt")
	_ = os.Symlink(filepath.Join(dir, "target.txt"), link)
	if code, _, _ := runCLI("reset-password", "--db", dbPath, "--username", "root", "--out", link); code != exitError {
		t.Errorf("symlink --out: exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "target.txt")); !os.IsNotExist(err) {
		t.Error("a symlinked --out was followed")
	}
	unchanged("existing --out")

	// An unknown account: refused, audited, the output file removed.
	out = filepath.Join(dir, "b.txt")
	if code, _, stderr := runCLI("reset-password", "--db", dbPath, "--username", "nobody", "--out", out); code != exitError || !strings.Contains(stderr, `"nobody"`) {
		t.Errorf("unknown user: exit %d, %q", code, stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("the output file was left behind for an unknown user")
	}
	if _, audit := cliState(t, dbPath); len(audit) != 1 || audit[0].Result != "failure" || audit[0].ActorType != store.ActorTypeCLI {
		t.Errorf("unknown user audit = %+v", audit)
	}

	// A schema with a pending migration: the server must apply it first.
	{
		conn, _ := db.OpenExisting(context.Background(), dbPath)
		st, _ := db.CheckSchema(context.Background(), conn)
		_, _ = conn.Exec(`DELETE FROM schema_migrations WHERE version = ?`, st.Latest)
		conn.Close()
	}
	if code, _, stderr := runCLI("reset-password", "--db", dbPath, "--username", "root", "--out", filepath.Join(dir, "c.txt")); code != exitError || !strings.Contains(stderr, "start the server") {
		t.Errorf("pending migration: exit %d, %q", code, stderr)
	}

	// Usage errors.
	for _, args := range [][]string{
		nil, {"bogus"}, {"reset-password"},
		{"reset-password", "--db", dbPath, "--username", "root"}, // no --out
		{"reset-password", "--db", dbPath, "--out", "x"},         // no --username
		{"reset-password", "--nope"},
	} {
		if code, _, _ := runCLI(args...); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

// The command refuses while the server runs, holding the database's lock
// (log archive plan S16), and changes nothing; with the server stopped it
// works.
func TestAdminCLI_RefusesWhileServerRuns(t *testing.T) {
	dbPath := newCLIDB(t)
	before, _ := cliState(t, dbPath)
	release, err := db.Lock(dbPath) // what a running server holds
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "pw")
	code, _, stderr := runCLI("reset-password", "--db", dbPath, "--username", "root", "--out", out)
	if code != exitError || !strings.Contains(stderr, "stop the server first") {
		t.Fatalf("while the server runs: exit %d, %q", code, stderr)
	}
	if u, _ := cliState(t, dbPath); u.PasswordHash != before.PasswordHash {
		t.Error("the account was changed while the server ran")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("an output file was left behind")
	}
	release()
	if code, _, stderr := runCLI("reset-password", "--db", dbPath, "--username", "root", "--out", out); code != exitOK {
		t.Fatalf("with the server stopped: exit %d, %s", code, stderr)
	}
}

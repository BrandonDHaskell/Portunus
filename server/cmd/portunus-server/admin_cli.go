package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// Exit codes of the admin commands.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

const adminUsage = `usage: portunus-server admin reset-password --db PATH --username NAME --out FILE [--enable]
       portunus-server admin compact --db PATH

Break-glass recovery for a console account when no admin can sign in. Run it
on the server host as the portunus user, against the database the server
uses (PORTUNUS_DB_PATH).

  --db PATH        the existing database; it is never created or migrated
  --username NAME  the console account to reset
  --out FILE       where to write the temporary password; must not exist,
                   created readable only by you (0600). The password is never
                   printed.
  --enable         also restore the account if archived, and clear an
                   expiry that has passed

The account must choose a new password at its next sign-in, and every
session it has is ended. The reset is audited as a host command. It refuses
to run while the server is running: stop the server first.

compact rewrites the database to give back the space that archived and
pruned records freed (SQLite VACUUM), with the server stopped. Back up
first; it needs free disk about the size of the database.
`

// runAdmin runs `portunus-server admin ...` and returns the exit code.
func runAdmin(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "compact" {
		return runCompact(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "reset-password" {
		_, _ = fmt.Fprint(stderr, adminUsage)
		return exitUsage
	}
	fs := flag.NewFlagSet("admin reset-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, adminUsage) }
	dbPath := fs.String("db", "", "")
	username := fs.String("username", "", "")
	out := fs.String("out", "", "")
	enable := fs.Bool("enable", false, "")
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	if *dbPath == "" || *username == "" || *out == "" || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "admin reset-password: --db, --username and --out are required")
		_, _ = fmt.Fprint(stderr, adminUsage)
		return exitUsage
	}

	if err := resetPasswordFromHost(ctx, *dbPath, *username, *out, *enable, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "admin reset-password: %v\n", err)
		return exitError
	}
	return exitOK
}

func resetPasswordFromHost(ctx context.Context, dbPath, username, outPath string, enable bool, stdout io.Writer) (err error) {
	release, err := lockForHostCommand(dbPath)
	if err != nil {
		return err
	}
	defer release()

	// Claim the output file before touching the account: if it cannot be
	// written, nothing is reset and no password is lost. O_EXCL also
	// refuses a symlink planted at the path.
	f, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the operator names this file; O_EXCL refuses an existing file or symlink
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; choose a new path (it is never overwritten)", outPath)
		}
		return fmt.Errorf("create %s: %w", outPath, err)
	}
	written := false
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close %s: %w", outPath, cerr)
		}
		if !written {
			_ = os.Remove(outPath)
		}
	}()

	conn, err := db.OpenExisting(ctx, dbPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	writer := db.NewWorker(conn)
	defer writer.Close()

	svc := service.NewAdminUserService(
		sqlitestore.NewAdminUserStore(conn, writer),
		sqlitestore.NewRoleStore(conn, writer),
		sqlitestore.NewSessionStore(conn, writer),
		sqlitestore.NewAuditStore(conn, writer),
	)
	res, err := svc.ResetPasswordFromHost(ctx, hostActor(), username, enable)
	if err != nil {
		if errors.Is(err, service.ErrAdminUserNotFound) {
			return fmt.Errorf("no console account named %q", username)
		}
		return err
	}

	if _, err := fmt.Fprintf(f, "username: %s\ntemporary password: %s\n", username, res.Password); err != nil {
		return fmt.Errorf("the password was reset but could not be written to %s (%w); run the command again", outPath, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("the password was reset but %s could not be synced (%w); run the command again", outPath, err)
	}
	written = true

	_, _ = fmt.Fprintf(stdout, "Reset the password of %q. The temporary password is in %s (mode 0600); delete the file once it has been used.\n", username, outPath)
	_, _ = fmt.Fprintln(stdout, "The account must choose a new password at its next sign-in. Its sessions were ended.")
	if res.Restored {
		_, _ = fmt.Fprintln(stdout, "The account was archived and has been restored.")
	}
	if res.ExpiryCleared {
		_, _ = fmt.Fprintln(stdout, "The account's expiry had passed and has been cleared.")
	}
	return nil
}

// lockForHostCommand takes the database's lock, refusing while the server
// (or another host command) runs (log archive plan S16).
func lockForHostCommand(dbPath string) (func(), error) {
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("database %s does not exist (it is never created here)", dbPath)
	} else if err != nil {
		return nil, fmt.Errorf("database %s: %w", dbPath, err)
	}
	release, err := db.Lock(dbPath)
	if errors.Is(err, db.ErrLocked) {
		return nil, fmt.Errorf("%w: stop the server first (sudo systemctl stop portunus-server), then run this again", err)
	}
	return release, err
}

// hostActor names the operator for the audit entry.
func hostActor() service.HostActor {
	a := service.HostActor{OSUser: os.Getenv("USER")}
	if u, err := user.Current(); err == nil {
		a.OSUser = u.Username
	}
	if h, err := os.Hostname(); err == nil {
		a.Host = h
	}
	return a
}

func runCompact(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("admin compact", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, adminUsage) }
	dbPath := fs.String("db", "", "")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dbPath == "" || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "admin compact: --db is required")
		return exitUsage
	}
	before, after, err := compactFromHost(ctx, *dbPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "admin compact: %v\n", err)
		return exitError
	}
	_, _ = fmt.Fprintf(stdout, "Compacted %s: %d bytes before, %d after.\n", *dbPath, before, after)
	return exitOK
}

func compactFromHost(ctx context.Context, dbPath string) (before, after int64, err error) {
	release, err := lockForHostCommand(dbPath)
	if err != nil {
		return 0, 0, err
	}
	defer release()
	conn, err := db.OpenExisting(ctx, dbPath)
	if err != nil {
		return 0, 0, err
	}
	defer conn.Close()
	size := func() int64 {
		var pages, pageSize int64
		_ = conn.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pages)
		_ = conn.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize)
		return pages * pageSize
	}
	before = size()
	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		return before, 0, fmt.Errorf("vacuum: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return before, 0, fmt.Errorf("checkpoint: %w", err)
	}
	return before, size(), nil
}

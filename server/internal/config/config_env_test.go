package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// clearEnv blanks every PORTUNUS_ variable FromEnv reads so the host
// environment cannot leak into a test.
func clearEnv(t *testing.T) {
	for _, k := range []string{
		"PORTUNUS_ENV", "PORTUNUS_HTTP_ADDR", "PORTUNUS_GRPC_ADDR", "PORTUNUS_DB_PATH",
		"PORTUNUS_KNOWN_MODULES", "PORTUNUS_ALLOW_ALL", "PORTUNUS_HEARTBEAT_RETENTION_DAYS",
		"PORTUNUS_PRUNE_INTERVAL_HOURS", "PORTUNUS_EXPIRY_WORKER_INTERVAL_MINUTES",
		"PORTUNUS_PENDING_TTL_DAYS", "PORTUNUS_TLS_CERT_FILE", "PORTUNUS_TLS_KEY_FILE",
		"PORTUNUS_MODULE_STALE_AFTER_SECONDS",
		"PORTUNUS_HMAC_SECRET", "PORTUNUS_CREDENTIAL_HASH_SECRET", "PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH",
		"PORTUNUS_ACCESS_LOG_ARCHIVE_AFTER_DAYS", "PORTUNUS_AUDIT_LOG_ARCHIVE_AFTER_DAYS", "PORTUNUS_LOG_ARCHIVE_DIR",
	} {
		t.Setenv(k, "")
	}
}

func TestFromEnv_Defaults(t *testing.T) {
	clearEnv(t)
	cfg, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		HTTPAddr: ":8080", Env: EnvLocal, DBPath: "./data/portunus.db",
		HeartbeatRetentionDays: 30, PruneIntervalHours: 6, ExpiryWorkerIntervalMinutes: 60, PendingTTLDays: 7, CredentialArchiveAfterDays: 7,
		ModuleStaleAfterSeconds: 120,
		TimeZone:                time.UTC, // PORTUNUS_TIMEZONE unset
		// Archiving is on by default (audit Q8), beside the database.
		AccessLogArchiveAfterDays: 90, AuditLogArchiveAfterDays: 90, LogArchiveDir: "data/archive",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("defaults:\n got %+v\nwant %+v", cfg, want)
	}
	if cfg.AllowAll || cfg.AllowUnkeyedCredentialHash {
		t.Fatal("a bypass flag defaults to on")
	}
}

func TestFromEnv_ReadsValues(t *testing.T) {
	clearEnv(t)
	t.Setenv("PORTUNUS_ENV", "prod")
	t.Setenv("PORTUNUS_HTTP_ADDR", ":8443")
	t.Setenv("PORTUNUS_GRPC_ADDR", "  :50051 ")
	t.Setenv("PORTUNUS_DB_PATH", "/var/lib/portunus/p.db")
	t.Setenv("PORTUNUS_KNOWN_MODULES", " door-1, ,door-2 ,, ")
	t.Setenv("PORTUNUS_PENDING_TTL_DAYS", "0")
	t.Setenv("PORTUNUS_TLS_CERT_FILE", " /etc/c.pem ")
	t.Setenv("PORTUNUS_HMAC_SECRET", "h")
	t.Setenv("PORTUNUS_CREDENTIAL_HASH_SECRET", "x")

	cfg, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env != EnvProd || cfg.HTTPAddr != ":8443" || cfg.GRPCAddr != ":50051" || cfg.DBPath != "/var/lib/portunus/p.db" ||
		cfg.TLSCertFile != "/etc/c.pem" || cfg.HMACSecret != "h" || cfg.CredentialHashSecret != "x" {
		t.Fatalf("values not read: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.KnownModules, []string{"door-1", "door-2"}) {
		t.Errorf("KnownModules = %q", cfg.KnownModules)
	}
	if cfg.PendingTTLDays != 0 {
		t.Errorf("PendingTTLDays = %d, want 0 (explicit zero disables the sweep)", cfg.PendingTTLDays)
	}
}

func TestFromEnv_RejectsUnknownProfile(t *testing.T) {
	clearEnv(t)
	t.Setenv("PORTUNUS_ENV", "dev")
	if _, err := FromEnv(); err == nil {
		t.Fatal(`PORTUNUS_ENV=dev accepted; "dev" is rejected at startup`)
	}
}

// A set value of the wrong type stops startup: silently using the default
// hides a misconfiguration (PORTUNUS_PENDING_TTL_DAYS=abc would mean 7).
func TestFromEnv_BadIntegersFailStartup(t *testing.T) {
	for _, v := range []string{"abc", "-5", "3.5", "1e3", "0x10", "7 days"} {
		clearEnv(t)
		t.Setenv("PORTUNUS_HEARTBEAT_RETENTION_DAYS", v)
		if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "PORTUNUS_HEARTBEAT_RETENTION_DAYS") {
			t.Errorf("%q: err = %v, want an error naming the variable", v, err)
		}
	}
	clearEnv(t)
	t.Setenv("PORTUNUS_HEARTBEAT_RETENTION_DAYS", " 14 ")
	if cfg, err := FromEnv(); err != nil || cfg.HeartbeatRetentionDays != 14 {
		t.Errorf("padded valid integer: %d, %v", cfg.HeartbeatRetentionDays, err)
	}
}

// The bypass switches accept only an explicit boolean; anything else is an
// error rather than a silent "off" (or a silent "on").
func TestFromEnv_BoolFlags(t *testing.T) {
	valid := map[string]bool{"true": true, "TRUE": true, "True": true, "1": true, " true ": true, "false": false, "FALSE": false, "0": false}
	for v, want := range valid {
		clearEnv(t)
		t.Setenv("PORTUNUS_ALLOW_ALL", v)
		t.Setenv("PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH", v)
		cfg, err := FromEnv()
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if cfg.AllowAll != want || cfg.AllowUnkeyedCredentialHash != want {
			t.Errorf("%q: AllowAll=%v AllowUnkeyed=%v, want %v", v, cfg.AllowAll, cfg.AllowUnkeyedCredentialHash, want)
		}
	}
	for _, v := range []string{"yes", "on", "no", "t", "2", "enabled"} {
		clearEnv(t)
		t.Setenv("PORTUNUS_ALLOW_ALL", v)
		if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "PORTUNUS_ALLOW_ALL") {
			t.Errorf("PORTUNUS_ALLOW_ALL=%q: err = %v, want an error", v, err)
		}
	}
}

func TestFromEnv_ReportsEveryBadVariable(t *testing.T) {
	clearEnv(t)
	t.Setenv("PORTUNUS_PRUNE_INTERVAL_HOURS", "six")
	t.Setenv("PORTUNUS_PENDING_TTL_DAYS", "-1")
	t.Setenv("PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH", "maybe")
	_, err := FromEnv()
	if err == nil {
		t.Fatal("bad values accepted")
	}
	for _, name := range []string{"PORTUNUS_PRUNE_INTERVAL_HOURS", "PORTUNUS_PENDING_TTL_DAYS", "PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not name %s: %v", name, err)
		}
	}
}

func TestValidateProd_ReportsEveryProblem(t *testing.T) {
	err := (Config{Env: EnvProd, AllowAll: true}).Validate()
	if err == nil {
		t.Fatal("unsafe prod config accepted")
	}
	for _, want := range []string{"TLS", "HMAC", "ALLOW_ALL", "credential hash secret"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
	if err := (Config{Env: EnvProd, TLSCertFile: "c", HMACSecret: "h", CredentialHashSecret: "x"}).Validate(); err == nil {
		t.Error("prod with a cert but no key accepted")
	}
}

func TestFromEnv_ModuleStaleAfter(t *testing.T) {
	clearEnv(t)
	cfg, err := FromEnv()
	if err != nil || cfg.ModuleStaleAfterSeconds != 120 {
		t.Fatalf("default: %d, %v; want 120", cfg.ModuleStaleAfterSeconds, err)
	}
	t.Setenv("PORTUNUS_MODULE_STALE_AFTER_SECONDS", " 300 ")
	if cfg, err := FromEnv(); err != nil || cfg.ModuleStaleAfterSeconds != 300 {
		t.Errorf("300: %d, %v", cfg.ModuleStaleAfterSeconds, err)
	}
	// Zero would show every module as stale the moment it reported.
	for _, v := range []string{"0", "-5", "2m", "1.5"} {
		t.Setenv("PORTUNUS_MODULE_STALE_AFTER_SECONDS", v)
		if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "PORTUNUS_MODULE_STALE_AFTER_SECONDS") {
			t.Errorf("%q: err = %v, want an error naming the variable", v, err)
		}
	}
}

func TestFromEnv_TimeZone(t *testing.T) {
	t.Setenv("PORTUNUS_TIMEZONE", "America/Los_Angeles")
	cfg, err := FromEnv()
	if err != nil || cfg.TimeZoneName != "America/Los_Angeles" || cfg.TimeZone.String() != "America/Los_Angeles" {
		t.Fatalf("FromEnv = %v / %v, %v", cfg.TimeZoneName, cfg.TimeZone, err)
	}
	t.Setenv("PORTUNUS_TIMEZONE", "Mars/Olympus_Mons")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "PORTUNUS_TIMEZONE") {
		t.Fatalf("unknown zone: %v, want an error naming PORTUNUS_TIMEZONE", err)
	}
}

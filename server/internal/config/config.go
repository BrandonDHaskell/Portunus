package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Env is the server runtime profile. It selects validation strictness and a
// few runtime behaviours (dev seeding, gRPC reflection). It is NOT the firmware
// profile, which is a separate client-side axis.
type Env string

const (
	// EnvLocal is the localhost iteration profile: relaxed, plain HTTP by
	// default, dev data seeded. Formerly "dev".
	EnvLocal Env = "local"
	// EnvCI exercises the full TLS + gRPC transport against ephemeral,
	// no-secret material so CI has parity with the firmware ci profile.
	// Formerly "test".
	EnvCI Env = "ci"
	// EnvProd is the hardened deployment profile. Validate() rejects an
	// unsafe prod boot.
	EnvProd Env = "prod"
)

func parseEnv(s string) (Env, error) {
	switch Env(strings.ToLower(strings.TrimSpace(s))) {
	case EnvLocal:
		return EnvLocal, nil
	case EnvCI:
		return EnvCI, nil
	case EnvProd:
		return EnvProd, nil
	default:
		return "", fmt.Errorf("PORTUNUS_ENV %q is not valid: must be one of: local, ci, prod", s)
	}
}

type Config struct {
	HTTPAddr string
	GRPCAddr string // e.g. ":50051"; empty means the gRPC listener is disabled

	// DB
	Env    Env
	DBPath string // e.g. "./data/portunus.db"; ":memory:" for an ephemeral DB

	KnownModules []string
	AllowAll     bool

	// Heartbeat retention
	HeartbeatRetentionDays int // 0 = keep forever
	PruneIntervalHours     int // how often the pruner runs (default 6)

	// Expiry worker
	ExpiryWorkerIntervalMinutes int // how often credential expiry sweeps run (default 60)
	PendingTTLDays              int // how many days a credential may wait for a door before it is archived; 0 disables (default 7)
	CredentialArchiveAfterDays  int // how many days a credential stays inactive before it is archived; 0 disables (default 7)

	// ModuleStaleAfterSeconds is how long after its last heartbeat or access
	// request the dashboard shows a module as stale (default 120). Firmware
	// sends a heartbeat every 10 s by default, so 2 minutes rides out a WiFi
	// reconnect without hiding a module that has gone quiet.
	ModuleStaleAfterSeconds int

	// TLS. When both files are set, the server serves HTTPS using them.
	// When unset under the ci profile, the server generates an ephemeral
	// self-signed cert in-process (see EphemeralCert). Under local, unset
	// means plain HTTP.
	TLSCertFile string
	TLSKeyFile  string

	// HMAC request authentication. When non-empty, inbound device POSTs must
	// carry a valid X-Portunus-Sig. Same value as CONFIG_PORTUNUS_HMAC_SECRET
	// in the firmware.
	HMACSecret string

	// CredentialHashSecret keys the HMAC-SHA256 credential-ID hashing.
	// Generate with: openssl rand -hex 32. Required in prod.
	CredentialHashSecret string

	// AllowUnkeyedCredentialHash permits starting without a CredentialHashSecret
	// (resulting in reversible SHA-256 hashes).  Dev/test escape hatch only —
	// never set in production.  Set PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true.
	AllowUnkeyedCredentialHash bool

	// TimeZone is the site's time zone, in which door grant schedules are
	// read (PORTUNUS_TIMEZONE, an IANA name such as America/Los_Angeles).
	// TimeZoneName is "" when the variable is unset; TimeZone is then UTC,
	// which prod refuses so schedules never run on the wrong clock.
	TimeZone     *time.Location
	TimeZoneName string

	// Log archive (docs/log_archive_plan.md): door events and audit entries
	// older than these many days move nightly to one archive file per year
	// in LogArchiveDir. 0 keeps a log in the main database; otherwise at
	// least MinLogArchiveDays. Both default to 90 (audit Q8). LogArchiveDir
	// defaults to archive/ beside the database, and is empty (archiving off)
	// for an in-memory database.
	AccessLogArchiveAfterDays int
	AuditLogArchiveAfterDays  int
	LogArchiveDir             string
}

// MinLogArchiveDays is the shortest non-zero log archive threshold.
const MinLogArchiveDays = 30

// LogArchiveEnabled reports whether the nightly archive job has work.
func (c Config) LogArchiveEnabled() bool {
	return c.LogArchiveDir != "" && (c.AccessLogArchiveAfterDays > 0 || c.AuditLogArchiveAfterDays > 0)
}

// Validate enforces per-profile invariants.
//   - prod: rejects any unsafe configuration (no TLS, no HMAC, AllowAll, no
//     credential hash secret).
//   - ci: requires the gRPC listener so CI actually exercises the transport.
//     ci provides its own TLS cert in-process, so no secret material is required.
//   - local: always valid.
func (c Config) Validate() error {
	if err := c.validateLogArchive(); err != nil {
		return err
	}
	switch c.Env {
	case EnvProd:
		var errs []error
		if c.TLSCertFile == "" || c.TLSKeyFile == "" {
			errs = append(errs, errors.New("prod requires TLS: set PORTUNUS_TLS_CERT_FILE and PORTUNUS_TLS_KEY_FILE"))
		}
		if c.HMACSecret == "" {
			errs = append(errs, errors.New("prod requires HMAC auth: set PORTUNUS_HMAC_SECRET"))
		}
		if c.AllowAll {
			errs = append(errs, errors.New("prod forbids PORTUNUS_ALLOW_ALL=true"))
		}
		if c.CredentialHashSecret == "" {
			errs = append(errs, errors.New("prod requires a credential hash secret: set PORTUNUS_CREDENTIAL_HASH_SECRET"))
		}
		// Presence alone let a placeholder such as "x" boot and then fail
		// every device as Unauthenticated (SRV-CFG-02, hazard #11). Values
		// are never printed.
		if c.HMACSecret != "" && len(c.HMACSecret) < MinSecretLen {
			errs = append(errs, fmt.Errorf("PORTUNUS_HMAC_SECRET is shorter than %d characters: generate one with openssl rand -hex 32", MinSecretLen))
		}
		if c.CredentialHashSecret != "" && len(c.CredentialHashSecret) < MinSecretLen {
			errs = append(errs, fmt.Errorf("PORTUNUS_CREDENTIAL_HASH_SECRET is shorter than %d characters: generate one with openssl rand -hex 32", MinSecretLen))
		}
		if c.HMACSecret != "" && c.HMACSecret == c.CredentialHashSecret {
			errs = append(errs, errors.New("PORTUNUS_HMAC_SECRET and PORTUNUS_CREDENTIAL_HASH_SECRET must differ: the HMAC secret is shared with every module"))
		}
		if c.TimeZoneName == "" {
			errs = append(errs, errors.New("prod requires the site time zone for door schedules: set PORTUNUS_TIMEZONE to an IANA name, e.g. America/Los_Angeles"))
		}
		return errors.Join(errs...)
	case EnvCI:
		var errs []error
		if c.GRPCAddr == "" {
			errs = append(errs, errors.New("ci requires the gRPC listener: set PORTUNUS_GRPC_ADDR (e.g. :50051) so CI exercises the gRPC transport"))
		}
		// A ci server started by mistake on the LAN with allow-all opens
		// every door to every card (SRV-CFG-02).
		if c.AllowAll && (!loopback(c.HTTPAddr) || (c.GRPCAddr != "" && !loopback(c.GRPCAddr))) {
			errs = append(errs, errors.New("ci allows PORTUNUS_ALLOW_ALL=true only on loopback: bind PORTUNUS_HTTP_ADDR and PORTUNUS_GRPC_ADDR to 127.0.0.1 or [::1]"))
		}
		return errors.Join(errs...)
	default:
		return nil
	}
}

// FromEnv reads configuration from environment variables.
// PORTUNUS_ENV defaults to "local"; an unrecognised value is an error.
//
// An unset or empty variable takes its default. A variable that is set but
// cannot be parsed as its type is an error: silently falling back to the
// default would hide a misconfiguration. Every bad variable is reported.
func FromEnv() (Config, error) {
	env, err := parseEnv(getenvDefault("PORTUNUS_ENV", string(EnvLocal)))
	if err != nil {
		return Config{}, err
	}

	var p envParser
	cfg := Config{
		HTTPAddr: getenvDefault("PORTUNUS_HTTP_ADDR", ":8080"),
		GRPCAddr: strings.TrimSpace(os.Getenv("PORTUNUS_GRPC_ADDR")),
		Env:      env,
		DBPath:   getenvDefault("PORTUNUS_DB_PATH", "./data/portunus.db"),

		KnownModules: splitCSV(os.Getenv("PORTUNUS_KNOWN_MODULES")),
		AllowAll:     p.bool("PORTUNUS_ALLOW_ALL"),

		HeartbeatRetentionDays:      p.int("PORTUNUS_HEARTBEAT_RETENTION_DAYS", 30),
		PruneIntervalHours:          p.int("PORTUNUS_PRUNE_INTERVAL_HOURS", 6),
		ExpiryWorkerIntervalMinutes: p.int("PORTUNUS_EXPIRY_WORKER_INTERVAL_MINUTES", 60),
		PendingTTLDays:              p.int("PORTUNUS_PENDING_TTL_DAYS", 7),
		CredentialArchiveAfterDays:  p.int("PORTUNUS_CREDENTIAL_ARCHIVE_AFTER_DAYS", 7),
		ModuleStaleAfterSeconds:     p.positiveInt("PORTUNUS_MODULE_STALE_AFTER_SECONDS", 120),

		TLSCertFile:                strings.TrimSpace(os.Getenv("PORTUNUS_TLS_CERT_FILE")),
		TLSKeyFile:                 strings.TrimSpace(os.Getenv("PORTUNUS_TLS_KEY_FILE")),
		HMACSecret:                 os.Getenv("PORTUNUS_HMAC_SECRET"),
		CredentialHashSecret:       os.Getenv("PORTUNUS_CREDENTIAL_HASH_SECRET"),
		AllowUnkeyedCredentialHash: p.bool("PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH"),
	}
	cfg.TimeZoneName, cfg.TimeZone = p.timeZone("PORTUNUS_TIMEZONE")
	cfg.AccessLogArchiveAfterDays = p.int("PORTUNUS_ACCESS_LOG_ARCHIVE_AFTER_DAYS", 90)
	cfg.AuditLogArchiveAfterDays = p.int("PORTUNUS_AUDIT_LOG_ARCHIVE_AFTER_DAYS", 90)
	cfg.LogArchiveDir = strings.TrimSpace(os.Getenv("PORTUNUS_LOG_ARCHIVE_DIR"))
	if cfg.LogArchiveDir == "" && cfg.DBPath != ":memory:" && !strings.Contains(cfg.DBPath, "mode=memory") {
		cfg.LogArchiveDir = filepath.Join(filepath.Dir(cfg.DBPath), "archive")
	}
	if len(p.errs) > 0 {
		return Config{}, errors.Join(p.errs...)
	}
	return cfg, nil
}

func getenvDefault(key, def string) string {
	v := os.Getenv(key)
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// envParser reads typed variables and collects every parse error, so one
// startup reports all misconfigured variables at once. Only non-secret
// variables go through it, so echoing the bad value is safe.
type envParser struct{ errs []error }

// int reads a non-negative base-10 integer, or def when unset.
func (p *envParser) int(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		p.errs = append(p.errs, fmt.Errorf("%s=%q: must be a non-negative whole number", key, v))
		return def
	}
	return n
}

// positiveInt reads a base-10 integer of at least 1, or def when unset, for
// values where zero would be meaningless rather than "disabled".
func (p *envParser) positiveInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		p.errs = append(p.errs, fmt.Errorf("%s=%q: must be a whole number of at least 1", key, v))
		return def
	}
	return n
}

// bool reads true/false/1/0 (case-insensitive), or false when unset.
func (p *envParser) bool(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch v {
	case "":
		return false
	case "true", "1":
		return true
	case "false", "0":
		return false
	}
	p.errs = append(p.errs, fmt.Errorf("%s=%q: must be true, false, 1 or 0", key, v))
	return false
}

func splitCSV(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// timeZone reads an IANA time zone name. Unset means UTC and returns "" as
// the name; an unknown name is an error.
func (p *envParser) timeZone(key string) (string, *time.Location) {
	name := strings.TrimSpace(os.Getenv(key))
	if name == "" {
		return "", time.UTC
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		p.errs = append(p.errs, fmt.Errorf("%s=%q is not an IANA time zone name: %w", key, name, err))
		return name, time.UTC
	}
	return name, loc
}

// AuditSummary is the configuration the server started with, for its
// system.start audit entry (audit Q10). Secrets appear only as whether they
// are set, never their values.
func (c Config) AuditSummary() map[string]any {
	return map[string]any{
		"env":                            string(c.Env),
		"http_addr":                      c.HTTPAddr,
		"grpc_addr":                      c.GRPCAddr,
		"db_path":                        c.DBPath,
		"tls_cert_file":                  c.TLSCertFile,
		"allow_all":                      c.AllowAll,
		"allow_unkeyed_credential_hash":  c.AllowUnkeyedCredentialHash,
		"hmac_secret_set":                c.HMACSecret != "",
		"credential_hash_secret_set":     c.CredentialHashSecret != "",
		"time_zone":                      c.TimeZoneName,
		"known_modules":                  len(c.KnownModules),
		"heartbeat_retention_days":       c.HeartbeatRetentionDays,
		"prune_interval_hours":           c.PruneIntervalHours,
		"expiry_worker_interval_minutes": c.ExpiryWorkerIntervalMinutes,
		"pending_ttl_days":               c.PendingTTLDays,
		"credential_archive_after_days":  c.CredentialArchiveAfterDays,
		"access_log_archive_after_days":  c.AccessLogArchiveAfterDays,
		"audit_log_archive_after_days":   c.AuditLogArchiveAfterDays,
		"log_archive_dir":                c.LogArchiveDir,
		"module_stale_after_seconds":     c.ModuleStaleAfterSeconds,
	}
}

// validateLogArchive applies in every profile: a threshold under the
// minimum would archive records still needed day to day.
func (c Config) validateLogArchive() error {
	var errs []error
	for name, v := range map[string]int{
		"PORTUNUS_ACCESS_LOG_ARCHIVE_AFTER_DAYS": c.AccessLogArchiveAfterDays,
		"PORTUNUS_AUDIT_LOG_ARCHIVE_AFTER_DAYS":  c.AuditLogArchiveAfterDays,
	} {
		if v < 0 || (v > 0 && v < MinLogArchiveDays) {
			errs = append(errs, fmt.Errorf("%s must be 0 (keep in the main database) or at least %d", name, MinLogArchiveDays))
		}
	}
	return errors.Join(errs...)
}

// MinSecretLen is the shortest prod secret accepted: openssl rand -hex 32
// gives 64 characters.
const MinSecretLen = 32

// loopback reports whether a listen address binds only the loopback
// interface. An empty host (":8080") binds every interface.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

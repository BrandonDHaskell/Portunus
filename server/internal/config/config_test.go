package config

import (
	"strings"
	"testing"
)

func TestParseEnvRejectsLegacyNames(t *testing.T) {
	for _, bad := range []string{"dev", "test", "staging", ""} {
		if _, err := parseEnv(bad); err == nil {
			t.Errorf("parseEnv(%q) = nil error, want error", bad)
		}
	}
	for _, good := range []string{"local", "CI", " prod "} {
		if _, err := parseEnv(good); err != nil {
			t.Errorf("parseEnv(%q) returned error: %v", good, err)
		}
	}
}

func TestValidateProd(t *testing.T) {
	hmacSecret, hashSecret := strings.Repeat("h", MinSecretLen), strings.Repeat("x", MinSecretLen)
	ok := Config{Env: EnvProd, TLSCertFile: "c", TLSKeyFile: "k", HMACSecret: hmacSecret, CredentialHashSecret: hashSecret, TimeZoneName: "America/Los_Angeles"}
	if err := ok.Validate(); err != nil {
		t.Errorf("complete prod config rejected: %v", err)
	}
	noZone := ok
	noZone.TimeZoneName = ""
	if err := noZone.Validate(); err == nil || !strings.Contains(err.Error(), "PORTUNUS_TIMEZONE") {
		t.Errorf("prod without a time zone: %v, want an error naming PORTUNUS_TIMEZONE", err)
	}
	if err := (Config{Env: EnvProd}).Validate(); err == nil {
		t.Error("empty prod config accepted, want error")
	}
	allowAll := ok
	allowAll.AllowAll = true
	if err := allowAll.Validate(); err == nil {
		t.Error("prod with AllowAll accepted, want error")
	}

	// A placeholder secret, or the same value for both, boots no longer
	// (SRV-CFG-02); the message never holds the value.
	short := ok
	short.HMACSecret = "x"
	if err := short.Validate(); err == nil || !strings.Contains(err.Error(), "PORTUNUS_HMAC_SECRET is shorter") {
		t.Errorf("short HMAC secret: %v", err)
	}
	same := ok
	same.CredentialHashSecret = same.HMACSecret
	if err := same.Validate(); err == nil || !strings.Contains(err.Error(), "must differ") || strings.Contains(err.Error(), hmacSecret) {
		t.Errorf("identical secrets: %v", err)
	}
}

// Allow-all under ci is refused unless both listeners are on loopback.
func TestValidateCIAllowAllOnlyOnLoopback(t *testing.T) {
	for _, tc := range []struct {
		http, grpc string
		ok         bool
	}{
		{"127.0.0.1:8080", "127.0.0.1:50051", true},
		{"[::1]:8080", "localhost:50051", true},
		{":8080", "127.0.0.1:50051", false},
		{"127.0.0.1:8080", ":50051", false},
		{"10.0.0.5:8080", "127.0.0.1:50051", false},
	} {
		err := (Config{Env: EnvCI, AllowAll: true, HTTPAddr: tc.http, GRPCAddr: tc.grpc}).Validate()
		if (err == nil) != tc.ok {
			t.Errorf("http %s grpc %s: err %v, want ok=%v", tc.http, tc.grpc, err, tc.ok)
		}
	}
}

func TestValidateCIRequiresGRPC(t *testing.T) {
	if err := (Config{Env: EnvCI}).Validate(); err == nil {
		t.Error("ci without GRPCAddr accepted, want error")
	}
	if err := (Config{Env: EnvCI, GRPCAddr: ":50051"}).Validate(); err != nil {
		t.Errorf("ci with GRPCAddr rejected: %v", err)
	}
}

func TestValidateLocalLenient(t *testing.T) {
	if err := (Config{Env: EnvLocal}).Validate(); err != nil {
		t.Errorf("local config rejected: %v", err)
	}
}

func TestDefaultProfileIsLocal(t *testing.T) {
	t.Setenv("PORTUNUS_ENV", "")
	cfg, err := FromEnv()
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	if cfg.Env != EnvLocal {
		t.Errorf("default Env = %q, want %q", cfg.Env, EnvLocal)
	}
}

// The startup audit entry names whether each secret is set and never holds
// its value.
func TestAuditSummary_NoSecrets(t *testing.T) {
	c := Config{Env: EnvProd, HMACSecret: "hmac-value-that-must-not-leak", CredentialHashSecret: "hash-value-that-must-not-leak"}
	s := c.AuditSummary()
	for k, v := range s {
		if str, ok := v.(string); ok && strings.Contains(str, "must-not-leak") {
			t.Errorf("%s holds a secret value", k)
		}
	}
	if s["hmac_secret_set"] != true || s["credential_hash_secret_set"] != true {
		t.Errorf("secret presence = %v, %v", s["hmac_secret_set"], s["credential_hash_secret_set"])
	}
}

// A log archive threshold is 0 or at least 30 days, in every profile.
func TestValidateLogArchiveThresholds(t *testing.T) {
	for _, tc := range []struct {
		days int
		ok   bool
	}{{0, true}, {30, true}, {90, true}, {29, false}, {1, false}, {-1, false}} {
		err := (Config{Env: EnvLocal, AccessLogArchiveAfterDays: tc.days}).Validate()
		if (err == nil) != tc.ok {
			t.Errorf("access log %d days: %v, want ok=%v", tc.days, err, tc.ok)
		}
		err = (Config{Env: EnvLocal, AuditLogArchiveAfterDays: tc.days}).Validate()
		if (err == nil) != tc.ok {
			t.Errorf("audit log %d days: %v, want ok=%v", tc.days, err, tc.ok)
		}
	}
}

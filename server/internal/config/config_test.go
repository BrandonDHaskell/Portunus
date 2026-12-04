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
	ok := Config{Env: EnvProd, TLSCertFile: "c", TLSKeyFile: "k", HMACSecret: "h", CredentialHashSecret: "x", TimeZoneName: "America/Los_Angeles"}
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
	if err := (Config{Env: EnvProd, TLSCertFile: "c", TLSKeyFile: "k", HMACSecret: "h", CredentialHashSecret: "x", AllowAll: true}).Validate(); err == nil {
		t.Error("prod with AllowAll accepted, want error")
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

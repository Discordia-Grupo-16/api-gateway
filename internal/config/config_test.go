package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
)

// setEnv applies the given variables for the duration of the test.
func setEnv(t *testing.T, values map[string]string) {
	t.Helper()
	for key, value := range values {
		t.Setenv(key, value)
	}
}

func TestLoadAppliesDocumentedDefaults(t *testing.T) {
	setEnv(t, map[string]string{"JWT_SECRET": "secret"})

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() = %v, want no error", err)
	}

	if cfg.Environment != config.EnvDevelopment {
		t.Errorf("ENVIRONMENT default = %q, want %q", cfg.Environment, config.EnvDevelopment)
	}
	if cfg.Host != "0.0.0.0" {
		t.Errorf("HOST default = %q, want %q", cfg.Host, "0.0.0.0")
	}
	if cfg.Port != "8080" {
		t.Errorf("PORT default = %q, want %q", cfg.Port, "8080")
	}
	if cfg.Addr() != "0.0.0.0:8080" {
		t.Errorf("Addr() = %q, want %q", cfg.Addr(), "0.0.0.0:8080")
	}
	if cfg.JWT.Algorithm != config.AlgHS256 {
		t.Errorf("JWT_ALGORITHM default = %q, want %q", cfg.JWT.Algorithm, config.AlgHS256)
	}
	if cfg.TrustProxyHeaders {
		t.Error("TRUST_PROXY_HEADERS must default to false: trusting it while directly exposed is unsafe")
	}
	if cfg.CircuitBreaker.FailureThreshold != 5 || cfg.CircuitBreaker.Cooldown != 30*time.Second ||
		cfg.CircuitBreaker.MaxProbes != 1 {
		t.Errorf("circuit breaker defaults = %+v, want 5 failures / 30s / 1 probe", cfg.CircuitBreaker)
	}
	if cfg.UpstreamTimeout != 5*time.Second {
		t.Errorf("UPSTREAM_TIMEOUT default = %v, want the 5s of ADR-0009", cfg.UpstreamTimeout)
	}
	if cfg.IsProduction() {
		t.Error("IsProduction() = true for the development default")
	}
}

func TestLoadReadsOverrides(t *testing.T) {
	setEnv(t, map[string]string{
		"ENVIRONMENT":          config.EnvProduction,
		"HOST":                 "127.0.0.1",
		"PORT":                 "9000",
		"LOG_LEVEL":            "debug",
		"SHUTDOWN_TIMEOUT":     "5s",
		"UPSTREAM_TIMEOUT":     "2s",
		"TRUST_PROXY_HEADERS":  "true",
		"CORS_ALLOWED_ORIGINS": "http://a.test, http://b.test ,",
		"JWT_SECRET":           "secret",
		"RATE_LIMIT_REQUESTS":  "42",
		"RATE_LIMIT_WINDOW":    "30s",

		"CIRCUIT_BREAKER_FAILURE_THRESHOLD": "9",
		"CIRCUIT_BREAKER_COOLDOWN":          "90s",
		"CIRCUIT_BREAKER_MAX_PROBES":        "3",
	})

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() = %v, want no error", err)
	}

	if !cfg.IsProduction() {
		t.Error("IsProduction() = false, want true")
	}
	if cfg.Addr() != "127.0.0.1:9000" {
		t.Errorf("Addr() = %q, want %q", cfg.Addr(), "127.0.0.1:9000")
	}
	if cfg.ShutdownTimeout != 5*time.Second || cfg.UpstreamTimeout != 2*time.Second {
		t.Errorf("durations = %v/%v, want 5s/2s", cfg.ShutdownTimeout, cfg.UpstreamTimeout)
	}
	if !cfg.TrustProxyHeaders {
		t.Error("TRUST_PROXY_HEADERS = false, want true")
	}
	if got := cfg.CORS.AllowedOrigins; len(got) != 2 || got[0] != "http://a.test" || got[1] != "http://b.test" {
		t.Errorf("CORS origins = %#v, want the two entries trimmed and the blank dropped", got)
	}
	if cfg.RateLimit.Requests != 42 || cfg.RateLimit.Window != 30*time.Second {
		t.Errorf("rate limit = %d/%v, want 42/30s", cfg.RateLimit.Requests, cfg.RateLimit.Window)
	}
	if cfg.CircuitBreaker.FailureThreshold != 9 || cfg.CircuitBreaker.Cooldown != 90*time.Second ||
		cfg.CircuitBreaker.MaxProbes != 3 {
		t.Errorf("circuit breaker = %+v, want 9 failures / 90s / 3 probes", cfg.CircuitBreaker)
	}
}

func TestLoadFallsBackOnUnparseableValues(t *testing.T) {
	setEnv(t, map[string]string{
		"SHUTDOWN_TIMEOUT":    "not-a-duration",
		"RATE_LIMIT_REQUESTS": "not-a-number",
		"RATE_LIMIT_ENABLED":  "not-a-bool",
		"JWT_SECRET":          "secret",
	})

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() = %v, want no error", err)
	}

	if cfg.ShutdownTimeout != 15*time.Second {
		t.Errorf("SHUTDOWN_TIMEOUT = %v, want the 15s default", cfg.ShutdownTimeout)
	}
	if cfg.RateLimit.Requests != 300 {
		t.Errorf("RATE_LIMIT_REQUESTS = %d, want the 300 default", cfg.RateLimit.Requests)
	}
	if !cfg.RateLimit.Enabled {
		t.Error("RATE_LIMIT_ENABLED = false, want the true default")
	}
}

func TestValidationReportsEveryProblemAtOnce(t *testing.T) {
	setEnv(t, map[string]string{
		"ENVIRONMENT":   "staging",
		"PORT":          "70000",
		"LOG_LEVEL":     "loud",
		"JWT_ALGORITHM": "HS512",
	})

	_, err := config.Load()
	if err == nil {
		t.Fatal("Load() = nil, want a validation error")
	}

	for _, want := range []string{"ENVIRONMENT", "PORT", "LOG_LEVEL", "JWT_ALGORITHM"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s; a misconfigured deployment should learn everything at once:\n%v", want, err)
		}
	}
}

func TestCircuitBreakerValuesAreValidated(t *testing.T) {
	setEnv(t, map[string]string{
		"JWT_SECRET":                        "secret",
		"CIRCUIT_BREAKER_FAILURE_THRESHOLD": "0",
		"CIRCUIT_BREAKER_MAX_PROBES":        "-1",
	})

	_, err := config.Load()
	if err == nil {
		t.Fatal("Load() = nil, want a breaker that never closes to be rejected")
	}
	for _, want := range []string{"CIRCUIT_BREAKER_FAILURE_THRESHOLD", "CIRCUIT_BREAKER_MAX_PROBES"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s:\n%v", want, err)
		}
	}
}

func TestSecretIsRequiredForHS256(t *testing.T) {
	setEnv(t, map[string]string{"JWT_ALGORITHM": "HS256"})

	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
		t.Fatalf("Load() = %v, want it to demand JWT_SECRET", err)
	}
}

func TestJWKSURLIsRequiredForRS256(t *testing.T) {
	setEnv(t, map[string]string{"JWT_ALGORITHM": "RS256"})

	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "JWT_JWKS_URL") {
		t.Fatalf("Load() = %v, want it to demand JWT_JWKS_URL", err)
	}
}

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
		"BUS_DRIVER":    "carrier-pigeon",
	})

	_, err := config.Load()
	if err == nil {
		t.Fatal("Load() = nil, want a validation error")
	}

	for _, want := range []string{"ENVIRONMENT", "PORT", "LOG_LEVEL", "JWT_ALGORITHM", "BUS_DRIVER"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s; a misconfigured deployment should learn everything at once:\n%v", want, err)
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

func TestRabbitMQDriverIsAcceptedWithoutItsOwnVariables(t *testing.T) {
	// BUS_DRIVER=rabbitmq defers to the shared pub/sub client's own config
	// (RABBITMQ_URL, SERVICE_NAME, ...), validated when bus.New actually
	// connects. Duplicating that validation here would drift the moment
	// INF-06 adds a variable, so this layer only checks the driver name.
	setEnv(t, map[string]string{"JWT_SECRET": "secret", "BUS_DRIVER": "rabbitmq"})

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() = %v, want rabbitmq accepted at this layer", err)
	}
	if cfg.Bus.Driver != config.BusRabbitMQ {
		t.Errorf("Bus.Driver = %q, want %q", cfg.Bus.Driver, config.BusRabbitMQ)
	}
}

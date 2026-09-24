// Package config loads and validates the gateway configuration.
//
// Every setting comes from an environment variable: nothing is hardcoded and
// nothing is read from a committed file. See .env.example for the full list.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Supported values for the ENVIRONMENT variable.
const (
	EnvDevelopment = "development"
	EnvProduction  = "production"
)

// Supported values for the JWT_ALGORITHM variable.
const (
	AlgHS256 = "HS256"
	AlgRS256 = "RS256"
)

// Supported values for the BUS_DRIVER variable.
const (
	BusNoop     = "noop"
	BusLog      = "log"
	BusRabbitMQ = "rabbitmq"
)

// Config holds the complete runtime configuration of the gateway.
type Config struct {
	Environment     string
	Host            string
	Port            string
	LogLevel        string
	ShutdownTimeout time.Duration

	RoutesFile      string
	UpstreamTimeout time.Duration

	// TrustProxyHeaders enables reading the client address from
	// X-Forwarded-For. Only enable it when a trusted load balancer sets it.
	TrustProxyHeaders bool

	JWT       JWT
	CORS      CORS
	Bus       Bus
	Redis     Redis
	RateLimit RateLimit
}

// RateLimit is the coarse allowance applied to every request before routing.
// Individual routes tighten it further through the route table.
type RateLimit struct {
	Enabled  bool
	Requests int
	Window   time.Duration
	Burst    int
}

// JWT holds the settings used to verify the access tokens issued by `identity`.
type JWT struct {
	Algorithm string
	Secret    string
	Issuer    string
	Audience  string
	JWKSURL   string
	ClockSkew time.Duration
}

// CORS holds the browser origins allowed to call the gateway.
type CORS struct {
	AllowedOrigins []string
}

// Bus holds the settings of the Pub/Sub publisher.
type Bus struct {
	Driver   string
	URL      string
	Exchange string
}

// Redis holds the connection settings for the shared Redis used by the token
// revocation blacklist (ADR-0010).
type Redis struct {
	Host     string
	Port     string
	Password string
	DB       int
}

// Addr returns the "host:port" dial address for the Redis client.
func (r Redis) Addr() string {
	return r.Host + ":" + r.Port
}

// Addr returns the "host:port" the HTTP server must listen on.
func (c Config) Addr() string {
	return c.Host + ":" + c.Port
}

// IsProduction reports whether the gateway runs with production settings.
func (c Config) IsProduction() bool {
	return c.Environment == EnvProduction
}

// Load reads the configuration from the environment, applies the documented
// defaults and validates the result. It reports every problem found at once so
// a misconfigured deployment fails fast with a complete diagnosis.
func Load() (Config, error) {
	cfg := Config{
		Environment:     env("ENVIRONMENT", EnvDevelopment),
		Host:            env("HOST", "0.0.0.0"),
		Port:            env("PORT", "8080"),
		LogLevel:        env("LOG_LEVEL", "info"),
		ShutdownTimeout: duration("SHUTDOWN_TIMEOUT", 15*time.Second),

		RoutesFile:      env("ROUTES_FILE", "configs/routes.yaml"),
		UpstreamTimeout: duration("UPSTREAM_TIMEOUT", 30*time.Second),

		JWT: JWT{
			Algorithm: strings.ToUpper(env("JWT_ALGORITHM", AlgHS256)),
			Secret:    env("JWT_SECRET", ""),
			Issuer:    env("JWT_ISSUER", ""),
			Audience:  env("JWT_AUDIENCE", ""),
			JWKSURL:   env("JWT_JWKS_URL", ""),
			ClockSkew: duration("JWT_CLOCK_SKEW", 30*time.Second),
		},
		CORS: CORS{
			AllowedOrigins: list("CORS_ALLOWED_ORIGINS"),
		},
		Bus: Bus{
			Driver:   strings.ToLower(env("BUS_DRIVER", BusLog)),
			URL:      env("BUS_URL", ""),
			Exchange: env("BUS_EXCHANGE", "discordia.events"),
		},
		Redis: Redis{
			Host:     env("REDIS_HOST", ""),
			Port:     env("REDIS_PORT", ""),
			Password: env("REDIS_PASSWORD", ""),
			DB:       number("REDIS_DB", 0),
		},
		RateLimit: RateLimit{
			Enabled:  boolean("RATE_LIMIT_ENABLED", true),
			Requests: number("RATE_LIMIT_REQUESTS", 300),
			Window:   duration("RATE_LIMIT_WINDOW", time.Minute),
			Burst:    number("RATE_LIMIT_BURST", 0),
		},
		TrustProxyHeaders: boolean("TRUST_PROXY_HEADERS", false),
	}

	return cfg, cfg.validate()
}

// validate returns the accumulated list of configuration problems, or nil.
func (c Config) validate() error {
	var problems []error

	if c.Environment != EnvDevelopment && c.Environment != EnvProduction {
		problems = append(problems, fmt.Errorf(
			"ENVIRONMENT must be %q or %q, got %q", EnvDevelopment, EnvProduction, c.Environment))
	}

	if c.Host == "" {
		problems = append(problems, errors.New("HOST must not be empty"))
	}

	if port, err := strconv.Atoi(c.Port); err != nil || port < 1 || port > 65535 {
		problems = append(problems, fmt.Errorf("PORT must be a number between 1 and 65535, got %q", c.Port))
	}

	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		problems = append(problems, fmt.Errorf(
			"LOG_LEVEL must be one of debug, info, warn, error; got %q", c.LogLevel))
	}

	if c.RoutesFile == "" {
		problems = append(problems, errors.New("ROUTES_FILE must not be empty"))
	}

	switch c.JWT.Algorithm {
	case AlgHS256:
		if c.JWT.Secret == "" {
			problems = append(problems, errors.New("JWT_SECRET is required when JWT_ALGORITHM is HS256"))
		}
	case AlgRS256:
		if c.JWT.JWKSURL == "" {
			problems = append(problems, errors.New("JWT_JWKS_URL is required when JWT_ALGORITHM is RS256"))
		}
	default:
		problems = append(problems, fmt.Errorf(
			"JWT_ALGORITHM must be %q or %q, got %q", AlgHS256, AlgRS256, c.JWT.Algorithm))
	}

	if c.RateLimit.Enabled && c.RateLimit.Requests <= 0 {
		problems = append(problems, errors.New("RATE_LIMIT_REQUESTS must be greater than 0 when rate limiting is enabled"))
	}

	switch c.Bus.Driver {
	case BusNoop, BusLog:
	case BusRabbitMQ:
		if c.Bus.URL == "" {
			problems = append(problems, errors.New("BUS_URL is required when BUS_DRIVER is rabbitmq"))
		}
	default:
		problems = append(problems, fmt.Errorf(
			"BUS_DRIVER must be one of %q, %q, %q; got %q", BusNoop, BusLog, BusRabbitMQ, c.Bus.Driver))
	}

	return errors.Join(problems...)
}

// env returns the value of key, or fallback when it is unset or empty.
func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

// duration parses key as a Go duration, falling back on an unset or invalid value.
func duration(key string, fallback time.Duration) time.Duration {
	value, err := time.ParseDuration(env(key, ""))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

// boolean parses key as a boolean, falling back on an unset or invalid value.
func boolean(key string, fallback bool) bool {
	value, err := strconv.ParseBool(env(key, ""))
	if err != nil {
		return fallback
	}
	return value
}

// number parses key as an integer, falling back on an unset or invalid value.
func number(key string, fallback int) int {
	value, err := strconv.Atoi(env(key, ""))
	if err != nil {
		return fallback
	}
	return value
}

// list splits key on commas, trimming blanks. It returns nil when key is unset.
func list(key string) []string {
	raw := env(key, "")
	if raw == "" {
		return nil
	}

	var items []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

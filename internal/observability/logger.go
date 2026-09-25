// Package observability provides the gateway's structured logger and the
// request correlation identifier that ties a single client call to the log
// lines it produces across every component it touches.
package observability

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/rs/zerolog"
)

// RequestIDHeader is the header the gateway reads an incoming correlation id
// from, and the one it sets on both the upstream request and the client
// response. Downstream services are expected to propagate it unchanged.
const RequestIDHeader = "X-Request-ID"

// CorrelationIDHeader is the header the gateway uses to forward the same
// correlation id to every upstream (SCRUM-141). It carries the identical value
// as RequestIDHeader; the name differs because `community` and `chat` read
// X-Correlation-Id specifically, not X-Request-ID, which they do not know
// about. The id is always a UUID: the bus rejects any other correlationId.
const CorrelationIDHeader = "X-Correlation-Id"

// contextKey is unexported so no other package can collide with our keys.
type contextKey int

const (
	requestIDKey contextKey = iota
	loggerKey
)

// NewLogger builds the root logger. Production emits JSON for log aggregation;
// development emits a human readable console format.
func NewLogger(level, environment string, out io.Writer) zerolog.Logger {
	if out == nil {
		out = os.Stdout
	}

	parsed, err := zerolog.ParseLevel(level)
	if err != nil {
		parsed = zerolog.InfoLevel
	}

	if environment != "production" {
		out = zerolog.ConsoleWriter{Out: out, TimeFormat: time.RFC3339}
	}

	return zerolog.New(out).Level(parsed).With().Timestamp().Str("service", "api-gateway").Logger()
}

// WithRequestID returns a copy of ctx carrying the given correlation id.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey, id)
}

// RequestID returns the correlation id stored in ctx, or "" when there is none.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

// WithLogger returns a copy of ctx carrying a request scoped logger.
func WithLogger(ctx context.Context, logger zerolog.Logger) context.Context {
	return context.WithValue(ctx, loggerKey, logger)
}

// Logger returns the request scoped logger stored in ctx. When ctx carries no
// logger it returns a disabled one, so callers never have to nil check.
func Logger(ctx context.Context) zerolog.Logger {
	if logger, ok := ctx.Value(loggerKey).(zerolog.Logger); ok {
		return logger
	}
	return zerolog.Nop()
}

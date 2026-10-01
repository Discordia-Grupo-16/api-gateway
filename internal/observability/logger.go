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

// CorrelationIDHeader is the header the gateway sets on both the upstream
// request and the client response, named as ADR-0009 §4 requires. Services
// copy its value into the `correlationId` of every event that derives from
// the request, which is what makes one user action traceable across all eight
// of them.
// It is also the name `community` and `chat` read (SCRUM-141), so the single
// header serves both the client and every upstream. The id is always a UUID:
// the bus rejects any other correlationId.
const CorrelationIDHeader = "X-Correlation-Id"

// contextKey is unexported so no other package can collide with our keys.
type contextKey int

const (
	correlationIDKey contextKey = iota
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

// WithCorrelationID returns a copy of ctx carrying the given correlation id.
func WithCorrelationID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, correlationIDKey, id)
}

// CorrelationID returns the correlation id stored in ctx, or "" when there is
// none.
func CorrelationID(ctx context.Context) string {
	id, _ := ctx.Value(correlationIDKey).(string)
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

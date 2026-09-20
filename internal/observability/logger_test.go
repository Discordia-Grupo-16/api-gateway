package observability_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/rs/zerolog"
)

func TestNewLoggerHonoursLevelAndEnvironment(t *testing.T) {
	var sink bytes.Buffer
	logger := observability.NewLogger("warn", "production", &sink)

	logger.Info().Msg("should be filtered out")
	logger.Warn().Msg("should be recorded")

	logged := sink.String()
	if strings.Contains(logged, "filtered out") {
		t.Error("an info line survived a warn level logger")
	}
	if !strings.Contains(logged, "should be recorded") {
		t.Error("the warn line was not recorded")
	}
	if !strings.Contains(logged, `"service":"api-gateway"`) {
		t.Errorf("production output is not structured JSON tagged with the service: %s", logged)
	}
}

func TestNewLoggerFallsBackOnAnUnknownLevel(t *testing.T) {
	var sink bytes.Buffer
	logger := observability.NewLogger("loud", "production", &sink)

	logger.Info().Msg("info survives at the default level")
	logger.Debug().Msg("debug does not")

	logged := sink.String()
	if !strings.Contains(logged, "info survives") {
		t.Error("the default level is not info")
	}
	if strings.Contains(logged, "debug does not") {
		t.Error("debug was emitted at the default level")
	}
}

func TestDevelopmentUsesTheConsoleWriter(t *testing.T) {
	var sink bytes.Buffer
	logger := observability.NewLogger("info", "development", &sink)

	logger.Info().Msg("hello")

	if strings.HasPrefix(strings.TrimSpace(sink.String()), "{") {
		t.Errorf("development output is raw JSON, want the human readable console format: %s", sink.String())
	}
}

func TestCorrelationIDTravelsThroughTheContext(t *testing.T) {
	if got := observability.CorrelationID(context.Background()); got != "" {
		t.Errorf("CorrelationID() = %q on a bare context, want empty", got)
	}

	ctx := observability.WithCorrelationID(context.Background(), "req-1")
	if got := observability.CorrelationID(ctx); got != "req-1" {
		t.Errorf("CorrelationID() = %q, want %q", got, "req-1")
	}
}

func TestLoggerFromContextIsAlwaysUsable(t *testing.T) {
	// A caller must never have to nil check, so a bare context yields a
	// disabled logger rather than nothing.
	disabled := observability.Logger(context.Background())
	disabled.Info().Msg("this must not panic")

	var sink bytes.Buffer
	ctx := observability.WithLogger(context.Background(), zerolog.New(&sink))

	logger := observability.Logger(ctx)
	logger.Info().Msg("recorded")

	if !strings.Contains(sink.String(), "recorded") {
		t.Error("the context logger did not reach its sink")
	}
}

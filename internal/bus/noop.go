package bus

import (
	"context"

	"github.com/rs/zerolog"
)

// NoopPublisher discards every event.
//
// It exists for tests and for any environment where the bus is irrelevant, so
// no caller ever has to nil check the publisher.
type NoopPublisher struct{}

// Publish discards the event.
func (NoopPublisher) Publish(context.Context, Envelope) error { return nil }

// Ping always succeeds: there is no broker to reach.
func (NoopPublisher) Ping(context.Context) error { return nil }

// Close does nothing.
func (NoopPublisher) Close() error { return nil }

// LogPublisher writes each event to the log instead of sending it to a broker.
//
// It is the local development default: the team can see exactly which events
// the gateway would emit, and inspect their shape, before INF-06 exists.
type LogPublisher struct {
	logger zerolog.Logger
}

// NewLogPublisher builds a publisher that logs events at info level.
func NewLogPublisher(logger zerolog.Logger) *LogPublisher {
	return &LogPublisher{logger: logger}
}

// Publish records the event in the log.
func (p *LogPublisher) Publish(_ context.Context, event Envelope) error {
	p.logger.Info().
		Str("event_id", event.ID).
		Str("event_type", event.Type).
		Int("event_version", event.Version).
		Str("correlation_id", event.CorrelationID).
		Interface("data", event.Data).
		Msg("event published to the bus (log driver)")
	return nil
}

// Ping always succeeds: the log is always reachable.
func (p *LogPublisher) Ping(context.Context) error { return nil }

// Close does nothing.
func (p *LogPublisher) Close() error { return nil }

// Package bus publishes the gateway's domain events to the Pub/Sub broker.
//
// The gateway talks to the broker through the Publisher interface only. That is
// what lets it run, and be tested, with no broker at all: the real client
// (INF-06) plugs in behind this interface without any caller changing.
package bus

import (
	"context"
	"fmt"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Source identifies the gateway as the producer of an event.
const Source = "api-gateway"

// Envelope is the common wrapper every event on the bus carries.
//
// PROVISIONAL: the authoritative envelope is defined by INF-02. The fields
// below cover what that story requires - naming, versioning and idempotency -
// and are expected to be renamed rather than restructured.
type Envelope struct {
	// ID uniquely identifies this event. Consumers use it to deduplicate, which
	// is what makes at-least-once delivery safe to handle.
	ID string `json:"eventId"`
	// Type is the dot separated event name, e.g. gateway.auth.login.attempted.
	Type string `json:"type"`
	// Version is the schema version of Data, so consumers can evolve safely.
	Version int `json:"version"`
	// Source is the service that produced the event.
	Source string `json:"source"`
	// OccurredAt is when the fact happened, in UTC.
	OccurredAt time.Time `json:"occurredAt"`
	// CorrelationID is the gateway request id, tying the event to the call that
	// caused it across every service that logs it.
	CorrelationID string `json:"correlationId,omitempty"`
	// Subject is the entity the event is about, when there is one.
	Subject string `json:"subject,omitempty"`
	// Data is the event specific payload.
	Data map[string]any `json:"data,omitempty"`
}

// NewEnvelope builds an event with a fresh idempotency key and the current UTC
// time, leaving only the meaningful fields to the caller.
func NewEnvelope(eventType string, version int, data map[string]any) Envelope {
	return Envelope{
		ID:         uuid.NewString(),
		Type:       eventType,
		Version:    version,
		Source:     Source,
		OccurredAt: time.Now().UTC(),
		Data:       data,
	}
}

// Publisher sends events to the bus.
//
// Publishing must never block or fail a client request: the gateway treats a
// publish error as an observability problem, not as a request failure.
type Publisher interface {
	// Publish sends event to the broker.
	Publish(ctx context.Context, event Envelope) error
	// Ping reports whether the broker is currently reachable. It backs the
	// gateway's readiness probe.
	Ping(ctx context.Context) error
	// Close releases the broker connection.
	Close() error
}

// New builds the Publisher described by the configuration.
func New(cfg config.Bus, logger zerolog.Logger) (Publisher, error) {
	switch cfg.Driver {
	case config.BusNoop:
		return NoopPublisher{}, nil
	case config.BusLog:
		return NewLogPublisher(logger), nil
	case config.BusRabbitMQ:
		return nil, fmt.Errorf(
			"BUS_DRIVER=rabbitmq is not wired yet: the shared Pub/Sub client is INF-06, " +
				"use BUS_DRIVER=log until it lands")
	default:
		return nil, fmt.Errorf("unsupported BUS_DRIVER %q", cfg.Driver)
	}
}

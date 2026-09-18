// Package bus adapts the shared Discordia Pub/Sub client (INF-06) for the
// gateway's one use of it: a fire-and-forget audit trail of what crossed the
// edge.
//
// The gateway talks to the broker through the Publisher interface only. That
// is what lets it run, and be tested, with no broker at all - unlike a domain
// service, the gateway's core job (routing, auth, rate limiting) does not
// depend on the bus, so requiring one at startup would make every teammate's
// first `go run` depend on RabbitMQ being up.
package bus

import (
	"context"
	"fmt"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/pubsub"
	"github.com/rs/zerolog"
)

// Producer identifies the gateway as the source of the events it publishes.
// It doubles as the first segment of every event type the gateway emits, so
// it never collides with a domain service's own namespace (each service owns
// its name - see arquitectura/eventos.md in discordia-docs).
const Producer = "api-gateway"

// Publisher sends events to the bus.
//
// It is the minimal slice of pubsub.Bus the gateway needs: Publish plus
// Close for a graceful shutdown. The gateway never subscribes, so that half
// of pubsub.Bus is deliberately left out - a *pubsub.Client satisfies this
// interface unmodified.
type Publisher interface {
	// Publish sends event to the broker.
	Publish(ctx context.Context, event pubsub.Envelope) error
	// Close releases the broker connection.
	Close() error
}

// New builds the Publisher described by driver.
func New(ctx context.Context, driver string, logger zerolog.Logger) (Publisher, error) {
	switch driver {
	case config.BusNoop:
		return NoopPublisher{}, nil
	case config.BusLog:
		return NewLogPublisher(logger), nil
	case config.BusRabbitMQ:
		cfg, err := pubsub.LoadConfig()
		if err != nil {
			return nil, fmt.Errorf("loading pub/sub client config: %w", err)
		}
		client, err := pubsub.Connect(ctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("connecting to the bus: %w", err)
		}
		return client, nil
	default:
		return nil, fmt.Errorf("unsupported BUS_DRIVER %q", driver)
	}
}

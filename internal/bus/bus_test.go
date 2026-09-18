package bus_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Discordia-Grupo-16/api-gateway/internal/bus"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/pubsub"
	"github.com/rs/zerolog"
)

// event builds a valid envelope for the tests in this file. Envelope
// construction itself - naming, UUIDs, versioning - is pubsub's own contract
// and is tested there; this package only tests what it adds on top.
func event(t *testing.T) pubsub.Envelope {
	t.Helper()

	built, err := pubsub.NewEnvelope("api-gateway.test.happened", bus.Producer, map[string]any{"status": 200})
	if err != nil {
		t.Fatalf("building the fixture envelope: %v", err)
	}
	return built
}

func TestNewSelectsTheConfiguredDriver(t *testing.T) {
	tests := []struct {
		driver string
		wantOK bool
	}{
		{config.BusNoop, true},
		{config.BusLog, true},
		{"kafka", false},
	}

	for _, test := range tests {
		t.Run(test.driver, func(t *testing.T) {
			publisher, err := bus.New(context.Background(), test.driver, zerolog.Nop())

			if test.wantOK != (err == nil) {
				t.Fatalf("New(%q) error = %v, want ok=%v", test.driver, err, test.wantOK)
			}
			if err == nil {
				defer publisher.Close()
			}
		})
	}
}

func TestRabbitMQDriverFailsFastWithoutAServiceName(t *testing.T) {
	// pubsub.LoadConfig requires SERVICE_NAME and validates before ever
	// dialing, so this is deterministic without a broker: a gateway
	// misconfigured this way must never look like it started successfully.
	t.Setenv("SERVICE_NAME", "")

	if _, err := bus.New(context.Background(), config.BusRabbitMQ, zerolog.Nop()); err == nil {
		t.Fatal("New(rabbitmq) = nil, want it to reject a missing SERVICE_NAME before connecting")
	}
}

func TestNoopPublisherDiscardsEvents(t *testing.T) {
	publisher := bus.NoopPublisher{}
	defer publisher.Close()

	if err := publisher.Publish(context.Background(), event(t)); err != nil {
		t.Fatalf("Publish() = %v, want no error", err)
	}
}

func TestLogPublisherRecordsTheEvent(t *testing.T) {
	var sink strings.Builder
	publisher := bus.NewLogPublisher(zerolog.New(&sink))
	defer publisher.Close()

	built := event(t)

	if err := publisher.Publish(context.Background(), built); err != nil {
		t.Fatalf("Publish() = %v, want no error", err)
	}

	logged := sink.String()
	for _, want := range []string{built.EventID, built.EventType, built.CorrelationID} {
		if !strings.Contains(logged, want) {
			t.Errorf("log line %q does not mention %q", logged, want)
		}
	}
}

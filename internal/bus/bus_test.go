package bus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Discordia-Grupo-16/api-gateway/internal/bus"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/rs/zerolog"
)

func TestNewEnvelopeFillsTheIdempotencyKeyAndTimestamp(t *testing.T) {
	first := bus.NewEnvelope("gateway.auth.login.attempted", 1, map[string]any{"status": 200})
	second := bus.NewEnvelope("gateway.auth.login.attempted", 1, nil)

	if first.ID == "" || first.ID == second.ID {
		t.Errorf("event ids = %q and %q, want a distinct key per event so consumers can deduplicate", first.ID, second.ID)
	}
	if first.OccurredAt.IsZero() || first.OccurredAt.Location().String() != "UTC" {
		t.Errorf("OccurredAt = %v, want a UTC timestamp", first.OccurredAt)
	}
	if first.Source != bus.Source {
		t.Errorf("Source = %q, want %q", first.Source, bus.Source)
	}
	if first.Version != 1 {
		t.Errorf("Version = %d, want the declared schema version", first.Version)
	}
}

func TestEnvelopeSerialisesWithTheAgreedFieldNames(t *testing.T) {
	event := bus.NewEnvelope("gateway.auth.login.attempted", 1, map[string]any{"status": 200})
	event.CorrelationID = "req-1"
	event.Subject = "user-1"

	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshalling the envelope: %v", err)
	}

	for _, field := range []string{"eventId", "type", "version", "source", "occurredAt", "correlationId", "subject", "data"} {
		if !strings.Contains(string(encoded), `"`+field+`"`) {
			t.Errorf("envelope is missing the %q member: %s", field, encoded)
		}
	}
}

func TestNewSelectsTheConfiguredDriver(t *testing.T) {
	tests := []struct {
		driver string
		wantOK bool
	}{
		{config.BusNoop, true},
		{config.BusLog, true},
		{config.BusRabbitMQ, false}, // pending the shared client (INF-06)
		{"kafka", false},
	}

	for _, test := range tests {
		t.Run(test.driver, func(t *testing.T) {
			publisher, err := bus.New(config.Bus{Driver: test.driver}, zerolog.Nop())

			if test.wantOK != (err == nil) {
				t.Fatalf("New(%q) error = %v, want ok=%v", test.driver, err, test.wantOK)
			}
			if err == nil {
				defer publisher.Close()
				if pingErr := publisher.Ping(context.Background()); pingErr != nil {
					t.Errorf("Ping() = %v, want no error", pingErr)
				}
			}
		})
	}
}

func TestNoopPublisherDiscardsEvents(t *testing.T) {
	publisher := bus.NoopPublisher{}
	defer publisher.Close()

	if err := publisher.Publish(context.Background(), bus.NewEnvelope("any.event", 1, nil)); err != nil {
		t.Fatalf("Publish() = %v, want no error", err)
	}
}

func TestLogPublisherRecordsTheEvent(t *testing.T) {
	var sink bytes.Buffer
	publisher := bus.NewLogPublisher(zerolog.New(&sink))
	defer publisher.Close()

	event := bus.NewEnvelope("gateway.auth.login.attempted", 1, map[string]any{"status": 200})
	event.CorrelationID = "req-1"

	if err := publisher.Publish(context.Background(), event); err != nil {
		t.Fatalf("Publish() = %v, want no error", err)
	}

	logged := sink.String()
	for _, want := range []string{event.ID, event.Type, "req-1"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log line %q does not mention %q", logged, want)
		}
	}
}

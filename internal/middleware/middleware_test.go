package middleware_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Discordia-Grupo-16/api-gateway/internal/middleware"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// ok is a handler that answers 200 and records the request it received.
func ok(seen *http.Request) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = *r
		w.WriteHeader(http.StatusOK)
	})
}

func TestCorrelationIDReusesAnIncomingUUID(t *testing.T) {
	const incoming = "3f2504e0-4f89-41d3-9a0c-0305e82c3301"

	var seen http.Request
	handler := middleware.CorrelationID(ok(&seen))

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(observability.CorrelationIDHeader, incoming)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if got := observability.CorrelationID(seen.Context()); got != incoming {
		t.Errorf("correlation id = %q, want the incoming one reused so a trace spans services", got)
	}
	if got := recorder.Header().Get(observability.CorrelationIDHeader); got != incoming {
		t.Errorf("response header = %q, want the id echoed back", got)
	}
}

func TestCorrelationIDIsEmittedInCanonicalForm(t *testing.T) {
	var seen http.Request
	handler := middleware.CorrelationID(ok(&seen))

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(observability.CorrelationIDHeader, "5126799A-0938-4706-93ED-B12DBC7E7726")
	handler.ServeHTTP(httptest.NewRecorder(), request)

	if got := observability.CorrelationID(seen.Context()); got != "5126799a-0938-4706-93ed-b12dbc7e7726" {
		t.Errorf("correlation id = %q, want the lower case canonical form the bus accepts", got)
	}
}

func TestCorrelationIDIsAlwaysAUUID(t *testing.T) {
	// ADR-0009 requires the correlation id to be a UUID, because services copy
	// it into the `correlationId` of the event envelope, which validates it.
	// Anything else is replaced - which also makes log forging impossible,
	// since a UUID cannot carry a newline.
	tests := []struct {
		name     string
		incoming string
	}{
		{"sane but not a uuid", "trace-from-the-client"},
		{"newline injection", "abc\ndef"},
		{"control characters", "abc\x00def"},
		{"non ascii", "abcédef"},
		{"too long", strings.Repeat("a", 65)},
		{"printable but not a uuid", "trace-from-the-client"},
		{"almost a uuid", "3f2504e0-4f89-41d3-9a0c-0305e82c330"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var seen http.Request
			handler := middleware.CorrelationID(ok(&seen))

			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.Header.Set(observability.CorrelationIDHeader, test.incoming)
			handler.ServeHTTP(httptest.NewRecorder(), request)

			got := observability.CorrelationID(seen.Context())
			if got == test.incoming {
				t.Fatalf("correlation id = %q, want it replaced by a generated UUID", got)
			}
			if _, err := uuid.Parse(got); err != nil {
				t.Errorf("correlation id = %q, want a generated UUID: %v", got, err)
			}
		})
	}
}

func TestRecoverTurnsAPanicIntoAProblemDocument(t *testing.T) {
	var sink bytes.Buffer
	logger := zerolog.New(&sink)

	handler := middleware.CorrelationID(middleware.InjectLogger(logger)(middleware.Recover(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("the upstream client exploded")
		}))))

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/boom", nil))

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Type"); !strings.Contains(got, "problem+json") {
		t.Errorf("content-type = %q, want a problem document", got)
	}
	if body := recorder.Body.String(); strings.Contains(body, "exploded") {
		t.Errorf("body = %s, want the cause kept out of the response", body)
	}
	if logged := sink.String(); !strings.Contains(logged, "exploded") || !strings.Contains(logged, "stack") {
		t.Errorf("log = %s, want the panic and its stack recorded", logged)
	}
}

func TestSkipBypassesTheWrappedMiddleware(t *testing.T) {
	blocked := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTeapot)
		})
	}

	handler := middleware.Skip(blocked, "/livez")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if recorder.Code != http.StatusOK {
		t.Errorf("status on the skipped path = %d, want 200", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/anything", nil))
	if recorder.Code != http.StatusTeapot {
		t.Errorf("status on a normal path = %d, want the middleware applied", recorder.Code)
	}
}

func TestClientIPOnlyTrustsForwardedHeadersWhenTold(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.0.0.9:54321"
	request.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.1")

	if got := middleware.ClientIP(request, false); got != "10.0.0.9" {
		t.Errorf("ClientIP(untrusted) = %q, want the socket address: a client must not be able to forge it", got)
	}
	if got := middleware.ClientIP(request, true); got != "203.0.113.7" {
		t.Errorf("ClientIP(trusted) = %q, want the first forwarded entry", got)
	}
}

func TestClientIPFallsBackOnAnUnparseableAddress(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "not-a-host-port"

	if got := middleware.ClientIP(request, false); got != "not-a-host-port" {
		t.Errorf("ClientIP() = %q, want the raw address as a fallback", got)
	}
}

func TestAccessLogRecordsTheOutcome(t *testing.T) {
	var sink bytes.Buffer
	logger := zerolog.New(&sink)

	handler := middleware.CorrelationID(middleware.InjectLogger(logger)(middleware.AccessLog(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("created"))
		}))))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/servers", nil))

	logged := sink.String()
	for _, want := range []string{`"status":201`, `"method":"POST"`, `"path":"/api/v1/servers"`, `"bytes":7`, "correlation_id"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log line does not contain %s: %s", want, logged)
		}
	}
}

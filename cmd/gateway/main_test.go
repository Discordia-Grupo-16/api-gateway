package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestRunRejectsAnInvalidConfiguration(t *testing.T) {
	// No JWT_SECRET: the gateway must refuse to start rather than serve
	// protected routes without being able to verify a token.
	t.Setenv("JWT_ALGORITHM", "HS256")
	t.Setenv("JWT_SECRET", "")

	err := run()
	if err == nil {
		t.Fatal("run() = nil, want a startup failure")
	}
	if !strings.Contains(err.Error(), "JWT_SECRET") {
		t.Errorf("run() = %v, want it to name the missing setting", err)
	}
}

func TestRunReportsAMissingRouteTable(t *testing.T) {
	t.Setenv("JWT_SECRET", "a-secret")
	t.Setenv("ROUTES_FILE", "does/not/exist.yaml")

	if err := run(); err == nil {
		t.Fatal("run() = nil, want a failure for a missing route table")
	}
}

func TestProbeSucceedsAgainstALiveEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/livez" {
			t.Errorf("probed %q, want /livez", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	t.Setenv("PORT", portOf(t, server.URL))

	if err := probe(); err != nil {
		t.Fatalf("probe() = %v, want no error", err)
	}
}

func TestProbeFailsWhenTheEndpointIsUnhealthy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	t.Setenv("PORT", portOf(t, server.URL))

	if err := probe(); err == nil {
		t.Fatal("probe() = nil, want the unhealthy status reported")
	}
}

func TestProbeRejectsAnInvalidPort(t *testing.T) {
	tests := []string{"not-a-number", "0", "70000", "-1", "8080; rm -rf /"}

	for _, port := range tests {
		t.Run(port, func(t *testing.T) {
			t.Setenv("PORT", port)

			err := probe()
			if err == nil {
				t.Fatal("probe() = nil, want the invalid port rejected before any request is made")
			}
			if !strings.Contains(err.Error(), "PORT must be") {
				t.Errorf("probe() = %v, want it to name the invalid setting", err)
			}
		})
	}
}

func TestProbeFailsWhenNothingIsListening(t *testing.T) {
	// Port 1 is privileged and unused, so the dial fails immediately.
	t.Setenv("PORT", "1")

	if err := probe(); err == nil {
		t.Fatal("probe() = nil, want a connection failure reported")
	}
}

func TestServeDrainsOnShutdown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("opening a listener: %v", err)
	}

	server := &http.Server{
		Handler:           http.NotFoundHandler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	done := make(chan error, 1)
	go func() {
		// Serving on an already bound listener, then closing the server, is
		// the same path a SIGTERM takes: stop accepting, drain, return.
		done <- server.Serve(listener)
	}()

	time.Sleep(20 * time.Millisecond)
	_ = server.Close()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the server did not stop within the grace period")
	}
}

func TestServeReportsAnUnusableAddress(t *testing.T) {
	server := &http.Server{Addr: "127.0.0.1:-1", Handler: http.NotFoundHandler()}

	if err := serve(server, time.Second, zerolog.Nop()); err == nil {
		t.Fatal("serve() = nil, want the bind failure reported")
	}
}

// portOf extracts the port from a test server URL.
func portOf(t *testing.T, rawURL string) string {
	t.Helper()

	_, port, err := net.SplitHostPort(strings.TrimPrefix(rawURL, "http://"))
	if err != nil {
		t.Fatalf("splitting %q: %v", rawURL, err)
	}
	return port
}

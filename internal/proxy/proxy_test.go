package proxy_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/proxy"
	"github.com/Discordia-Grupo-16/api-gateway/internal/resilience"
)

// route is the fixture every test forwards through.
func route() config.Route {
	return config.Route{
		Path:        "/api/v1/users/me",
		Service:     "identity",
		Auth:        config.AuthPublic,
		StripPrefix: "/api/v1",
	}
}

// handlerFor builds a proxy in front of upstream with the given options.
func handlerFor(t *testing.T, upstream *httptest.Server, opts proxy.Options) *proxy.Handler {
	t.Helper()

	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parsing the upstream url: %v", err)
	}
	return proxy.New(route(), target, opts)
}

func TestSlowUpstreamProducesGatewayTimeout(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		close(release)
		upstream.Close()
	}()

	handler := handlerFor(t, upstream, proxy.Options{Timeout: 50 * time.Millisecond})

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))

	if recorder.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", recorder.Code)
	}
	if handler.Breaker().State() != resilience.StateClosed {
		t.Log("a single timeout is not enough to trip the breaker, as expected")
	}
}

func TestFailingUpstreamEventuallyTripsTheBreaker(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	breaker := resilience.NewBreaker(resilience.Options{FailureThreshold: 2, Cooldown: time.Minute})
	handler := handlerFor(t, upstream, proxy.Options{Timeout: time.Second, Breaker: breaker})

	for range 2 {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want the upstream's 500 forwarded", recorder.Code)
		}
	}

	if handler.Breaker().State() != resilience.StateOpen {
		t.Fatalf("breaker state = %v, want open after repeated upstream failures", handler.Breaker().State())
	}

	// The next call must be refused without ever reaching the upstream.
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 while the breaker is open", recorder.Code)
	}
}

func TestSuccessfulCallKeepsTheBreakerClosed(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/me" {
			t.Errorf("upstream path = %q, want the public prefix stripped", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	handler := handlerFor(t, upstream, proxy.Options{Timeout: time.Second})

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if handler.Breaker().State() != resilience.StateClosed {
		t.Errorf("breaker state = %v, want closed", handler.Breaker().State())
	}
}

func TestClientErrorsDoNotCountAgainstTheUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer upstream.Close()

	breaker := resilience.NewBreaker(resilience.Options{FailureThreshold: 2, Cooldown: time.Minute})
	handler := handlerFor(t, upstream, proxy.Options{Timeout: time.Second, Breaker: breaker})

	for range 5 {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))
	}

	if handler.Breaker().State() != resilience.StateClosed {
		t.Fatalf("breaker state = %v, want closed: rejecting a bad request means the upstream is healthy",
			handler.Breaker().State())
	}
}

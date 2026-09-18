package router_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/bus"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
	"github.com/Discordia-Grupo-16/api-gateway/internal/router"
	"github.com/Discordia-Grupo-16/pubsub"
	"github.com/golang-jwt/jwt/v5"
	"github.com/rs/zerolog"
)

const testSecret = "a-test-secret-that-is-long-enough"

// recordingPublisher captures the events the gateway emits.
type recordingPublisher struct {
	mu     sync.Mutex
	events []pubsub.Envelope
}

func (p *recordingPublisher) Publish(_ context.Context, event pubsub.Envelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
	return nil
}

func (p *recordingPublisher) Close() error { return nil }

func (p *recordingPublisher) collected() []pubsub.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]pubsub.Envelope(nil), p.events...)
}

// upstreamCall is what a fake upstream service saw.
type upstreamCall struct {
	path      string
	query     string
	userID    string
	role      string
	requestID string
}

// newUpstream starts a fake service that records the last call it received.
func newUpstream(t *testing.T, status int) (*httptest.Server, func() upstreamCall) {
	t.Helper()

	var mu sync.Mutex
	var last upstreamCall

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		last = upstreamCall{
			path:      r.URL.Path,
			query:     r.URL.RawQuery,
			userID:    r.Header.Get(auth.HeaderUserID),
			role:      r.Header.Get(auth.HeaderUserRole),
			requestID: r.Header.Get(observability.RequestIDHeader),
		}
		mu.Unlock()

		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"data":"ok"}`))
	}))
	t.Cleanup(server.Close)

	return server, func() upstreamCall {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

// signedToken builds a token the gateway's test verifier accepts.
func signedToken(t *testing.T, subject string, expiry time.Duration) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":  subject,
		"role": auth.RoleUser,
		"exp":  jwt.NewNumericDate(time.Now().Add(expiry)),
		"iat":  jwt.NewNumericDate(time.Now()),
	})

	signed, err := token.SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("signing the test token: %v", err)
	}
	return signed
}

// testGatewayOptions tweaks the gateway a single test needs.
type testGatewayOptions struct {
	rateLimit config.RateLimit
	routes    []config.Route
}

// newGateway assembles a gateway in front of one fake upstream service.
func newGateway(t *testing.T, upstream *httptest.Server, opts testGatewayOptions) (*router.Gateway, *recordingPublisher) {
	t.Helper()

	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parsing the upstream url: %v", err)
	}

	cfg := config.Config{
		Environment:     config.EnvDevelopment,
		UpstreamTimeout: 2 * time.Second,
		CORS:            config.CORS{AllowedOrigins: []string{"http://localhost:5173"}},
		RateLimit:       opts.rateLimit,
		JWT:             config.JWT{Algorithm: config.AlgHS256, Secret: testSecret},
	}

	verifier, err := auth.NewVerifier(cfg.JWT)
	if err != nil {
		t.Fatalf("building the verifier: %v", err)
	}

	publisher := &recordingPublisher{}
	gateway, err := router.New(router.Dependencies{
		Config: cfg,
		Routes: config.RouteTable{
			Services: map[string]*config.Service{"identity": {URL: upstream.URL, Target: target}},
			Routes:   opts.routes,
		},
		Verifier:  verifier,
		Publisher: publisher,
		Logger:    zerolog.Nop(),
	})
	if err != nil {
		t.Fatalf("building the gateway: %v", err)
	}
	t.Cleanup(func() { _ = gateway.Close() })

	return gateway, publisher
}

// publicRoute and protectedRoute are the fixtures most tests route through.
func publicRoute() config.Route {
	return config.Route{
		Path:        "/api/v1/auth/login",
		Methods:     []string{"POST"},
		Service:     "identity",
		Auth:        config.AuthPublic,
		StripPrefix: "/api/v1",
		Publish:     "api-gateway.login.attempted",
	}
}

func protectedRoute() config.Route {
	return config.Route{
		Path:        "/api/v1/users/me",
		Methods:     []string{"GET"},
		Service:     "identity",
		Auth:        config.AuthRequired,
		StripPrefix: "/api/v1",
	}
}

// assertProblem checks a response is a well formed RFC 7807 document.
func assertProblem(t *testing.T, response *http.Response, wantStatus int) problem.Details {
	t.Helper()

	if response.StatusCode != wantStatus {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("status = %d, want %d (body: %s)", response.StatusCode, wantStatus, body)
	}
	if got := response.Header.Get("Content-Type"); got != problem.ContentType {
		t.Errorf("content-type = %q, want %q", got, problem.ContentType)
	}

	var details problem.Details
	if err := json.NewDecoder(response.Body).Decode(&details); err != nil {
		t.Fatalf("decoding the problem document: %v", err)
	}
	if details.Type != problem.TypeBlank {
		t.Errorf("type = %q, want %q", details.Type, problem.TypeBlank)
	}
	if details.Status != wantStatus {
		t.Errorf("body status = %d, want %d", details.Status, wantStatus)
	}
	if details.Title == "" || details.Detail == "" || details.Instance == "" {
		t.Errorf("problem document is missing required members: %+v", details)
	}
	return details
}

func TestPublicRouteReachesUpstreamWithoutToken(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway, publisher := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}

	call := lastCall()
	if call.path != "/auth/login" {
		t.Errorf("upstream path = %q, want %q: the public prefix must be stripped", call.path, "/auth/login")
	}
	if call.userID != "" {
		t.Errorf("upstream saw an identity header %q on a public route", call.userID)
	}
	if call.requestID == "" {
		t.Error("the correlation id was not propagated to the upstream")
	}

	// Publishing is asynchronous, so give the goroutine a moment to run.
	waitFor(t, func() bool { return len(publisher.collected()) == 1 })

	event := publisher.collected()[0]
	if event.EventType != "api-gateway.login.attempted" {
		t.Errorf("event type = %q, want the one declared on the route", event.EventType)
	}
	if event.EventID == "" || event.OccurredAt.IsZero() {
		t.Errorf("event is missing its idempotency key or timestamp: %+v", event)
	}
	if event.CorrelationID != call.requestID {
		t.Errorf("event correlation id = %q, want the request id %q", event.CorrelationID, call.requestID)
	}
}

func TestProtectedRouteRejectsMissingToken(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)

	if got := recorder.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
		t.Errorf("WWW-Authenticate = %q, want a Bearer challenge", got)
	}
}

func TestProtectedRouteForwardsVerifiedIdentity(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, "user-42", time.Hour))

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if call := lastCall(); call.userID != "user-42" {
		t.Errorf("upstream X-User-Id = %q, want %q", call.userID, "user-42")
	}
	if call := lastCall(); call.role != auth.RoleUser {
		t.Errorf("upstream X-User-Role = %q, want %q", call.role, auth.RoleUser)
	}
}

func TestClientSuppliedIdentityHeadersAreDiscarded(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, "user-42", time.Hour))
	request.Header.Set(auth.HeaderUserID, "administrator")

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if call := lastCall(); call.userID != "user-42" {
		t.Fatalf("upstream X-User-Id = %q: a client managed to impersonate another user", call.userID)
	}
}

func TestExpiredTokenIsRejected(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, "user-42", -time.Minute))

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
}

func TestWebSocketRouteAcceptsTokenFromQuery(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	route := config.Route{
		Path:        "/api/v1/channels/{channelId}/ws",
		Methods:     []string{"GET"},
		Service:     "identity",
		Auth:        config.AuthRequired,
		StripPrefix: "/api/v1",
		WebSocket:   true,
	}
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{route}})

	target := "/api/v1/channels/7/ws?" + auth.QueryTokenParam + "=" + signedToken(t, "user-42", time.Hour)
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: the browser WebSocket API cannot send an Authorization header", recorder.Code)
	}

	call := lastCall()
	if strings.Contains(call.query, auth.QueryTokenParam) {
		t.Errorf("upstream query = %q: the access token must not be forwarded", call.query)
	}
	if call.userID != "user-42" {
		t.Errorf("upstream X-User-Id = %q, want %q", call.userID, "user-42")
	}
}

func TestUnknownRouteAndMethodProduceProblemDocuments(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/nothing/here", nil))
	assertProblem(t, recorder.Result(), http.StatusNotFound)

	recorder = httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/api/v1/auth/login", nil))
	assertProblem(t, recorder.Result(), http.StatusMethodNotAllowed)
}

func TestUnreachableUpstreamProducesBadGateway(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	// Stopping the upstream makes every call to it fail at the transport level.
	upstream.Close()

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))

	assertProblem(t, recorder.Result(), http.StatusBadGateway)
}

func TestRateLimitedRouteAnswers429(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	route := publicRoute()
	route.RateLimit = &config.RateLimitRule{Requests: 2, Window: "1m"}
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{route}})

	for attempt := 1; attempt <= 2; attempt++ {
		recorder := httptest.NewRecorder()
		gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("attempt %d: status = %d, want 200", attempt, recorder.Code)
		}
	}

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))

	assertProblem(t, recorder.Result(), http.StatusTooManyRequests)
	if recorder.Header().Get("Retry-After") == "" {
		t.Error("a 429 must tell the client when to retry")
	}
}

func TestMonitoringEndpointsHaveDistinctSemantics(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("/livez status = %d, want 200", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), `"alive"`) {
		t.Errorf("/livez body = %q, want a liveness answer", recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("/readyz status = %d, want 200", recorder.Code)
	}

	var body struct {
		Status    string            `json:"status"`
		Checks    map[string]string `json:"checks"`
		Upstreams map[string]string `json:"upstreams"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&body); err != nil {
		t.Fatalf("decoding the readiness body: %v", err)
	}
	if body.Status != "ready" {
		t.Errorf("readiness status = %q, want %q", body.Status, "ready")
	}
	// The bus is fire-and-forget audit, not a dependency the gateway needs to
	// route and authenticate: a broker outage must never make /readyz fail.
	if len(body.Checks) != 0 {
		t.Errorf("readiness checks = %+v, want none: the gateway has no dependency that gates it", body.Checks)
	}
	if body.Upstreams["identity"] != "closed" {
		t.Errorf("readiness must report upstream breaker states, got %+v", body.Upstreams)
	}
}

func TestCORSPreflightIsAnsweredForAllowedOrigin(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	request := httptest.NewRequest(http.MethodOptions, "/api/v1/auth/login", nil)
	request.Header.Set("Origin", "http://localhost:5173")
	request.Header.Set("Access-Control-Request-Method", http.MethodPost)

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", recorder.Code)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Errorf("allow-origin = %q, want the requesting origin", got)
	}
}

func TestCORSPreflightIsNotAnsweredForUnknownOrigin(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	request := httptest.NewRequest(http.MethodOptions, "/api/v1/auth/login", nil)
	request.Header.Set("Origin", "http://evil.example")
	request.Header.Set("Access-Control-Request-Method", http.MethodPost)

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("allow-origin = %q, want it absent for an unlisted origin", got)
	}
}

func TestGlobalRateLimitAppliesToEveryRoute(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{
		rateLimit: config.RateLimit{Enabled: true, Requests: 1, Window: time.Minute},
		routes:    []config.Route{publicRoute()},
	})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))
	assertProblem(t, recorder.Result(), http.StatusTooManyRequests)
}

func TestRouterRejectsMissingVerifier(t *testing.T) {
	if _, err := router.New(router.Dependencies{Logger: zerolog.Nop()}); err == nil {
		t.Fatal("building a gateway without a verifier must fail rather than serve traffic unprotected")
	}
}

func TestShippedRouteTableMounts(t *testing.T) {
	// config.LoadRouteTable only proves the YAML parses and is internally
	// consistent; chi can still panic at registration time on a pattern it
	// considers ambiguous (e.g. conflicting wildcards). Building a real
	// gateway from the committed table is what catches that class of bug in
	// CI instead of on the next `docker compose up`.
	for _, service := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+service+"_URL", "http://"+strings.ToLower(service)+":8000")
	}

	routes, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}

	verifier, err := auth.NewVerifier(config.JWT{Algorithm: config.AlgHS256, Secret: "test-secret"})
	if err != nil {
		t.Fatalf("building the verifier: %v", err)
	}

	gateway, err := router.New(router.Dependencies{
		Config:    config.Config{RateLimit: config.RateLimit{Enabled: false}},
		Routes:    routes,
		Verifier:  verifier,
		Publisher: bus.NoopPublisher{},
		Logger:    zerolog.Nop(),
	})
	if err != nil {
		t.Fatalf("router.New() = %v, want the committed table to mount cleanly", err)
	}
	defer gateway.Close()

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if recorder.Code != http.StatusOK {
		t.Errorf("/livez status = %d, want 200 once the shipped table is mounted", recorder.Code)
	}
}

// waitFor polls condition until it holds or the test times out.
func waitFor(t *testing.T, condition func() bool) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the expected condition")
}

package router_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

const testSecret = "a-test-secret-that-is-long-enough"

// recordingPublisher captures the events the gateway emits.
type recordingPublisher struct {
	mu     sync.Mutex
	events []bus.Envelope
}

func (p *recordingPublisher) Publish(_ context.Context, event bus.Envelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
	return nil
}

func (p *recordingPublisher) Ping(context.Context) error { return nil }
func (p *recordingPublisher) Close() error               { return nil }

func (p *recordingPublisher) collected() []bus.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]bus.Envelope(nil), p.events...)
}

// fakeChecker is a controllable RevocationChecker for tests.
type fakeChecker struct {
	// revoked is the set of JTIs that should be considered revoked.
	revoked map[string]bool
	// err, when non-nil, is returned on every IsRevoked call to simulate a
	// Redis outage.
	err error
}

func (f *fakeChecker) IsRevoked(_ context.Context, jti string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.revoked[jti], nil
}

// upstreamCall is what a fake upstream service saw.
type upstreamCall struct {
	method        string
	path          string
	query         string
	userID        string
	role          string
	legacyRoles   string
	requestID     string
	correlationID string
}

// newUpstream starts a fake service that records the last call it received.
func newUpstream(t *testing.T, status int) (*httptest.Server, func() upstreamCall) {
	t.Helper()

	var mu sync.Mutex
	var last upstreamCall

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		last = upstreamCall{
			method:        r.Method,
			path:          r.URL.Path,
			query:         r.URL.RawQuery,
			userID:        r.Header.Get(auth.HeaderUserID),
			role:          r.Header.Get(auth.HeaderUserRole),
			legacyRoles:   r.Header.Get("X-User-Roles"),
			requestID:     r.Header.Get(observability.RequestIDHeader),
			correlationID: r.Header.Get(observability.CorrelationIDHeader),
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
		"sub":   subject,
		"email": "user@discordia.test",
		"role":  "member",
		"exp":   jwt.NewNumericDate(time.Now().Add(expiry)),
		"iat":   jwt.NewNumericDate(time.Now()),
	})

	signed, err := token.SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("signing the test token: %v", err)
	}
	return signed
}

// signedTokenWithClaims builds a token carrying exactly the given claims plus a
// subject and an expiry, so a test controls whether `role` is present at all.
func signedTokenWithClaims(t *testing.T, subject string, claims jwt.MapClaims) string {
	t.Helper()

	full := jwt.MapClaims{
		"sub": subject,
		"exp": jwt.NewNumericDate(time.Now().Add(time.Hour)),
		"iat": jwt.NewNumericDate(time.Now()),
	}
	for name, value := range claims {
		full[name] = value
	}

	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, full).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("signing the test token: %v", err)
	}
	return signed
}

// signedTokenWithJTI builds a token that also carries a jti claim so the
// revocation middleware has something to look up.
func signedTokenWithJTI(t *testing.T, subject, jti string, expiry time.Duration) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":   subject,
		"email": "user@discordia.test",
		"role":  "member",
		"jti":   jti,
		"exp":   jwt.NewNumericDate(time.Now().Add(expiry)),
		"iat":   jwt.NewNumericDate(time.Now()),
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
	checker   auth.RevocationChecker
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
		Checker:   opts.checker,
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
		Publish:     "gateway.auth.login.attempted",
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
	if event.Type != "gateway.auth.login.attempted" {
		t.Errorf("event type = %q, want the one declared on the route", event.Type)
	}
	if event.ID == "" || event.OccurredAt.IsZero() {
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
	if call := lastCall(); call.role != "member" {
		t.Errorf("upstream X-User-Role = %q, want %q: the singular `role` claim must be forwarded", call.role, "member")
	}
	if call := lastCall(); call.legacyRoles != "" {
		t.Errorf("upstream X-User-Roles = %q, want it gone: the contract (D4) only defines X-User-Role", call.legacyRoles)
	}
}

func TestClientSuppliedIdentityHeadersAreDiscarded(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, "user-42", time.Hour))
	request.Header.Set(auth.HeaderUserID, "administrator")
	request.Header.Set(auth.HeaderUserRole, "staff")

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if call := lastCall(); call.userID != "user-42" {
		t.Fatalf("upstream X-User-Id = %q: a client managed to impersonate another user", call.userID)
	}
	if call := lastCall(); call.role != "member" {
		t.Fatalf("upstream X-User-Role = %q, want the token's %q: a client managed to pose as staff", call.role, "member")
	}
}

// Identity decides authorization from X-User-Role (contract D4). A token with
// no singular `role` must therefore reach it with the header absent, never with
// an empty or client-chosen value.
func TestRoleHeaderIsOmittedWhenTheTokenHasNoRoleClaim(t *testing.T) {
	tests := []struct {
		name   string
		claims jwt.MapClaims
	}{
		{name: "no role claims at all", claims: jwt.MapClaims{}},
		{name: "only the roles array", claims: jwt.MapClaims{"roles": []string{"staff"}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream, lastCall := newUpstream(t, http.StatusOK)
			gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

			request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
			request.Header.Set("Authorization", "Bearer "+signedTokenWithClaims(t, "user-42", tt.claims))
			// A forged value must not fill the gap the token leaves.
			request.Header.Set(auth.HeaderUserRole, "staff")

			recorder := httptest.NewRecorder()
			gateway.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}
			call := lastCall()
			if call.userID != "user-42" {
				t.Fatalf("upstream X-User-Id = %q, want %q: the request did not go through the authenticated path", call.userID, "user-42")
			}
			if call.role != "" {
				t.Errorf("upstream X-User-Role = %q, want it absent: no singular `role` claim was issued", call.role)
			}
		})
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
		Path:        "/api/v1/ws",
		Methods:     []string{"GET"},
		Service:     "identity",
		Auth:        config.AuthRequired,
		StripPrefix: "/api/v1",
		WebSocket:   true,
	}
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{route}})

	target := "/api/v1/ws?" + auth.QueryTokenParam + "=" + signedToken(t, "user-42", time.Hour)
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

	// SCRUM-141: `chat` reads X-Correlation-Id on the handshake (ADR-0008),
	// and it has to be the same id the gateway logged and echoed to the
	// client, so the two sides' logs can be tied together.
	echoed := recorder.Result().Header.Get(observability.RequestIDHeader)
	if echoed == "" {
		t.Fatalf("response %s was empty, want a generated id", observability.RequestIDHeader)
	}
	if call.correlationID != echoed {
		t.Errorf("upstream X-Correlation-Id = %q, want the same id echoed to the client (%q)",
			call.correlationID, echoed)
	}
}

// `community` also reads X-Correlation-Id and publishes it as the correlationId
// of its events; without it the envelope is rejected and chat's authorization
// projection never sees the event. Every route has to forward it, not just the
// WebSocket one.
func TestEveryRouteForwardsTheCorrelationIDAsAUUID(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))

	call := lastCall()
	echoed := recorder.Result().Header.Get(observability.RequestIDHeader)
	if call.correlationID == "" || call.correlationID != echoed {
		t.Errorf("upstream X-Correlation-Id = %q, want the id echoed to the client (%q)", call.correlationID, echoed)
	}
	if _, err := uuid.Parse(call.correlationID); err != nil {
		t.Errorf("upstream X-Correlation-Id = %q, want a UUID: the bus rejects any other", call.correlationID)
	}
}

func TestClientSuppliedCorrelationIDIsDiscarded(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway, _ := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	request.Header.Set(observability.CorrelationIDHeader, "forged-by-the-client")
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	call := lastCall()
	if call.correlationID == "forged-by-the-client" {
		t.Fatal("a client managed to choose the correlation id the services see")
	}
	if echoed := recorder.Result().Header.Get(observability.RequestIDHeader); call.correlationID != echoed {
		t.Errorf("upstream X-Correlation-Id = %q, want the gateway's own id (%q)", call.correlationID, echoed)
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
	if body.Checks["bus"] != "ok" {
		t.Errorf("readiness must report on the bus dependency, got %+v", body.Checks)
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

func TestRevokedTokenIsRejected(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	checker := &fakeChecker{revoked: map[string]bool{"revoked-jti": true}}
	gateway, _ := newGateway(t, upstream, testGatewayOptions{
		routes:  []config.Route{protectedRoute()},
		checker: checker,
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	request.Header.Set("Authorization", "Bearer "+signedTokenWithJTI(t, "user-42", "revoked-jti", time.Hour))

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)

	if got := recorder.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
		t.Errorf("WWW-Authenticate = %q, want a Bearer challenge", got)
	}
}

func TestRevocationCheckFailsOpen(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	checker := &fakeChecker{err: errors.New("redis: connection refused")}
	gateway, _ := newGateway(t, upstream, testGatewayOptions{
		routes:  []config.Route{protectedRoute()},
		checker: checker,
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	request.Header.Set("Authorization", "Bearer "+signedTokenWithJTI(t, "user-42", "some-jti", time.Hour))

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: a Redis outage must not deny service (fail open, ADR-0010)", recorder.Code)
	}
	if call := lastCall(); call.userID != "user-42" {
		t.Errorf("upstream X-User-Id = %q, want %q: the verified identity must still be forwarded", call.userID, "user-42")
	}
}

func TestTokenWithoutJTISkipsRevocationCheck(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	// A checker that rejects everything: if the middleware calls it, the test
	// will fail with a 401.
	checker := &fakeChecker{err: errors.New("should not be called")}
	gateway, _ := newGateway(t, upstream, testGatewayOptions{
		routes:  []config.Route{protectedRoute()},
		checker: checker,
	})

	// signedToken (no JTI variant) produces a token without a jti claim.
	request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, "user-42", time.Hour))

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: a token without jti must not trigger the revocation check", recorder.Code)
	}
	if call := lastCall(); call.userID != "user-42" {
		t.Errorf("upstream X-User-Id = %q, want %q", call.userID, "user-42")
	}
}

func TestVoiceTokenRoute(t *testing.T) {
	const channelID = "9f1c0b6e-2a4d-4c1e-9b7a-1d2e3f4a5b6c"
	target := "/api/v1/channels/" + channelID + "/voice-tokens"

	tests := []struct {
		name           string
		authorized     bool
		expectedStatus int
	}{
		{name: "with a token it reaches chat", authorized: true, expectedStatus: http.StatusOK},
		{name: "without a token it answers 401", expectedStatus: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shipped := newShippedGateway(t)
			gateway, chat := shipped.gateway, shipped.chat
			request := httptest.NewRequest(http.MethodPost, target, nil)
			if tt.authorized {
				request = authorized(t, http.MethodPost, target)
			}

			recorder := httptest.NewRecorder()
			gateway.ServeHTTP(recorder, request)

			if recorder.Code != tt.expectedStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, tt.expectedStatus)
			}
			call := chat()
			if !tt.authorized {
				if call.path != "" {
					t.Errorf("chat received %q: an unauthenticated request must not reach it", call.path)
				}
				return
			}
			if want := "/channels/" + channelID + "/voice-tokens"; call.path != want {
				t.Errorf("chat path = %q, want %q", call.path, want)
			}
			if call.userID != "caller-1" {
				t.Errorf("chat X-User-Id = %q, want %q", call.userID, "caller-1")
			}
		})
	}
}

func TestVoiceTokenRouteIsRateLimited(t *testing.T) {
	const target = "/api/v1/channels/9f1c0b6e-2a4d-4c1e-9b7a-1d2e3f4a5b6c/voice-tokens"
	gateway := newShippedGateway(t).gateway

	for attempt := 1; attempt <= 30; attempt++ {
		recorder := httptest.NewRecorder()
		gateway.ServeHTTP(recorder, authorized(t, http.MethodPost, target))
		if recorder.Code != http.StatusOK {
			t.Fatalf("attempt %d: status = %d, want 200", attempt, recorder.Code)
		}
	}

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, authorized(t, http.MethodPost, target))

	assertProblem(t, recorder.Result(), http.StatusTooManyRequests)
}

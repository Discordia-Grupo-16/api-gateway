package router_test

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
	"github.com/Discordia-Grupo-16/api-gateway/internal/router"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

const testSecret = "a-test-secret-that-is-long-enough"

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
	path          string
	query         string
	userID        string
	role          string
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
			path:          r.URL.Path,
			query:         r.URL.RawQuery,
			userID:        r.Header.Get(auth.HeaderUserID),
			role:          r.Header.Get(auth.HeaderUserRole),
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
func newGateway(t *testing.T, upstream *httptest.Server, opts testGatewayOptions) *router.Gateway {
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

	gateway, err := router.New(router.Dependencies{
		Config: cfg,
		Routes: config.RouteTable{
			Services: map[string]*config.Service{"identity": {URL: upstream.URL, Target: target}},
			Routes:   opts.routes,
		},
		Verifier: verifier,
		Checker:  opts.checker,
		Logger:   zerolog.Nop(),
	})
	if err != nil {
		t.Fatalf("building the gateway: %v", err)
	}
	t.Cleanup(func() { _ = gateway.Close() })

	return gateway
}

// publicRoute and protectedRoute are the fixtures most tests route through.
func publicRoute() config.Route {
	return config.Route{
		Path:        "/api/v1/auth/login",
		Methods:     []string{"POST"},
		Service:     "identity",
		Auth:        config.AuthPublic,
		StripPrefix: "/api/v1",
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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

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
	if call.correlationID == "" {
		t.Error("the correlation id was not propagated to the upstream")
	}
}

func TestProtectedRouteRejectsMissingToken(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)

	if got := recorder.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
		t.Errorf("WWW-Authenticate = %q, want a Bearer challenge", got)
	}
}

func TestProtectedRouteForwardsVerifiedIdentity(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{protectedRoute()}})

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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{route}})

	target := "/api/v1/ws?" + auth.QueryTokenParam + "=" + signedToken(t, "user-42", time.Hour)
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: the browser WebSocket API cannot send an Authorization header", recorder.Code)
	}

	call := lastCall()
	// chat serves the socket at /ws on its own listener, so the public prefix
	// has to come off: forwarding /channels/{id}/ws would 404 and the real
	// time demo would never connect.
	if call.path != "/ws" {
		t.Errorf("upstream path = %q, want %q", call.path, "/ws")
	}
	if strings.Contains(call.query, auth.QueryTokenParam) {
		t.Errorf("upstream query = %q: the access token must not be forwarded", call.query)
	}
	if call.userID != "user-42" {
		t.Errorf("upstream X-User-Id = %q, want %q", call.userID, "user-42")
	}

	// SCRUM-141: `chat` reads X-Correlation-Id on the handshake (ADR-0008),
	// and it has to be the same id the gateway logged and echoed to the
	// client, so the two sides' logs can be tied together.
	echoed := recorder.Result().Header.Get(observability.CorrelationIDHeader)
	if echoed == "" {
		t.Fatalf("response %s was empty, want a generated id", observability.CorrelationIDHeader)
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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))

	call := lastCall()
	echoed := recorder.Result().Header.Get(observability.CorrelationIDHeader)
	if call.correlationID == "" || call.correlationID != echoed {
		t.Errorf("upstream X-Correlation-Id = %q, want the id echoed to the client (%q)", call.correlationID, echoed)
	}
	if _, err := uuid.Parse(call.correlationID); err != nil {
		t.Errorf("upstream X-Correlation-Id = %q, want a UUID: the bus rejects any other", call.correlationID)
	}
}

func TestClientSuppliedCorrelationIDIsDiscarded(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	request.Header.Set(observability.CorrelationIDHeader, "forged-by-the-client")
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	call := lastCall()
	if call.correlationID == "forged-by-the-client" {
		t.Fatal("a client managed to choose the correlation id the services see")
	}
	if echoed := recorder.Result().Header.Get(observability.CorrelationIDHeader); call.correlationID != echoed {
		t.Errorf("upstream X-Correlation-Id = %q, want the gateway's own id (%q)", call.correlationID, echoed)
	}
}

func TestUnknownRouteAndMethodProduceProblemDocuments(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/nothing/here", nil))
	assertProblem(t, recorder.Result(), http.StatusNotFound)

	recorder = httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/api/v1/auth/login", nil))
	assertProblem(t, recorder.Result(), http.StatusMethodNotAllowed)
}

func TestUnreachableUpstreamProducesBadGateway(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{route}})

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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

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
	gateway := newGateway(t, upstream, testGatewayOptions{routes: []config.Route{publicRoute()}})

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
	gateway := newGateway(t, upstream, testGatewayOptions{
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
		Config:   config.Config{RateLimit: config.RateLimit{Enabled: false}},
		Routes:   routes,
		Verifier: verifier,
		Logger:   zerolog.Nop(),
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

func TestRouteTimeoutOverridesTheGlobalDefault(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		close(release)
		upstream.Close()
	}()

	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parsing the upstream url: %v", err)
	}

	// The global default would let this request run for two seconds; the
	// route cuts it at 50ms, which is what proves the override is applied.
	route := publicRoute()
	route.Timeout = "50ms"

	verifier, err := auth.NewVerifier(config.JWT{Algorithm: config.AlgHS256, Secret: testSecret})
	if err != nil {
		t.Fatalf("building the verifier: %v", err)
	}

	gateway, err := router.New(router.Dependencies{
		Config: config.Config{UpstreamTimeout: 2 * time.Second},
		Routes: config.RouteTable{
			Services: map[string]*config.Service{"identity": {URL: upstream.URL, Target: target}},
			Routes:   []config.Route{route},
		},
		Verifier: verifier,
		Logger:   zerolog.Nop(),
	})
	if err != nil {
		t.Fatalf("building the gateway: %v", err)
	}
	defer gateway.Close()

	started := time.Now()
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))

	assertProblem(t, recorder.Result(), http.StatusGatewayTimeout)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("took %v, want the route's 50ms timeout rather than the 2s default", elapsed)
	}
}

func TestRevokedTokenIsRejected(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	checker := &fakeChecker{revoked: map[string]bool{"revoked-jti": true}}
	gateway := newGateway(t, upstream, testGatewayOptions{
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
	gateway := newGateway(t, upstream, testGatewayOptions{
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
	gateway := newGateway(t, upstream, testGatewayOptions{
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

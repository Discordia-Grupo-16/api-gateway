package router_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/router"
	"github.com/rs/zerolog"
)

// fakeTickets is an in-memory TicketStore with the same single-use semantics as
// the Redis one.
type fakeTickets struct {
	mu         sync.Mutex
	next       int
	live       map[string]auth.TicketIdentity
	issueErr   error
	redeemErr  error
	redeemCall int
}

func newFakeTickets() *fakeTickets {
	return &fakeTickets{live: map[string]auth.TicketIdentity{}}
}

func (f *fakeTickets) Issue(_ context.Context, identity auth.TicketIdentity) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.issueErr != nil {
		return "", f.issueErr
	}
	f.next++
	ticket := "ticket-" + string(rune('a'+f.next))
	f.live[ticket] = identity
	return ticket, nil
}

func (f *fakeTickets) Redeem(_ context.Context, ticket string) (auth.TicketIdentity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redeemCall++
	if f.redeemErr != nil {
		return auth.TicketIdentity{}, f.redeemErr
	}
	identity, ok := f.live[ticket]
	if !ok {
		return auth.TicketIdentity{}, auth.ErrTicketInvalid
	}
	delete(f.live, ticket)
	return identity, nil
}

// expire simulates the Redis TTL running out.
func (f *fakeTickets) expire(ticket string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.live, ticket)
}

// wsRoutes are the two routes SCRUM-150 adds, in the shape routes.yaml has.
func wsRoutes() []config.Route {
	return []config.Route{
		{
			Path:        "/api/v1/ws",
			Methods:     []string{"GET"},
			Service:     "identity",
			Auth:        config.AuthTicket,
			StripPrefix: "/api/v1",
			WebSocket:   true,
		},
		{
			Path:        "/api/v1/ws-ticket",
			Methods:     []string{"POST"},
			Handler:     config.HandlerWSTicket,
			Auth:        config.AuthRequired,
			StripPrefix: "/api/v1",
		},
	}
}

// issueTicket asks the gateway for a ticket the way a client does.
func issueTicket(t *testing.T, gateway http.Handler, accessToken string) string {
	t.Helper()

	request := httptest.NewRequest(http.MethodPost, "/api/v1/ws-ticket", nil)
	request.Header.Set("Authorization", "Bearer "+accessToken)
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("POST /ws-ticket status = %d, want 200, body %s", recorder.Code, recorder.Body)
	}

	var body struct {
		Data struct {
			Ticket    string `json:"ticket"`
			ExpiresIn int    `json:"expiresIn"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding the ticket response: %v", err)
	}
	if body.Data.Ticket == "" {
		t.Fatal("ticket = empty, want a value")
	}
	return body.Data.Ticket
}

func openSocket(gateway http.Handler, query string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/ws?"+query, nil))
	return recorder
}

func TestWSTicketIsIssuedToAnAuthenticatedCaller(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes()})

	request := httptest.NewRequest(http.MethodPost, "/api/v1/ws-ticket", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, "user-42", time.Hour))
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store: a ticket must not be cached", got)
	}

	var body struct {
		Data struct {
			Ticket    string `json:"ticket"`
			ExpiresIn int    `json:"expiresIn"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding the response: %v", err)
	}
	if body.Data.Ticket == "" {
		t.Error("data.ticket = empty, want a value")
	}
	if body.Data.ExpiresIn != 30 {
		t.Errorf("data.expiresIn = %d, want 30", body.Data.ExpiresIn)
	}
}

func TestWSTicketRequiresAValidAccessToken(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes()})

	tests := map[string]string{
		"no token":      "",
		"expired token": "Bearer " + signedToken(t, "user-42", -time.Hour),
		"garbage":       "Bearer not-a-jwt",
	}
	for name, header := range tests {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/ws-ticket", nil)
			if header != "" {
				request.Header.Set("Authorization", header)
			}
			recorder := httptest.NewRecorder()
			gateway.ServeHTTP(recorder, request)

			assertProblem(t, recorder.Result(), http.StatusUnauthorized)
		})
	}
}

func TestWSTicketIsNotIssuedForARevokedToken(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	checker := &fakeChecker{revoked: map[string]bool{"gone": true}}
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), checker: checker})

	request := httptest.NewRequest(http.MethodPost, "/api/v1/ws-ticket", nil)
	request.Header.Set("Authorization", "Bearer "+signedTokenWithJTI(t, "user-42", "gone", time.Hour))
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
}

func TestWSTicketOpensTheSocketWithTheIdentityOfTheIssuer(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes()})

	ticket := issueTicket(t, gateway, signedToken(t, "user-42", time.Hour))
	recorder := openSocket(gateway, auth.QueryTicketParam+"="+ticket)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}

	call := lastCall()
	if call.userID != "user-42" {
		t.Errorf("upstream X-User-Id = %q, want the user the ticket was issued to", call.userID)
	}
	if call.role != "member" {
		t.Errorf("upstream X-User-Role = %q, want the role of the token", call.role)
	}
	if strings.Contains(call.query, auth.QueryTicketParam) {
		t.Errorf("upstream query = %q: the ticket must not be forwarded", call.query)
	}
}

func TestWSTicketWorksOnlyOnce(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes()})

	ticket := issueTicket(t, gateway, signedToken(t, "user-42", time.Hour))
	query := auth.QueryTicketParam + "=" + ticket

	if got := openSocket(gateway, query).Code; got != http.StatusOK {
		t.Fatalf("first use status = %d, want 200", got)
	}
	second := openSocket(gateway, query)
	assertProblem(t, second.Result(), http.StatusUnauthorized)
}

func TestWSTicketThatExpiredIsRefused(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	tickets := newFakeTickets()
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), tickets: tickets})

	ticket := issueTicket(t, gateway, signedToken(t, "user-42", time.Hour))
	tickets.expire(ticket)

	assertProblem(t, openSocket(gateway, auth.QueryTicketParam+"="+ticket).Result(), http.StatusUnauthorized)
}

func TestWSTicketThatWasNeverIssuedIsRefused(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes()})

	assertProblem(t, openSocket(gateway, auth.QueryTicketParam+"=made-up").Result(), http.StatusUnauthorized)
}

// A session revoked after the ticket was issued (logout, suspension, password
// reset) must not get a socket out of a ticket that is still alive.
func TestWSTicketOfARevokedSessionIsRefused(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	checker := &fakeChecker{revoked: map[string]bool{}}
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), checker: checker})

	ticket := issueTicket(t, gateway, signedTokenWithJTI(t, "user-42", "session-1", time.Hour))
	checker.revoked["session-1"] = true

	assertProblem(t, openSocket(gateway, auth.QueryTicketParam+"="+ticket).Result(), http.StatusUnauthorized)
}

func TestWSHandshakeFailsClosedWhenTheTicketStoreIsDown(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	tickets := newFakeTickets()
	tickets.redeemErr = errors.New("redis: connection refused")
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), tickets: tickets})

	recorder := openSocket(gateway, auth.QueryTicketParam+"=anything")

	assertProblem(t, recorder.Result(), http.StatusServiceUnavailable)
}

func TestWSTicketIssuingReportsAnUnavailableStore(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	tickets := newFakeTickets()
	tickets.issueErr = errors.New("redis: connection refused")
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), tickets: tickets})

	request := httptest.NewRequest(http.MethodPost, "/api/v1/ws-ticket", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, "user-42", time.Hour))
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	assertProblem(t, recorder.Result(), http.StatusServiceUnavailable)
}

// The transition: while WS_ALLOW_QUERY_TOKEN is on, a client that has not been
// updated yet keeps its socket.
func TestWSHandshakeAcceptsTheLegacyTokenWhileTheTransitionIsOpen(t *testing.T) {
	upstream, lastCall := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), allowQueryToken: true})

	recorder := openSocket(gateway, auth.QueryTokenParam+"="+signedToken(t, "user-42", time.Hour))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: old clients must not lose the socket mid-transition", recorder.Code)
	}
	if call := lastCall(); call.userID != "user-42" || strings.Contains(call.query, auth.QueryTokenParam) {
		t.Errorf("upstream saw user %q and query %q, want user-42 and no access token", call.userID, call.query)
	}
}

func TestWSHandshakeRefusesTheLegacyTokenOnceTheTransitionIsClosed(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), allowQueryToken: false})

	recorder := openSocket(gateway, auth.QueryTokenParam+"="+signedToken(t, "user-42", time.Hour))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
}

// A request that carries a ticket is judged by the ticket alone: a valid
// access token next to a bad ticket must not rescue it.
func TestWSBadTicketIsNotRescuedByTheLegacyToken(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), allowQueryToken: true})

	query := auth.QueryTicketParam + "=made-up&" + auth.QueryTokenParam + "=" + signedToken(t, "user-42", time.Hour)

	assertProblem(t, openSocket(gateway, query).Result(), http.StatusUnauthorized)
}

func TestWSHandshakeWithoutCredentialsIsRefused(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	for _, allow := range []bool{true, false} {
		gateway := newGateway(t, upstream, testGatewayOptions{routes: wsRoutes(), allowQueryToken: allow})

		assertProblem(t, openSocket(gateway, "").Result(), http.StatusUnauthorized)
	}
}

func TestWSTicketRoutesNeedATicketStore(t *testing.T) {
	upstream, _ := newUpstream(t, http.StatusOK)
	// Build the gateway by hand: newGateway always supplies a store.
	opts := testGatewayOptions{routes: wsRoutes()}
	cfg := config.Config{JWT: config.JWT{Algorithm: config.AlgHS256, Secret: testSecret}}
	verifier, err := auth.NewVerifier(cfg.JWT)
	if err != nil {
		t.Fatalf("building the verifier: %v", err)
	}

	_, err = router.New(router.Dependencies{
		Config:   cfg,
		Routes:   config.RouteTable{Services: map[string]*config.Service{}, Routes: opts.routes},
		Verifier: verifier,
		Logger:   zerolog.Nop(),
	})
	if err == nil {
		t.Fatal("router.New() = nil error, want a refusal: a ticket route without a store would serve the socket unprotected")
	}
	_ = upstream
}

// The committed routes.yaml is what runs in production, so it is what proves
// the socket is behind a ticket and the ticket route is rate limited.
func TestShippedRoutesPutTheSocketBehindATicket(t *testing.T) {
	shipped := newShippedGateway(t)

	// No credentials at all: refused, never proxied to chat.
	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/ws", nil))
	assertProblem(t, recorder.Result(), http.StatusUnauthorized)

	// An access token in the URL is not enough once the transition is closed
	// (the test config leaves WS_ALLOW_QUERY_TOKEN off).
	recorder = httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/api/v1/ws?"+auth.QueryTokenParam+"="+signedToken(t, "user-42", time.Hour), nil))
	assertProblem(t, recorder.Result(), http.StatusUnauthorized)

	// The documented flow works end to end and reaches chat as the issuer.
	ticket := issueTicket(t, shipped.gateway, signedToken(t, "user-42", time.Hour))
	recorder = httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/api/v1/ws?"+auth.QueryTicketParam+"="+ticket, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := shipped.chat().userID; got != "user-42" {
		t.Errorf("chat saw X-User-Id %q, want user-42", got)
	}
}

func TestShippedWSTicketRouteIsRateLimited(t *testing.T) {
	shipped := newShippedGateway(t)
	token := signedToken(t, "user-42", time.Hour)

	var last int
	for range 31 {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/ws-ticket", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		shipped.gateway.ServeHTTP(recorder, request)
		last = recorder.Code
	}

	if last != http.StatusTooManyRequests {
		t.Errorf("31st request status = %d, want 429: ws-ticket allows 30 a minute", last)
	}
}

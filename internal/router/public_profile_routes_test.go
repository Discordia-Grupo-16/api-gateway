package router_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/router"
	"github.com/rs/zerolog"
)

const publicProfileUserID = "5b0f8a7e-3c1d-4e29-9a6b-2d7c41f0e8a3"

// shippedUpstreams is a gateway built from the committed route table and the
// recorder of what each fake upstream received.
type shippedUpstreams struct {
	gateway   *router.Gateway
	identity  func() upstreamCall
	community func() upstreamCall
	chat      func() upstreamCall
}

// newShippedGateway assembles the gateway from the route table committed to the
// repository, with one fake upstream per service. Routing the real table is what
// proves a path declared in routes.yaml reaches the service that owns it.
func newShippedGateway(t *testing.T) shippedUpstreams {
	t.Helper()

	identityServer, identityCall := newUpstream(t, http.StatusOK)
	communityServer, communityCall := newUpstream(t, http.StatusOK)
	chatServer, chatCall := newUpstream(t, http.StatusOK)

	t.Setenv("UPSTREAM_IDENTITY_URL", identityServer.URL)
	t.Setenv("UPSTREAM_COMMUNITY_URL", communityServer.URL)
	t.Setenv("UPSTREAM_CHAT_URL", chatServer.URL)

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("loading the committed routes.yaml: %v", err)
	}

	cfg := config.Config{
		Environment:     config.EnvDevelopment,
		UpstreamTimeout: 2 * time.Second,
		CORS:            config.CORS{AllowedOrigins: []string{"http://localhost:5173"}},
		JWT:             config.JWT{Algorithm: config.AlgHS256, Secret: testSecret},
	}
	verifier, err := auth.NewVerifier(cfg.JWT)
	if err != nil {
		t.Fatalf("building the verifier: %v", err)
	}

	gateway, err := router.New(router.Dependencies{
		Config:   cfg,
		Routes:   table,
		Verifier: verifier,
		Tickets:  newFakeTickets(),
		Logger:   zerolog.Nop(),
	})
	if err != nil {
		t.Fatalf("building the gateway: %v", err)
	}
	t.Cleanup(func() { _ = gateway.Close() })

	return shippedUpstreams{gateway: gateway, identity: identityCall, community: communityCall, chat: chatCall}
}

// shippedGateway is newShippedGateway for the tests that only look at identity
// and community.
func shippedGateway(t *testing.T) (gateway *router.Gateway, identity, community func() upstreamCall) {
	t.Helper()
	s := newShippedGateway(t)
	return s.gateway, s.identity, s.community
}

func authorized(t *testing.T, method, target string) *http.Request {
	t.Helper()

	request := httptest.NewRequest(method, target, nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, "caller-1", time.Hour))
	return request
}

func TestPublicProfileIsProxiedToIdentity(t *testing.T) {
	gateway, identity, _ := shippedGateway(t)

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, "/api/v1/users/"+publicProfileUserID))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := identity()
	if want := "/users/" + publicProfileUserID; call.path != want {
		t.Errorf("identity saw path %q, want %q: the public prefix must be stripped", call.path, want)
	}
	if call.userID != "caller-1" {
		t.Errorf("identity saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
	}
}

func TestPublicProfilesByBatchAreProxiedToIdentity(t *testing.T) {
	gateway, identity, _ := shippedGateway(t)

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, "/api/v1/users?ids=a,b"))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := identity()
	if call.path != "/users" {
		t.Errorf("identity saw path %q, want %q", call.path, "/users")
	}
	if call.query != "ids=a,b" {
		t.Errorf("identity saw query %q, want the ids to be forwarded untouched", call.query)
	}
}

func TestPublicProfileRoutesRequireAToken(t *testing.T) {
	for _, target := range []string{"/api/v1/users/" + publicProfileUserID, "/api/v1/users?ids=a,b"} {
		t.Run(target, func(t *testing.T) {
			gateway, identity, _ := shippedGateway(t)

			recorder := httptest.NewRecorder()
			gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))

			assertProblem(t, recorder.Result(), http.StatusUnauthorized)
			if call := identity(); call.path != "" {
				t.Errorf("identity was reached with path %q without a token", call.path)
			}
		})
	}
}

// The batch route shares its path with registration, which is public and tightly
// rate limited. Neither may leak its settings into the other.
func TestRegistrationStaysPublicNextToTheBatchRoute(t *testing.T) {
	gateway, identity, _ := shippedGateway(t)

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/users", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: registration must not require a token", recorder.Code)
	}
	if call := identity(); call.path != "/users" {
		t.Errorf("identity saw path %q, want %q", call.path, "/users")
	}
}

// `me` is a literal segment next to the {userId} parameter. The literal has to
// win, otherwise the own profile would be requested as the profile of "me".
func TestOwnProfileIsNotShadowedByTheUserIDRoute(t *testing.T) {
	gateway, identity, _ := shippedGateway(t)

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, "/api/v1/users/me"))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if call := identity(); call.path != "/users/me" {
		t.Errorf("identity saw path %q, want %q", call.path, "/users/me")
	}
}

func TestServersInCommonFilterReachesCommunity(t *testing.T) {
	gateway, _, community := shippedGateway(t)

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, "/api/v1/servers/?withUser="+publicProfileUserID))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := community()
	if call.path != "/servers/" {
		t.Errorf("community saw path %q, want %q", call.path, "/servers/")
	}
	if want := "withUser=" + publicProfileUserID; call.query != want {
		t.Errorf("community saw query %q, want %q: the filter must not be dropped", call.query, want)
	}
}

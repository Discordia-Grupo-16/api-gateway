package router_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const readChannelID = "9f1c0b6e-2a4d-4c1e-9b7a-1d2e3f4a5b6c"

func authorizedWithBody(t *testing.T, method, target, body string) *http.Request {
	t.Helper()

	request := authorized(t, method, target)
	request.Body = httptest.NewRequest(method, target, strings.NewReader(body)).Body
	request.ContentLength = int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

// The three read-state routes belong to chat, including the two under
// /users/me, which is otherwise identity's prefix. Routing the committed table is
// what proves each path reaches the service that owns it.
func TestReadStateRoutesReachChat(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		target   string
		body     string
		wantPath string
	}{
		{"unread", http.MethodGet, "/api/v1/users/me/unread", "", "/users/me/unread"},
		{"read-all", http.MethodPut, "/api/v1/users/me/read-all", "", "/users/me/read-all"},
		{"mark a channel as read", http.MethodPut, "/api/v1/channels/" + readChannelID + "/read",
			`{"messageId":"11111111-0000-4000-8000-000000000001"}`, "/channels/" + readChannelID + "/read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorizedWithBody(t, tt.method, tt.target, tt.body))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}
			call := shipped.chat()
			if call.path != tt.wantPath {
				t.Errorf("chat saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, tt.wantPath)
			}
			if call.method != tt.method {
				t.Errorf("chat saw method %q, want %q", call.method, tt.method)
			}
			if call.userID != "caller-1" {
				t.Errorf("chat saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
			}
			if call.body != tt.body {
				t.Errorf("chat saw body %q, want %q: the messageId must reach chat untouched", call.body, tt.body)
			}
			if id := shipped.identity().path; id != "" {
				t.Errorf("identity was reached with path %q: read state is not its business", id)
			}
		})
	}
}

func TestReadStateRoutesRequireAToken(t *testing.T) {
	tests := []struct{ method, target string }{
		{http.MethodGet, "/api/v1/users/me/unread"},
		{http.MethodPut, "/api/v1/users/me/read-all"},
		{http.MethodPut, "/api/v1/channels/" + readChannelID + "/read"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.target, nil))

			assertProblem(t, recorder.Result(), http.StatusUnauthorized)
			if call := shipped.chat(); call.path != "" {
				t.Errorf("chat was reached with path %q without a token", call.path)
			}
		})
	}
}

// A client-supplied identity must never reach chat: it is the only source of
// the user a read state is written for.
func TestReadStateRoutesIgnoreAClientSuppliedIdentity(t *testing.T) {
	shipped := newShippedGateway(t)
	request := authorized(t, http.MethodGet, "/api/v1/users/me/unread")
	request.Header.Set("X-User-Id", "someone-else")

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := shipped.chat().userID; got != "caller-1" {
		t.Errorf("chat saw X-User-Id %q, want the verified caller %q", got, "caller-1")
	}
}

// Wrong methods must not slip through to chat: GET on a PUT-only route, and the
// other way round.
func TestReadStateRoutesRejectOtherMethods(t *testing.T) {
	tests := []struct{ method, target string }{
		{http.MethodPost, "/api/v1/users/me/unread"},
		{http.MethodGet, "/api/v1/users/me/read-all"},
		{http.MethodPost, "/api/v1/channels/" + readChannelID + "/read"},
		{http.MethodGet, "/api/v1/channels/" + readChannelID + "/read"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorized(t, tt.method, tt.target))

			if recorder.Code == http.StatusOK {
				t.Fatalf("status = 200, want the method to be rejected")
			}
			if call := shipped.chat(); call.path != "" {
				t.Errorf("chat was reached with path %q for a method the table does not allow", call.path)
			}
		})
	}
}

// Adding paths under /users/me must not change who answers the ones that were
// already there: the own profile is still identity's, and a user id is still a
// user id.
func TestReadStateRoutesDoNotShadowTheProfileRoutes(t *testing.T) {
	tests := []struct {
		target       string
		wantIdentity string
	}{
		{"/api/v1/users/me", "/users/me"},
		{"/api/v1/users/" + publicProfileUserID, "/users/" + publicProfileUserID},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, tt.target))

			if got := shipped.identity().path; got != tt.wantIdentity {
				t.Errorf("identity saw path %q, want %q", got, tt.wantIdentity)
			}
			if call := shipped.chat(); call.path != "" {
				t.Errorf("chat was reached with path %q: it must not take identity's paths", call.path)
			}
		})
	}
}

// Marking a channel as read happens on every channel switch, so it rides the
// platform-wide throttle and gets no tighter limit of its own. A normal session
// of channel switching must never be answered with 429.
func TestMarkAsReadIsNotThrottledByANormalSession(t *testing.T) {
	gateway := newShippedGateway(t).gateway
	target := "/api/v1/channels/" + readChannelID + "/read"
	body := `{"messageId":"11111111-0000-4000-8000-000000000001"}`

	start := time.Now()
	for attempt := 1; attempt <= 60; attempt++ {
		recorder := httptest.NewRecorder()
		gateway.ServeHTTP(recorder, authorizedWithBody(t, http.MethodPut, target, body))
		if recorder.Code != http.StatusOK {
			t.Fatalf("attempt %d (%s in): status = %d, want 200", attempt, time.Since(start), recorder.Code)
		}
	}
}

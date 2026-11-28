package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	notificationServerID  = "0b9a3f57-2a71-4c1e-8f2a-7c1d4b2e9c10"
	notificationChannelID = "6f1c1f0e-0c3a-4d43-9a55-3f5d3c6f9a01"
	notificationBody      = `{"level":"all","muted":false}`
)

// The three notification-settings paths belong to chat, including the one under
// /users/me, which is otherwise identity's prefix. Routing the committed table
// is what proves each path reaches the service that owns it.
func TestNotificationSettingsRoutesReachChat(t *testing.T) {
	serverTarget := "/api/v1/users/me/notification-settings/servers/" + notificationServerID
	channelTarget := "/api/v1/users/me/notification-settings/channels/" + notificationChannelID
	tests := []struct {
		name     string
		method   string
		target   string
		body     string
		wantPath string
	}{
		{"list", http.MethodGet, "/api/v1/users/me/notification-settings", "", "/users/me/notification-settings"},
		{"save a server", http.MethodPut, serverTarget, notificationBody, "/users/me/notification-settings/servers/" + notificationServerID},
		{"reset a server", http.MethodDelete, serverTarget, "", "/users/me/notification-settings/servers/" + notificationServerID},
		{"save a channel", http.MethodPut, channelTarget, notificationBody, "/users/me/notification-settings/channels/" + notificationChannelID},
		{"reset a channel", http.MethodDelete, channelTarget, "", "/users/me/notification-settings/channels/" + notificationChannelID},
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
				t.Errorf("chat saw body %q, want %q: level and muted must reach chat untouched", call.body, tt.body)
			}
			if id := shipped.identity().path; id != "" {
				t.Errorf("identity was reached with path %q: notification settings are not its business", id)
			}
			if c := shipped.community().path; c != "" {
				t.Errorf("community was reached with path %q: notification settings are not its business", c)
			}
		})
	}
}

func TestNotificationSettingsRoutesRequireAToken(t *testing.T) {
	tests := []struct{ method, target string }{
		{http.MethodGet, "/api/v1/users/me/notification-settings"},
		{http.MethodPut, "/api/v1/users/me/notification-settings/servers/" + notificationServerID},
		{http.MethodDelete, "/api/v1/users/me/notification-settings/servers/" + notificationServerID},
		{http.MethodPut, "/api/v1/users/me/notification-settings/channels/" + notificationChannelID},
		{http.MethodDelete, "/api/v1/users/me/notification-settings/channels/" + notificationChannelID},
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
// the user a setting is saved for, and a forged one would let a caller change
// someone else's preferences.
func TestNotificationSettingsRoutesIgnoreAClientSuppliedIdentity(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/users/me/notification-settings/servers/" + notificationServerID
	request := authorizedWithBody(t, http.MethodPut, target, notificationBody)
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

// Wrong methods must not slip through to chat: the list is GET-only and the two
// scoped paths take PUT and DELETE only.
func TestNotificationSettingsRoutesRejectOtherMethods(t *testing.T) {
	serverTarget := "/api/v1/users/me/notification-settings/servers/" + notificationServerID
	channelTarget := "/api/v1/users/me/notification-settings/channels/" + notificationChannelID
	tests := []struct{ method, target string }{
		{http.MethodPost, "/api/v1/users/me/notification-settings"},
		{http.MethodPut, "/api/v1/users/me/notification-settings"},
		{http.MethodDelete, "/api/v1/users/me/notification-settings"},
		{http.MethodGet, serverTarget},
		{http.MethodPost, serverTarget},
		{http.MethodPatch, serverTarget},
		{http.MethodGet, channelTarget},
		{http.MethodPost, channelTarget},
		{http.MethodPatch, channelTarget},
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
// already there: the own profile and the unread list keep their owners.
func TestNotificationSettingsRoutesDoNotShadowTheNeighbours(t *testing.T) {
	tests := []struct {
		target       string
		wantIdentity string
		wantChat     string
	}{
		{"/api/v1/users/me", "/users/me", ""},
		{"/api/v1/users/" + publicProfileUserID, "/users/" + publicProfileUserID, ""},
		{"/api/v1/users/me/unread", "", "/users/me/unread"},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, tt.target))

			if got := shipped.identity().path; got != tt.wantIdentity {
				t.Errorf("identity saw path %q, want %q", got, tt.wantIdentity)
			}
			if got := shipped.chat().path; got != tt.wantChat {
				t.Errorf("chat saw path %q, want %q", got, tt.wantChat)
			}
		})
	}
}

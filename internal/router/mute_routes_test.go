package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	muteServerID  = "5b8c2d1e-3f4a-4e6b-9a7c-8d0e1f2a3b4c"
	muteUserID    = "c3a1e5f7-2b4d-4c6e-8f0a-1b3d5e7f9a2c"
	muteChannelID = "e2d4f6a8-1c3b-4d5e-9f7a-0b2c4d6e8f1a"
)

// Muting and lifting the mute share one path. Both verbs must reach community
// with the prefix stripped and the verified caller: it decides permission,
// hierarchy and the 404, the gateway only routes.
func TestMuteRoutesReachCommunity(t *testing.T) {
	target := "/api/v1/servers/" + muteServerID + "/mutes/" + muteUserID

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorizedWithBody(t, method, target, `{"duration_seconds":600}`))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}
			call := shipped.community()
			if want := "/servers/" + muteServerID + "/mutes/" + muteUserID; call.path != want {
				t.Errorf("community saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, want)
			}
			if call.method != method {
				t.Errorf("community saw method %q, want %q", call.method, method)
			}
			if call.userID != "caller-1" {
				t.Errorf("community saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
			}
		})
	}
}

func TestMuteRoutesRequireAToken(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/servers/" + muteServerID + "/mutes/" + muteUserID

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, target, nil))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
	if call := shipped.community(); call.path != "" {
		t.Errorf("community was reached with path %q without a token", call.path)
	}
}

// Only PUT and DELETE are declared: a GET must not fall into some other
// {serverId} route and reach community by accident.
func TestMuteRouteRejectsOtherMethods(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/servers/" + muteServerID + "/mutes/" + muteUserID

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, target))

	if recorder.Code != http.StatusMethodNotAllowed && recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 405 or 404", recorder.Code)
	}
	if call := shipped.community(); call.path != "" {
		t.Errorf("community was reached with path %q on a GET", call.path)
	}
}

// The mute path must not shadow the kick (DELETE /members/{userId}) or the ban
// routes, which sit next to it under the same {serverId}.
func TestMuteRouteDoesNotShadowItsNeighbours(t *testing.T) {
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodDelete, "/servers/" + muteServerID + "/members/" + muteUserID},
		{http.MethodPut, "/servers/" + muteServerID + "/bans/" + muteUserID},
		{http.MethodDelete, "/servers/" + muteServerID + "/bans/" + muteUserID},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorized(t, tc.method, "/api/v1"+tc.path))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}
			if call := shipped.community(); call.path != tc.path || call.method != tc.method {
				t.Errorf("community saw %s %q, want %s %q", call.method, call.path, tc.method, tc.path)
			}
		})
	}
}

// The voice permission refresh belongs to chat, not community: it checks its own
// projection and applies the result in LiveKit.
func TestVoicePermissionsReachChat(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/channels/" + muteChannelID + "/voice-permissions"

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodPut, target))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := shipped.chat()
	if want := "/channels/" + muteChannelID + "/voice-permissions"; call.path != want {
		t.Errorf("chat saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, want)
	}
	if call.method != http.MethodPut {
		t.Errorf("chat saw method %q, want PUT", call.method)
	}
	if call.userID != "caller-1" {
		t.Errorf("chat saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
	}
}

func TestVoicePermissionsRequireAToken(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/channels/" + muteChannelID + "/voice-permissions"

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, target, nil))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
	if call := shipped.chat(); call.path != "" {
		t.Errorf("chat was reached with path %q without a token", call.path)
	}
}

package router_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	voiceServerID  = "3d2f6c1a-7b5e-4a90-8c34-0e1f2a3b4c5d"
	webhookTarget  = "/api/v1/webhooks/livekit"
	snapshotTarget = "/api/v1/servers/" + voiceServerID + "/voice-participants"

	// LiveKit sends a bare JWT in Authorization, with no "Bearer " prefix, and
	// the JSON below is deliberately not in the form encoding/json would write:
	// extra spaces, unsorted keys and a \u escape. Any parse and re-serialise in
	// the gateway changes these bytes and breaks the body's sha256. The gateway
	// never reads the token on a public route, so an opaque value is enough;
	// a JWT-shaped literal would trip gitleaks.
	livekitAuthorization = "fake-livekit-signature.not-a-real-token"
	livekitBody          = `{ "room":"9f1c0b6e",  "event" : "participant_joined", "id":"EV_á" }`
)

func webhookRequest() *http.Request {
	request := httptest.NewRequest(http.MethodPost, webhookTarget, strings.NewReader(livekitBody))
	request.Header.Set("Authorization", livekitAuthorization)
	request.Header.Set("Content-Type", "application/webhook+json")
	return request
}

// chat verifies LiveKit's signature over the raw body, so the gateway must hand
// over both exactly as they arrived.
func TestLiveKitWebhookReachesChatUntouched(t *testing.T) {
	shipped := newShippedGateway(t)

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, webhookRequest())

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: the route is public, no session token is needed", recorder.Code)
	}
	call := shipped.chat()
	if call.path != "/webhooks/livekit" {
		t.Errorf("chat saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, "/webhooks/livekit")
	}
	if call.authorization != livekitAuthorization {
		t.Errorf("chat saw Authorization %q, want %q: LiveKit's signature must not be dropped or rewritten",
			call.authorization, livekitAuthorization)
	}
	if call.body != livekitBody {
		t.Errorf("chat saw body %q, want %q: any change to the bytes invalidates the signed sha256",
			call.body, livekitBody)
	}
	if call.userID != "" {
		t.Errorf("chat saw X-User-Id %q, want none: there is no verified user on this route", call.userID)
	}
}

// Public means no JWT check, not trust: an identity header set by the caller
// must still be stripped.
func TestLiveKitWebhookIgnoresAClientSuppliedIdentity(t *testing.T) {
	shipped := newShippedGateway(t)
	request := webhookRequest()
	request.Header.Set("X-User-Id", "someone-else")

	shipped.gateway.ServeHTTP(httptest.NewRecorder(), request)

	if got := shipped.chat().userID; got != "" {
		t.Errorf("chat saw X-User-Id %q, want none", got)
	}
}

func TestLiveKitWebhookOnlyAcceptsPost(t *testing.T) {
	shipped := newShippedGateway(t)

	request := httptest.NewRequest(http.MethodGet, webhookTarget, nil)
	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, request)

	if recorder.Code == http.StatusOK {
		t.Fatalf("status = 200, want the method to be rejected")
	}
	if call := shipped.chat(); call.path != "" {
		t.Errorf("chat was reached with path %q for a method the table does not allow", call.path)
	}
}

func TestVoiceParticipantsSnapshotReachesChat(t *testing.T) {
	shipped := newShippedGateway(t)

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, snapshotTarget))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := shipped.chat()
	if want := "/servers/" + voiceServerID + "/voice-participants"; call.path != want {
		t.Errorf("chat saw path %q, want %q: the snapshot is chat's, not community's", call.path, want)
	}
	if call.userID != "caller-1" {
		t.Errorf("chat saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
	}
	if got := shipped.community().path; got != "" {
		t.Errorf("community was reached with path %q: /servers/{serverId} is its prefix, not this path", got)
	}
}

func TestVoiceParticipantsSnapshotRequiresAToken(t *testing.T) {
	shipped := newShippedGateway(t)

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, snapshotTarget, nil))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
	if call := shipped.chat(); call.path != "" {
		t.Errorf("chat was reached with path %q without a token", call.path)
	}
}

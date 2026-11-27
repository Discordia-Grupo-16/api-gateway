package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// reactionPath is the reactions route of the message used by the tests in this
// file, with the emoji segment exactly as the client encoded it.
func reactionPath(encodedEmoji string) string {
	return "/channels/" + messageChannelID + "/messages/" + messageID + "/reactions/" + encodedEmoji
}

// The emoji travels percent-encoded in the last segment (SCRUM-49) and chat
// decodes it once to find the reaction. If the gateway decoded it, re-encoded it
// differently or encoded it twice, chat would store or look up another emoji, and
// a keycap such as #️⃣ would lose everything after the '#'. Each case is checked
// on the wire (the bytes the client sent reach chat unchanged) and after chat's
// single decode (it is the emoji the user picked).
func TestReactionRoutesForwardTheEmojiIntact(t *testing.T) {
	emojis := []struct {
		name    string
		emoji   string
		encoded string
	}{
		{"skin tone", "👍🏽", "%F0%9F%91%8D%F0%9F%8F%BD"},
		{"ZWJ sequence with variation selector", "🏳️‍🌈", "%F0%9F%8F%B3%EF%B8%8F%E2%80%8D%F0%9F%8C%88"},
		{"keycap starting with a reserved character", "#️⃣", "%23%EF%B8%8F%E2%83%A3"},
		// Lowercase hex is valid and some clients send it: Go keeps it as the
		// URL's RawPath, which the prefix strip has to trim as well.
		{"lowercase percent-encoding", "👍", "%f0%9f%91%8d"},
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		for _, tc := range emojis {
			t.Run(method+" "+tc.name, func(t *testing.T) {
				shipped := newShippedGateway(t)
				request := authorized(t, method, "/api/v1"+reactionPath(tc.encoded))
				// Whose reaction it is comes from the token alone.
				request.Header.Set("X-User-Id", "someone-else")

				recorder := httptest.NewRecorder()
				shipped.gateway.ServeHTTP(recorder, request)

				if recorder.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", recorder.Code)
				}
				call := shipped.chat()
				if call.method != method {
					t.Errorf("chat saw method %q, want %q", call.method, method)
				}
				if want := reactionPath(tc.encoded); call.requestURI != want {
					t.Errorf("chat received %q, want %q: the prefix must be stripped and the emoji forwarded as the client encoded it",
						call.requestURI, want)
				}
				if want := reactionPath(tc.emoji); call.path != want {
					t.Errorf("chat decoded path = %q, want %q: one decode in chat must give back the emoji",
						call.path, want)
				}
				if call.userID != "caller-1" {
					t.Errorf("chat saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
				}
			})
		}
	}
}

// Reacting and taking a reaction back change what everyone in the channel sees,
// so neither may be reachable without a verified identity.
func TestReactionRoutesRequireAToken(t *testing.T) {
	target := "/api/v1" + reactionPath("%F0%9F%91%8D")
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(method, target, nil))

			assertProblem(t, recorder.Result(), http.StatusUnauthorized)
			if call := shipped.chat(); call.path != "" {
				t.Errorf("chat was reached with path %q without a token", call.path)
			}
		})
	}
}

// The contract only has PUT and DELETE; anything else must stop at the gateway.
func TestReactionRoutesRejectOtherMethods(t *testing.T) {
	target := "/api/v1" + reactionPath("%F0%9F%91%8D")
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorized(t, method, target))

			if recorder.Code == http.StatusOK {
				t.Fatalf("status = 200, want the method to be rejected")
			}
			if call := shipped.chat(); call.path != "" {
				t.Errorf("chat was reached with path %q for a method the table does not allow", call.path)
			}
		})
	}
}

// The reactions route is longer than the edit and delete route of the message;
// adding it must not change where a PATCH on the message itself goes.
func TestReactionRouteDoesNotShadowTheMessageRoute(t *testing.T) {
	shipped := newShippedGateway(t)

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorizedWithBody(t, http.MethodPatch,
		"/api/v1/channels/"+messageChannelID+"/messages/"+messageID, `{"content":"corrected"}`))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got, want := shipped.chat().path, "/channels/"+messageChannelID+"/messages/"+messageID; got != want {
		t.Errorf("chat saw path %q, want %q", got, want)
	}
}

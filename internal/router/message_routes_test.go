package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	messageChannelID = "9f1c0b6e-2a4d-4c1e-9b7a-1d2e3f4a5b6c"
	messageID        = "11111111-0000-4000-8000-000000000001"
)

// Editing and deleting a message belong to chat. Routing the committed table is
// what proves each method reaches the service that owns the message, with the
// /api/v1 prefix stripped and the body untouched.
func TestMessageRoutesReachChat(t *testing.T) {
	target := "/api/v1/channels/" + messageChannelID + "/messages/" + messageID
	wantPath := "/channels/" + messageChannelID + "/messages/" + messageID
	tests := []struct {
		name   string
		method string
		body   string
	}{
		{"edit", http.MethodPatch, `{"content":"corrected"}`},
		{"delete", http.MethodDelete, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorizedWithBody(t, tt.method, target, tt.body))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}
			call := shipped.chat()
			if call.path != wantPath {
				t.Errorf("chat saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, wantPath)
			}
			if call.method != tt.method {
				t.Errorf("chat saw method %q, want %q", call.method, tt.method)
			}
			if call.userID != "caller-1" {
				t.Errorf("chat saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
			}
			if call.body != tt.body {
				t.Errorf("chat saw body %q, want %q: the content must reach chat untouched", call.body, tt.body)
			}
		})
	}
}

// Both writes change what everyone sees, so neither may be reachable without a
// verified identity.
func TestMessageRoutesRequireAToken(t *testing.T) {
	target := "/api/v1/channels/" + messageChannelID + "/messages/" + messageID
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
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

// A client-supplied identity must never reach chat: it decides who counts as
// the author.
func TestMessageRoutesIgnoreAClientSuppliedIdentity(t *testing.T) {
	shipped := newShippedGateway(t)
	request := authorized(t, http.MethodDelete, "/api/v1/channels/"+messageChannelID+"/messages/"+messageID)
	request.Header.Set("X-User-Id", "someone-else")

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, request)

	if got := shipped.chat().userID; got != "caller-1" {
		t.Errorf("chat saw X-User-Id %q, want the verified caller %q", got, "caller-1")
	}
}

// Other methods must not slip through to chat, and the history route keeps
// answering its own GET.
func TestMessageRoutesRejectOtherMethods(t *testing.T) {
	target := "/api/v1/channels/" + messageChannelID + "/messages/" + messageID
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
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

func TestMessageHistoryRouteIsUnchanged(t *testing.T) {
	shipped := newShippedGateway(t)

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, "/api/v1/channels/"+messageChannelID+"/messages"))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got, want := shipped.chat().path, "/channels/"+messageChannelID+"/messages"; got != want {
		t.Errorf("chat saw path %q, want %q: the new route must not shadow the history", got, want)
	}
}

package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const ownershipServerID = "3a7c1e2b-5d4f-4a6b-8c9d-0e1f2a3b4c5d"

// Every ownership transfer route belongs to community, including the one under
// /users/me, which is otherwise identity's prefix.
func TestOwnershipTransferRoutesReachCommunity(t *testing.T) {
	transfer := "/api/v1/servers/" + ownershipServerID + "/ownership-transfer"
	tests := []struct {
		name     string
		method   string
		target   string
		body     string
		wantPath string
	}{
		{"read the last transfer", http.MethodGet, transfer, "",
			"/servers/" + ownershipServerID + "/ownership-transfer"},
		{"propose", http.MethodPost, transfer, `{"to_user_id":"` + publicProfileUserID + `"}`,
			"/servers/" + ownershipServerID + "/ownership-transfer"},
		{"cancel", http.MethodDelete, transfer, "",
			"/servers/" + ownershipServerID + "/ownership-transfer"},
		{"accept", http.MethodPost, transfer + "/acceptance", "",
			"/servers/" + ownershipServerID + "/ownership-transfer/acceptance"},
		{"reject", http.MethodPost, transfer + "/rejection", "",
			"/servers/" + ownershipServerID + "/ownership-transfer/rejection"},
		{"my pending transfers", http.MethodGet, "/api/v1/users/me/ownership-transfers", "",
			"/users/me/ownership-transfers"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorizedWithBody(t, tt.method, tt.target, tt.body))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}
			call := shipped.community()
			if call.path != tt.wantPath {
				t.Errorf("community saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, tt.wantPath)
			}
			if call.method != tt.method {
				t.Errorf("community saw method %q, want %q", call.method, tt.method)
			}
			if call.userID != "caller-1" {
				t.Errorf("community saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
			}
			if call.body != tt.body {
				t.Errorf("community saw body %q, want %q: the recipient must reach community untouched", call.body, tt.body)
			}
			if id := shipped.identity().path; id != "" {
				t.Errorf("identity was reached with path %q: ownership is not its business", id)
			}
		})
	}
}

func TestOwnershipTransferRoutesRequireAToken(t *testing.T) {
	transfer := "/api/v1/servers/" + ownershipServerID + "/ownership-transfer"
	tests := []struct{ method, target string }{
		{http.MethodGet, transfer},
		{http.MethodPost, transfer},
		{http.MethodDelete, transfer},
		{http.MethodPost, transfer + "/acceptance"},
		{http.MethodPost, transfer + "/rejection"},
		{http.MethodGet, "/api/v1/users/me/ownership-transfers"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.target, nil))

			assertProblem(t, recorder.Result(), http.StatusUnauthorized)
			if call := shipped.community(); call.path != "" {
				t.Errorf("community was reached with path %q without a token", call.path)
			}
		})
	}
}

// Adding a path under /users/me must not change who answers the ones that were
// already there.
func TestOwnershipTransferRoutesDoNotShadowTheProfileRoutes(t *testing.T) {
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
			if call := shipped.community(); call.path != "" {
				t.Errorf("community was reached with path %q: it must not take identity's paths", call.path)
			}
		})
	}
}

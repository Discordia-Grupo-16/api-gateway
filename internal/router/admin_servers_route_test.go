package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/golang-jwt/jwt/v5"
)

func TestAdminServersListIsProxiedToCommunity(t *testing.T) {
	const query = "search=community&limit=10&offset=20"
	gateway, _, community := shippedGateway(t)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/servers?"+query, nil)
	request.Header.Set("Authorization", "Bearer "+signedTokenWithClaims(
		t, "staff-1", jwt.MapClaims{"role": "staff"},
	))

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := community()
	if call.method != http.MethodGet || call.path != "/admin/servers" {
		t.Errorf("community saw %s %q, want GET %q: the public prefix must be stripped", call.method, call.path, "/admin/servers")
	}
	if call.query != query {
		t.Errorf("community saw query %q, want %q: the list filters must be preserved", call.query, query)
	}
	if call.role != "staff" {
		t.Errorf("community %s = %q, want %q", auth.HeaderUserRole, call.role, "staff")
	}
	if call.userID != "staff-1" {
		t.Errorf("community %s = %q, want the verified caller %q", auth.HeaderUserID, call.userID, "staff-1")
	}
}

func TestAdminServerDeleteIsProxiedToCommunity(t *testing.T) {
	const serverID = "9f1c0b6e-2a4d-4c1e-9b7a-1d2e3f4a5b6c"
	gateway, _, community := shippedGateway(t)
	target := "/api/v1/admin/servers/" + serverID

	request := httptest.NewRequest(http.MethodDelete, target, nil)
	request.Header.Set("Authorization", "Bearer "+signedTokenWithClaims(
		t, "staff-1", jwt.MapClaims{"role": "staff"},
	))

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := community()
	if call.method != http.MethodDelete || call.path != "/admin/servers/"+serverID {
		t.Errorf("community saw %s %q, want DELETE %q: the public prefix must be stripped", call.method, call.path, "/admin/servers/"+serverID)
	}
	if call.role != "staff" {
		t.Errorf("community %s = %q, want %q", auth.HeaderUserRole, call.role, "staff")
	}
	if call.userID != "staff-1" {
		t.Errorf("community %s = %q, want the verified caller %q", auth.HeaderUserID, call.userID, "staff-1")
	}
}

func TestAdminServerRoutesRequireAToken(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
	}{
		{name: "list", method: http.MethodGet, target: "/api/v1/admin/servers"},
		{name: "delete", method: http.MethodDelete, target: "/api/v1/admin/servers/9f1c0b6e-2a4d-4c1e-9b7a-1d2e3f4a5b6c"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gateway, _, community := shippedGateway(t)
			recorder := httptest.NewRecorder()
			gateway.ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.target, nil))

			assertProblem(t, recorder.Result(), http.StatusUnauthorized)
			if call := community(); call.path != "" {
				t.Errorf("community received path %q without a token, want no call", call.path)
			}
		})
	}
}

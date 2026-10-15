package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/golang-jwt/jwt/v5"
)

const adminUsersQuery = "q=ana&status=active&limit=20&offset=0"

func TestAdminUsersRequiresAToken(t *testing.T) {
	gateway, identity, _ := shippedGateway(t)

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?"+adminUsersQuery, nil))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
	if call := identity(); call.path != "" {
		t.Errorf("identity was reached with path %q without a token, want no call", call.path)
	}
}

// The gateway only checks that the token is valid; identity answers 403 from
// X-User-Role (contract D4). What matters here is that the role and the whole
// filter query arrive intact and the public prefix is stripped.
func TestAdminUsersIsProxiedToIdentityWithRoleAndQuery(t *testing.T) {
	gateway, identity, _ := shippedGateway(t)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?"+adminUsersQuery, nil)
	request.Header.Set("Authorization", "Bearer "+signedTokenWithClaims(t, "staff-1", jwt.MapClaims{"role": "staff"}))

	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := identity()
	if call.method != http.MethodGet || call.path != "/admin/users" {
		t.Errorf("identity saw %s %q, want GET %q: the public prefix must be stripped", call.method, call.path, "/admin/users")
	}
	if call.query != adminUsersQuery {
		t.Errorf("identity saw query %q, want %q: the filters must not be altered", call.query, adminUsersQuery)
	}
	if call.role != "staff" {
		t.Errorf("identity saw %s %q, want %q: identity authorizes from it", auth.HeaderUserRole, call.role, "staff")
	}
	if call.userID != "staff-1" {
		t.Errorf("identity saw X-User-Id %q, want the verified caller %q", call.userID, "staff-1")
	}
}

package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	roleServerID = "7d2e9c41-6a3b-4f5e-8c1d-2b0a9e8f7c6d"
	roleID       = "1f4b8e2a-9c3d-4a7e-b6f5-0d2c1e3a4b5c"
)

// Deleting a role reaches community with the prefix stripped and the verified
// caller; community decides the 403, 404 and 409 and the gateway passes them on.
func TestDeleteRoleReachesCommunity(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/servers/" + roleServerID + "/roles/" + roleID

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodDelete, target))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := shipped.community()
	if want := "/servers/" + roleServerID + "/roles/" + roleID; call.path != want {
		t.Errorf("community saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, want)
	}
	if call.method != http.MethodDelete {
		t.Errorf("community saw method %q, want DELETE", call.method)
	}
	if call.userID != "caller-1" {
		t.Errorf("community saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
	}
}

func TestDeleteRoleRequiresAToken(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/servers/" + roleServerID + "/roles/" + roleID

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, target, nil))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
	if call := shipped.community(); call.path != "" {
		t.Errorf("community was reached with path %q without a token", call.path)
	}
}

// Adding DELETE must not take PATCH away from the same path.
func TestEditingRolePermissionsStillReachesCommunity(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/servers/" + roleServerID + "/roles/" + roleID

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorizedWithBody(t, http.MethodPatch, target, `{"permissions":[]}`))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if call := shipped.community(); call.method != http.MethodPatch {
		t.Errorf("community saw method %q, want PATCH", call.method)
	}
}

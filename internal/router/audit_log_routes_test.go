package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const auditServerID = "7d2f4b6a-8c1e-4a3d-9b5f-0e2c4a6d8f1b"

// The audit log reaches community with the prefix stripped, the query string
// and the verified caller: community decides who may see it.
func TestAuditLogRouteReachesCommunity(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/servers/" + auditServerID + "/audit-log?limit=20"

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, target))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	call := shipped.community()
	if want := "/servers/" + auditServerID + "/audit-log"; call.path != want {
		t.Errorf("community saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, want)
	}
	if call.method != http.MethodGet {
		t.Errorf("community saw method %q, want GET", call.method)
	}
	if call.userID != "caller-1" {
		t.Errorf("community saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
	}
}

func TestAuditLogRouteRequiresAToken(t *testing.T) {
	shipped := newShippedGateway(t)
	target := "/api/v1/servers/" + auditServerID + "/audit-log"

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))

	assertProblem(t, recorder.Result(), http.StatusUnauthorized)
	if call := shipped.community(); call.path != "" {
		t.Errorf("community was reached with path %q without a token", call.path)
	}
}

// The new path must not shadow the bans list or the reports, which sit next to
// it under the same {serverId}.
func TestAuditLogRouteDoesNotShadowItsNeighbours(t *testing.T) {
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/servers/" + auditServerID + "/bans/"},
		{http.MethodGet, "/servers/" + auditServerID + "/report-groups"},
		{http.MethodPost, "/servers/" + auditServerID + "/reports"},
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

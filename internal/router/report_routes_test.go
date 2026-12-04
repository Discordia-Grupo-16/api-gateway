package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const reportServerID = "9d2f4b6a-8c1e-4a3b-b5d7-2e4f6a8b0c1d"

// The five report routes that belong to community: each must reach it with
// the prefix stripped, the query kept and the verified caller.
func TestReportRoutesReachCommunity(t *testing.T) {
	base := "/servers/" + reportServerID
	cases := []struct {
		method string
		path   string
		query  string
	}{
		{http.MethodGet, base + "/reports/mine", "?targetType=user&targetId=" + muteUserID},
		{http.MethodPost, base + "/reports", ""},
		{http.MethodGet, base + "/report-groups", "?limit=20"},
		{http.MethodGet, base + "/report-summary", ""},
		{http.MethodPost, base + "/report-reviews", ""},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, authorizedWithBody(t, tc.method, "/api/v1"+tc.path+tc.query, `{}`))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}
			call := shipped.community()
			if call.path != tc.path {
				t.Errorf("community saw path %q, want %q: the /api/v1 prefix must be stripped", call.path, tc.path)
			}
			if call.method != tc.method {
				t.Errorf("community saw method %q, want %q", call.method, tc.method)
			}
			if call.userID != "caller-1" {
				t.Errorf("community saw X-User-Id %q, want the verified caller %q", call.userID, "caller-1")
			}
			if chat := shipped.chat(); chat.path != "" {
				t.Errorf("chat was reached with path %q", chat.path)
			}
		})
	}
}

// The copies of the reported messages are chat's: the route must not fall into
// a community one under the same {serverId}.
func TestReportSnapshotsRouteReachesChat(t *testing.T) {
	shipped := newShippedGateway(t)
	path := "/servers/" + reportServerID + "/report-snapshots"

	recorder := httptest.NewRecorder()
	shipped.gateway.ServeHTTP(recorder, authorized(t, http.MethodGet, "/api/v1"+path+"?messageIds="+muteChannelID))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if call := shipped.chat(); call.path != path || call.userID != "caller-1" {
		t.Errorf("chat saw path %q with X-User-Id %q, want %q and the verified caller", call.path, call.userID, path)
	}
	if call := shipped.community(); call.path != "" {
		t.Errorf("community was reached with path %q", call.path)
	}
}

func TestReportRoutesRequireAToken(t *testing.T) {
	base := "/api/v1/servers/" + reportServerID
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, base + "/reports/mine"},
		{http.MethodPost, base + "/reports"},
		{http.MethodGet, base + "/report-groups"},
		{http.MethodGet, base + "/report-summary"},
		{http.MethodPost, base + "/report-reviews"},
		{http.MethodGet, base + "/report-snapshots"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			shipped := newShippedGateway(t)

			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(recorder, httptest.NewRequest(route.method, route.path, nil))

			assertProblem(t, recorder.Result(), http.StatusUnauthorized)
			if call := shipped.community(); call.path != "" {
				t.Errorf("community was reached with path %q without a token", call.path)
			}
			if call := shipped.chat(); call.path != "" {
				t.Errorf("chat was reached with path %q without a token", call.path)
			}
		})
	}
}

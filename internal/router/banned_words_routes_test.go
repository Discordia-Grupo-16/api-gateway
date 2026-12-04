package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	bannedWordServerID = "5b8c2d1e-3f4a-4e6b-9a7c-8d0e1f2a3b4c"
	bannedWordID       = "e2d4f6a8-1c3b-4d5e-9f7a-0b2c4d6e8f1a"
)

func TestBannedWordRoutesReachCommunity(t *testing.T) {
	tests := []struct {
		name      string
		method    string
		target    string
		body      string
		wantPath  string
		wantQuery string
		wantBody  string
	}{
		{
			name:     "ban",
			method:   http.MethodPost,
			target:   "/api/v1/banned_words",
			body:     `{"server_id":"` + bannedWordServerID + `","word":"spam"}`,
			wantPath: "/banned_words",
			wantBody: `{"server_id":"` + bannedWordServerID + `","word":"spam"}`,
		},
		{
			name:      "list",
			method:    http.MethodGet,
			target:    "/api/v1/banned_words?server_id=" + bannedWordServerID + "&limit=10&offset=20",
			wantPath:  "/banned_words",
			wantQuery: "server_id=" + bannedWordServerID + "&limit=10&offset=20",
		},
		{
			name:      "unban",
			method:    http.MethodDelete,
			target:    "/api/v1/banned_words/" + bannedWordID + "?server_id=" + bannedWordServerID,
			wantPath:  "/banned_words/" + bannedWordID,
			wantQuery: "server_id=" + bannedWordServerID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shipped := newShippedGateway(t)
			recorder := httptest.NewRecorder()
			request := authorized(t, tt.method, tt.target)
			if tt.body != "" {
				request = authorizedWithBody(t, tt.method, tt.target, tt.body)
			}

			shipped.gateway.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}

			call := shipped.community()
			if call.path != tt.wantPath {
				t.Errorf("community saw path %q, want %q", call.path, tt.wantPath)
			}
			if call.method != tt.method {
				t.Errorf("community saw method %q, want %q", call.method, tt.method)
			}
			if call.query != tt.wantQuery {
				t.Errorf("community saw query %q, want %q", call.query, tt.wantQuery)
			}
			if call.body != tt.wantBody {
				t.Errorf("community saw body %q, want %q", call.body, tt.wantBody)
			}
			if call.userID != "caller-1" {
				t.Errorf("community saw X-User-Id %q, want verified caller %q", call.userID, "caller-1")
			}
		})
	}
}

func TestBannedWordRoutesRequireAToken(t *testing.T) {
	targets := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/banned_words"},
		{http.MethodGet, "/api/v1/banned_words?server_id=" + bannedWordServerID},
		{http.MethodDelete, "/api/v1/banned_words/" + bannedWordID + "?server_id=" + bannedWordServerID},
	}
	for _, tt := range targets {
		t.Run(tt.method, func(t *testing.T) {
			shipped := newShippedGateway(t)
			recorder := httptest.NewRecorder()
			shipped.gateway.ServeHTTP(
				recorder,
				httptest.NewRequest(tt.method, tt.path, nil),
			)

			assertProblem(t, recorder.Result(), http.StatusUnauthorized)
			if call := shipped.community(); call.path != "" {
				t.Errorf("community was reached with path %q without a token", call.path)
			}
		})
	}
}

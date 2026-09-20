package problem_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
)

// render runs write against a request and decodes the resulting document.
func render(t *testing.T, path string, write func(http.ResponseWriter, *http.Request)) (*httptest.ResponseRecorder, problem.Details) {
	t.Helper()

	request := httptest.NewRequest(http.MethodGet, path, nil)
	request = request.WithContext(observability.WithCorrelationID(request.Context(), "req-123"))

	recorder := httptest.NewRecorder()
	write(recorder, request)

	var details problem.Details
	if err := json.NewDecoder(recorder.Body).Decode(&details); err != nil {
		t.Fatalf("decoding the problem document: %v", err)
	}
	return recorder, details
}

func TestWriteProducesACompleteProblemDocument(t *testing.T) {
	recorder, details := render(t, "/api/v1/channels/12345/messages", func(w http.ResponseWriter, r *http.Request) {
		problem.Write(w, r, http.StatusNotFound, "Channel Not Found", "The channel with ID 12345 was not found.")
	})

	if got := recorder.Header().Get("Content-Type"); got != problem.ContentType {
		t.Errorf("content-type = %q, want %q", got, problem.ContentType)
	}
	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", recorder.Code)
	}

	want := problem.Details{
		Type:          problem.TypeBlank,
		Title:         "Channel Not Found",
		Status:        http.StatusNotFound,
		Detail:        "The channel with ID 12345 was not found.",
		Instance:      "/api/v1/channels/12345/messages",
		CorrelationID: "req-123",
	}
	if details != want {
		t.Errorf("document = %+v, want %+v", details, want)
	}
}

func TestHelpersUseTheirOwnStatusCodes(t *testing.T) {
	tests := []struct {
		name  string
		write func(http.ResponseWriter, *http.Request)
		want  int
	}{
		{"unauthorized", func(w http.ResponseWriter, r *http.Request) { problem.Unauthorized(w, r, "no token") }, http.StatusUnauthorized},
		{"not found", problem.NotFound, http.StatusNotFound},
		{"method not allowed", problem.MethodNotAllowed, http.StatusMethodNotAllowed},
		{"too many requests", func(w http.ResponseWriter, r *http.Request) { problem.TooManyRequests(w, r, "slow down") }, http.StatusTooManyRequests},
		{"service unavailable", func(w http.ResponseWriter, r *http.Request) { problem.ServiceUnavailable(w, r, "breaker open") }, http.StatusServiceUnavailable},
		{"bad gateway", func(w http.ResponseWriter, r *http.Request) { problem.BadGateway(w, r, "identity") }, http.StatusBadGateway},
		{"gateway timeout", func(w http.ResponseWriter, r *http.Request) { problem.GatewayTimeout(w, r, "identity") }, http.StatusGatewayTimeout},
		{"internal", problem.Internal, http.StatusInternalServerError},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder, details := render(t, "/api/v1/anything", test.write)

			if recorder.Code != test.want {
				t.Errorf("status = %d, want %d", recorder.Code, test.want)
			}
			if details.Status != test.want {
				t.Errorf("body status = %d, want %d", details.Status, test.want)
			}
			if details.Type != problem.TypeBlank {
				t.Errorf("type = %q, want %q", details.Type, problem.TypeBlank)
			}
			if details.Title == "" || details.Detail == "" {
				t.Errorf("document is missing a title or detail: %+v", details)
			}
		})
	}
}

func TestInternalDoesNotDiscloseTheCause(t *testing.T) {
	_, details := render(t, "/api/v1/anything", problem.Internal)

	// The cause belongs in the logs: an error body is an information leak and,
	// worse, a probing surface.
	if details.Detail == "" || len(details.Detail) > 200 {
		t.Errorf("detail = %q, want a short generic message", details.Detail)
	}
}

func TestCorrelationIDIsOmittedWhenAbsent(t *testing.T) {
	recorder := httptest.NewRecorder()
	problem.NotFound(recorder, httptest.NewRequest(http.MethodGet, "/nowhere", nil))

	if body := recorder.Body.String(); strings.Contains(body, "correlationId") {
		t.Errorf("body = %s, want the correlationId member omitted when there is none", body)
	}
}

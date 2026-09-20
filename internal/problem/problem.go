// Package problem renders error responses as RFC 7807 problem details.
//
// Every error the gateway produces goes through this package, so clients always
// receive the same shape and content type no matter which layer failed.
package problem

import (
	"encoding/json"
	"net/http"

	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
)

const (
	// ContentType is the media type mandated for problem details responses.
	ContentType = "application/problem+json"
	// TypeBlank is the only `type` value this project uses, as specified.
	TypeBlank = "about:blank"
)

// Details is the RFC 7807 payload. CorrelationID is an extension member that
// lets a client report an error the team can find in the gateway logs.
type Details struct {
	Type          string `json:"type"`
	Title         string `json:"title"`
	Status        int    `json:"status"`
	Detail        string `json:"detail"`
	Instance      string `json:"instance"`
	CorrelationID string `json:"correlationId,omitempty"`
}

// Write renders an RFC 7807 response for the given request.
//
// The `instance` member is the path that produced the error, and the response
// carries the correlation id when the request has one.
func Write(w http.ResponseWriter, r *http.Request, status int, title, detail string) {
	details := Details{
		Type:          TypeBlank,
		Title:         title,
		Status:        status,
		Detail:        detail,
		Instance:      r.URL.Path,
		CorrelationID: observability.CorrelationID(r.Context()),
	}

	w.Header().Set("Content-Type", ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)

	// The response is already committed, so a write failure can only be logged.
	if err := json.NewEncoder(w).Encode(details); err != nil {
		logger := observability.Logger(r.Context())
		logger.Error().Err(err).Msg("writing problem details response")
	}
}

// Unauthorized reports a missing, malformed or invalid access token.
func Unauthorized(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, http.StatusUnauthorized, "Unauthorized", detail)
}

// NotFound reports a path the gateway does not route.
func NotFound(w http.ResponseWriter, r *http.Request) {
	Write(w, r, http.StatusNotFound, "Not Found",
		"No route matches "+r.Method+" "+r.URL.Path+" on this gateway.")
}

// MethodNotAllowed reports a known path used with an unsupported verb.
func MethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	Write(w, r, http.StatusMethodNotAllowed, "Method Not Allowed",
		"The method "+r.Method+" is not allowed on "+r.URL.Path+".")
}

// TooManyRequests reports a caller that exceeded its allowance.
func TooManyRequests(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, http.StatusTooManyRequests, "Too Many Requests", detail)
}

// ServiceUnavailable reports that the gateway is refusing to call an upstream,
// either because it is not ready or because its circuit breaker is open.
func ServiceUnavailable(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, http.StatusServiceUnavailable, "Service Unavailable", detail)
}

// BadGateway reports an upstream service that could not be reached or answered
// with something the gateway cannot forward.
func BadGateway(w http.ResponseWriter, r *http.Request, service string) {
	Write(w, r, http.StatusBadGateway, "Bad Gateway",
		"The upstream service \""+service+"\" is unavailable. Please retry shortly.")
}

// GatewayTimeout reports an upstream service that did not answer in time.
func GatewayTimeout(w http.ResponseWriter, r *http.Request, service string) {
	Write(w, r, http.StatusGatewayTimeout, "Gateway Timeout",
		"The upstream service \""+service+"\" did not respond in time.")
}

// Internal reports an unexpected failure inside the gateway itself. The cause
// is deliberately not disclosed to the client; it is logged instead.
func Internal(w http.ResponseWriter, r *http.Request) {
	Write(w, r, http.StatusInternalServerError, "Internal Server Error",
		"The gateway failed to process the request. The incident has been logged.")
}

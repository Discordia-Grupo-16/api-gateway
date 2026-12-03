package middleware

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
)

// preflightMaxAge is how long a browser may cache a preflight result.
const preflightMaxAge = 10 * time.Minute

// allowedRequestHeaders are the headers a browser client may send. If-Match
// carries the version a conditional write was based on, like reordering the
// roles of a server.
var allowedRequestHeaders = strings.Join([]string{
	"Authorization",
	"Content-Type",
	"If-Match",
	observability.RequestIDHeader,
}, ", ")

// exposedResponseHeaders are the response headers the browser lets the
// client's JavaScript read. ETag is the version a later If-Match sends back.
var exposedResponseHeaders = strings.Join([]string{
	observability.RequestIDHeader,
	"ETag",
}, ", ")

// allowedMethods are the verbs the gateway forwards.
var allowedMethods = strings.Join([]string{
	http.MethodGet,
	http.MethodPost,
	http.MethodPut,
	http.MethodPatch,
	http.MethodDelete,
	http.MethodOptions,
}, ", ")

// CORS answers browser preflight requests and adds the response headers the
// web-app, the backoffice and the mobile web build need to call the gateway
// from another origin.
//
// Origins are an explicit allowlist: a request from an unlisted origin gets no
// CORS headers at all, and the browser blocks it. Passing "*" is supported but
// is meant for local development only.
func CORS(allowedOrigins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	wildcard := false
	for _, origin := range allowedOrigins {
		if origin == "*" {
			wildcard = true
		}
		allowed[origin] = struct{}{}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")

			// The response varies per origin even when it is rejected, so it
			// must never be cached under a single key.
			w.Header().Add("Vary", "Origin")

			if _, ok := allowed[origin]; origin != "" && (ok || wildcard) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Expose-Headers", exposedResponseHeaders)
			}

			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				w.Header().Add("Vary", "Access-Control-Request-Method")
				w.Header().Set("Access-Control-Allow-Methods", allowedMethods)
				w.Header().Set("Access-Control-Allow-Headers", allowedRequestHeaders)
				w.Header().Set("Access-Control-Max-Age", strconv.Itoa(int(preflightMaxAge.Seconds())))
				w.WriteHeader(http.StatusNoContent)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

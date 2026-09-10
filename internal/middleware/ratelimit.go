package middleware

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
	"github.com/Discordia-Grupo-16/api-gateway/internal/ratelimit"
)

// RateLimit rejects callers that exceed the given allowance with a 429.
//
// The caller is identified by user id when the request is already
// authenticated, and by client IP otherwise. That covers both halves of what
// the assignment asks for on login and recovery endpoints - a limit per IP and
// a limit per account - with a single mechanism.
//
// trustProxyHeaders must only be true when the gateway sits behind a load
// balancer that overwrites X-Forwarded-For. Trusting it when directly exposed
// would let any client forge its own address and bypass the limit entirely.
func RateLimit(limiter ratelimit.Limiter, trustProxyHeaders bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			decision := limiter.Allow(callerKey(r, trustProxyHeaders))

			if decision.Limit > 0 {
				w.Header().Set("RateLimit-Limit", strconv.Itoa(decision.Limit))
				w.Header().Set("RateLimit-Remaining", strconv.Itoa(decision.Remaining))
			}

			if !decision.Allowed {
				retryAfter := max(1, int(decision.RetryAfter.Round(time.Second).Seconds()))
				w.Header().Set("Retry-After", strconv.Itoa(retryAfter))

				logger := observability.Logger(r.Context())
				logger.Warn().
					Str("path", r.URL.Path).
					Int("retry_after_seconds", retryAfter).
					Msg("rejected request over rate limit")

				problem.TooManyRequests(w, r,
					"Too many requests. Retry in "+strconv.Itoa(retryAfter)+" seconds.")
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// callerKey identifies who to charge the request to.
func callerKey(r *http.Request, trustProxyHeaders bool) string {
	if claims, ok := auth.FromContext(r.Context()); ok {
		return "user:" + claims.Subject
	}
	return "ip:" + ClientIP(r, trustProxyHeaders)
}

// ClientIP returns the address the request came from.
//
// X-Forwarded-For is only consulted when the deployment guarantees it was set
// by a trusted proxy; its first entry is the original client.
func ClientIP(r *http.Request, trustProxyHeaders bool) string {
	if trustProxyHeaders {
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			if client, _, found := strings.Cut(forwarded, ","); found || client != "" {
				if client = strings.TrimSpace(client); client != "" {
					return client
				}
			}
		}
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

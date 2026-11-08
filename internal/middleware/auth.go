package middleware

import (
	"errors"
	"net/http"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
)

// TokenSource says where a route is allowed to carry its access token.
type TokenSource int

const (
	// TokenFromHeader only accepts an "Authorization: Bearer" header. This is
	// the default for every REST route.
	TokenFromHeader TokenSource = iota
	// TokenFromHeaderOrQuery additionally accepts ?access_token=, which is the
	// only option for WebSocket routes: the browser WebSocket API cannot set
	// request headers. The access log never records the query string, so the
	// token does not leak there.
	TokenFromHeaderOrQuery
)

// StripIdentityHeaders removes the identity headers from every incoming
// request, on public and protected routes alike.
//
// The gateway is the only component allowed to assert who the caller is. If a
// client could set X-User-Id itself and the gateway forwarded it, any user
// could impersonate any other, so these headers are dropped before routing and
// only ever re-added from a verified token.
func StripIdentityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(auth.HeaderUserID)
		r.Header.Del(auth.HeaderUserEmail)
		r.Header.Del(auth.HeaderUserRole)
		next.ServeHTTP(w, r)
	})
}

// Authenticate rejects any request that does not carry a token the verifier
// trusts, and puts the resulting identity in the request context.
//
// When checker is non-nil, verified tokens are also checked against the
// revocation blacklist. A Redis failure is treated as fail-open:
// the request proceeds and a warning is logged.
func Authenticate(verifier auth.Verifier, source TokenSource, checker auth.RevocationChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, err := extractToken(r, source)
			if err != nil {
				unauthorized(w, r, "invalid_request", err)
				return
			}

			claims, err := verifier.Verify(r.Context(), token)
			if err != nil {
				unauthorized(w, r, "invalid_token", err)
				return
			}

			if revoked(w, r, checker, claims.ID) {
				return
			}

			next.ServeHTTP(w, r.WithContext(auth.WithClaims(r.Context(), claims)))
		})
	}
}

// revoked answers 401 and reports true when the token's jti is blacklisted.
//
// A Redis failure is fail-open: the status is unknown, so the request goes on
// and the outage is logged. A blank jti is never checked.
func revoked(w http.ResponseWriter, r *http.Request, checker auth.RevocationChecker, jti string) bool {
	if checker == nil || jti == "" {
		return false
	}

	isRevoked, err := checker.IsRevoked(r.Context(), jti)
	if err != nil {
		logger := observability.Logger(r.Context())
		logger.Warn().Err(err).
			Str("jti", jti).
			Msg("revocation check failed, proceeding (fail open)")
		return false
	}
	if isRevoked {
		unauthorized(w, r, "invalid_token", errors.New("token has been revoked"))
	}
	return isRevoked
}

// extractToken reads the token from the sources the route allows.
func extractToken(r *http.Request, source TokenSource) (string, error) {
	token, err := auth.BearerToken(r)
	if err == nil {
		return token, nil
	}

	if source == TokenFromHeaderOrQuery && errors.Is(err, auth.ErrMissingToken) {
		if queryToken := r.URL.Query().Get(auth.QueryTokenParam); queryToken != "" {
			return queryToken, nil
		}
	}
	return "", err
}

// unauthorized logs why the request was refused and answers with RFC 7807.
//
// The client is told only that authentication failed: the underlying reason is
// kept in the logs so the response cannot be used to probe for valid tokens.
func unauthorized(w http.ResponseWriter, r *http.Request, code string, cause error) {
	logger := observability.Logger(r.Context())
	logger.Warn().Err(cause).Str("path", r.URL.Path).Msg("rejected unauthenticated request")

	w.Header().Set("WWW-Authenticate", `Bearer realm="discordia", error="`+code+`"`)
	problem.Unauthorized(w, r, "A valid access token is required to call this endpoint.")
}

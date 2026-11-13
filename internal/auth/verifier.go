package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
)

// QueryTokenParam is the query parameter the WebSocket used to carry the access
// token in. It no longer authenticates anything (SCRUM-150, ADR-0008): the
// handshake takes a one-use ticket. The proxy still strips it, so a client that
// has not been updated cannot leak a token into an upstream log.
const QueryTokenParam = "access_token"

// Errors returned by a Verifier. Callers match on these instead of inspecting
// the underlying JWT library, which keeps the middleware independent of it.
var (
	// ErrMissingToken means the request carried no usable Authorization header.
	ErrMissingToken = errors.New("missing bearer token")
	// ErrInvalidToken means the token was present but could not be trusted.
	ErrInvalidToken = errors.New("invalid token")
)

// Verifier turns a raw access token into a verified identity.
//
// It exists so the gateway never depends on how tokens are signed: swapping a
// shared secret for public keys is a change of implementation, not of callers.
type Verifier interface {
	// Verify returns the identity carried by token, or an error wrapping
	// ErrInvalidToken when the token cannot be trusted.
	Verify(ctx context.Context, token string) (*Claims, error)
}

// NewVerifier builds the Verifier described by the configuration.
//
// An unsupported algorithm is a startup error on purpose: a gateway that cannot
// verify tokens must refuse to start rather than serve traffic unprotected.
func NewVerifier(cfg config.JWT) (Verifier, error) {
	switch cfg.Algorithm {
	case config.AlgHS256:
		return newHMACVerifier(cfg)
	case config.AlgRS256:
		return newJWKSVerifier(cfg)
	default:
		return nil, fmt.Errorf("unsupported JWT_ALGORITHM %q", cfg.Algorithm)
	}
}

// BearerToken extracts the token from the Authorization header.
//
// The scheme is compared case insensitively as required by RFC 7235, and
// anything other than exactly two space separated fields is rejected.
func BearerToken(r *http.Request) (string, error) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return "", ErrMissingToken
	}

	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("%w: expected an \"Authorization: Bearer <token>\" header", ErrMissingToken)
	}

	if token = strings.TrimSpace(token); token == "" || strings.Contains(token, " ") {
		return "", fmt.Errorf("%w: the bearer token is empty or malformed", ErrMissingToken)
	}
	return token, nil
}

package auth

import (
	"context"
	"errors"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
)

// errJWKSNotImplemented is returned while asymmetric verification is pending.
var errJWKSNotImplemented = errors.New(
	"JWT_ALGORITHM=RS256 is not implemented yet: asymmetric verification is planned for CP2, " +
		"use HS256 with a shared secret in the meantime")

// jwksVerifier will verify RS256 tokens against the public keys published by
// `identity` at JWT_JWKS_URL.
//
// Why it exists as a stub: HS256 requires every service that mints or checks a
// token to hold the same secret, which does not scale past a single trusted
// issuer. Moving to RS256 lets `identity` keep the private key to itself and
// lets the gateway verify with a public one, enabling key rotation without a
// coordinated redeploy. The interface is in place so that migration is a change
// of implementation only.
//
// TODO(CP2): fetch the key set from JWT_JWKS_URL, cache it, honour `kid` and
// refresh on rotation.
type jwksVerifier struct {
	url string
}

// newJWKSVerifier deliberately fails: a gateway that cannot verify a token must
// refuse to start rather than serve protected routes unprotected.
func newJWKSVerifier(config.JWT) (Verifier, error) {
	return nil, errJWKSNotImplemented
}

// Verify satisfies Verifier so the migration only has to fill in this method.
func (v *jwksVerifier) Verify(context.Context, string) (*Claims, error) {
	return nil, errJWKSNotImplemented
}

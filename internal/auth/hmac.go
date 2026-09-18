package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

// hmacVerifier verifies HS256 tokens signed with a secret shared with the
// `identity` service. This is the CP1 setup: it is the simplest thing that
// works while both services are deployed by the same team.
type hmacVerifier struct {
	secret []byte
	parser *jwt.Parser
}

// newHMACVerifier builds a verifier for symmetrically signed tokens.
func newHMACVerifier(cfg config.JWT) (Verifier, error) {
	if cfg.Secret == "" {
		return nil, errors.New("JWT_SECRET must not be empty")
	}

	// Pinning the accepted algorithm is what makes signature stripping
	// ("alg": "none") and algorithm confusion attacks impossible: a token
	// signed with anything other than HS256 is rejected before verification.
	options := []jwt.ParserOption{
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(cfg.ClockSkew),
	}
	if cfg.Issuer != "" {
		options = append(options, jwt.WithIssuer(cfg.Issuer))
	}
	if cfg.Audience != "" {
		options = append(options, jwt.WithAudience(cfg.Audience))
	}

	return &hmacVerifier{secret: []byte(cfg.Secret), parser: jwt.NewParser(options...)}, nil
}

// Verify parses and validates token, returning the identity it carries.
func (v *hmacVerifier) Verify(_ context.Context, token string) (*Claims, error) {
	var parsed tokenClaims

	if _, err := v.parser.ParseWithClaims(token, &parsed, v.keyFunc); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidToken, err)
	}

	if parsed.Subject == "" {
		return nil, fmt.Errorf("%w: the token carries no \"sub\" claim", ErrInvalidToken)
	}
	// JwtClaims (ContratosOpenApi/identity.yaml) requires role: community and
	// chat authorize backoffice-only endpoints against X-User-Role, so a
	// token missing it must never reach them as if it were an ordinary user.
	if parsed.Role == "" {
		return nil, fmt.Errorf("%w: the token carries no \"role\" claim", ErrInvalidToken)
	}
	return parsed.toClaims(), nil
}

// keyFunc supplies the shared secret to the parser.
func (v *hmacVerifier) keyFunc(*jwt.Token) (any, error) {
	return v.secret, nil
}

// Package auth verifies the access tokens issued by the `identity` service and
// exposes the resulting identity to the rest of the gateway.
//
// The gateway is the only component that validates a token. Downstream services
// receive the already verified identity through the headers declared below and
// must not accept those headers from anywhere else.
package auth

import (
	"context"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Roles the platform recognizes. Matches JwtClaims.role in
// ContratosOpenApi/identity.yaml, which identity treats as a two-value enum,
// independent of the per-server roles of the Roles y Permisos epic.
const (
	RoleUser  = "user"
	RoleStaff = "staff"
)

// Headers used to forward the verified identity to upstream services.
//
// The gateway always overwrites them, so a client cannot forge an identity by
// sending them itself. Names and shape (singular role, no email) match
// JwtClaims and the X-User-Id/X-User-Role parameters declared by identity,
// community and chat in ContratosOpenApi/.
const (
	HeaderUserID   = "X-User-Id"
	HeaderUserRole = "X-User-Role"
)

// Claims is the verified identity extracted from an access token, matching
// JwtClaims in ContratosOpenApi/identity.yaml: sub, role, iat and exp are all
// required there, so a token missing any of them is rejected during
// verification rather than reaching here with a zero value.
type Claims struct {
	// ID is the unique token identifier (`jti` claim), used to check
	// whether the token has been revoked.
	ID string
	// Subject is the user id, taken from the `sub` claim.
	Subject string
	// Role is the platform-wide role (RoleUser or RoleStaff), taken from the
	// `role` claim. Independent of the per-server roles defined by the Roles
	// y Permisos epic.
	Role string
	// ExpiresAt is the token expiry, used for observability only: expiry is
	// already enforced during verification.
	ExpiresAt time.Time
}

// IsStaff reports whether the identity carries the platform-wide staff role.
func (c *Claims) IsStaff() bool {
	return c.Role == RoleStaff
}

// tokenClaims is the wire representation parsed out of the JWT payload.
type tokenClaims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

// toClaims converts the parsed payload into the gateway's identity type.
func (t tokenClaims) toClaims() *Claims {
	claims := &Claims{
		ID:      t.RegisteredClaims.ID,
		Subject: t.Subject,
		Role:    t.Role,
	}
	if t.ExpiresAt != nil {
		claims.ExpiresAt = t.ExpiresAt.Time
	}
	return claims
}

// contextKey is unexported so no other package can collide with our keys.
type contextKey int

const (
	claimsKey contextKey = iota
	recorderKey
)

// Recorder lets an outer middleware read an identity that an inner one resolves
// later.
//
// Authentication runs inside the access log middleware and publishes the
// identity on a derived context, which the outer middleware never sees. The
// recorder is the shared cell both ends can reach, so a request can still be
// logged with the user it belonged to.
type Recorder struct {
	mu     sync.Mutex
	claims *Claims
}

// NewRecorder returns an empty recorder.
func NewRecorder() *Recorder { return &Recorder{} }

// Claims returns the identity recorded so far, if any.
func (r *Recorder) Claims() *Claims {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.claims
}

// record stores the identity for the outer middleware to read.
func (r *Recorder) record(claims *Claims) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claims = claims
}

// WithRecorder returns a copy of ctx carrying recorder.
func WithRecorder(ctx context.Context, recorder *Recorder) context.Context {
	return context.WithValue(ctx, recorderKey, recorder)
}

// RecorderFrom returns the recorder stored in ctx, or nil.
func RecorderFrom(ctx context.Context) *Recorder {
	recorder, _ := ctx.Value(recorderKey).(*Recorder)
	return recorder
}

// WithClaims returns a copy of ctx carrying the verified identity, and reports
// it to the recorder installed by any outer middleware.
func WithClaims(ctx context.Context, claims *Claims) context.Context {
	if recorder := RecorderFrom(ctx); recorder != nil {
		recorder.record(claims)
	}
	return context.WithValue(ctx, claimsKey, claims)
}

// FromContext returns the verified identity stored in ctx. The boolean is false
// on public routes, where no token was required.
func FromContext(ctx context.Context) (*Claims, bool) {
	claims, ok := ctx.Value(claimsKey).(*Claims)
	return claims, ok && claims != nil
}

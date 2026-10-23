package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

const secret = "a-test-secret-that-is-long-enough"

// verifier builds an HS256 verifier with the given issuer and audience checks.
func verifier(t *testing.T, issuer, audience string) auth.Verifier {
	t.Helper()

	built, err := auth.NewVerifier(config.JWT{
		Algorithm: config.AlgHS256,
		Secret:    secret,
		Issuer:    issuer,
		Audience:  audience,
		ClockSkew: time.Second,
	})
	if err != nil {
		t.Fatalf("NewVerifier() = %v, want no error", err)
	}
	return built
}

// sign builds a token with the given claims and signing method.
func sign(t *testing.T, method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
	t.Helper()

	signed, err := jwt.NewWithClaims(method, claims).SignedString(key)
	if err != nil {
		t.Fatalf("signing the token: %v", err)
	}
	return signed
}

// validClaims returns a claim set that passes every check.
func validClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"sub":   "user-1",
		"email": "user@discordia.test",
		"roles": []string{"member", "moderator"},
		"exp":   jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}
}

func TestVerifyAcceptsAValidToken(t *testing.T) {
	token := sign(t, jwt.SigningMethodHS256, []byte(secret), validClaims())

	claims, err := verifier(t, "", "").Verify(context.Background(), token)
	if err != nil {
		t.Fatalf("Verify() = %v, want no error", err)
	}

	if claims.Subject != "user-1" {
		t.Errorf("Subject = %q, want %q", claims.Subject, "user-1")
	}
	if claims.Email != "user@discordia.test" {
		t.Errorf("Email = %q, want the email claim", claims.Email)
	}
	if !claims.HasRole("moderator") {
		t.Errorf("Roles = %#v, want the roles claim carried through", claims.Roles)
	}
	if claims.ExpiresAt.IsZero() {
		t.Error("ExpiresAt is zero, want the expiry of the token")
	}
}

func TestVerifyMergesSingularAndPluralRoleClaims(t *testing.T) {
	claims := validClaims()
	claims["role"] = "staff"

	verified, err := verifier(t, "", "").Verify(context.Background(), sign(t, jwt.SigningMethodHS256, []byte(secret), claims))
	if err != nil {
		t.Fatalf("Verify() = %v, want no error", err)
	}

	if !verified.HasRole("staff") || !verified.HasRole("member") {
		t.Errorf("Roles = %#v, want both the singular and the plural claim", verified.Roles)
	}
}

func TestVerifyKeepsSingularRoleClaim(t *testing.T) {
	claims := validClaims()
	claims["role"] = "staff"

	verified, err := verifier(t, "", "").Verify(context.Background(), sign(t, jwt.SigningMethodHS256, []byte(secret), claims))
	if err != nil {
		t.Fatalf("Verify() = %v, want no error", err)
	}

	if verified.Role != "staff" {
		t.Errorf("Role = %q, want the singular role claim %q", verified.Role, "staff")
	}
}

func TestVerifyRejectsUntrustworthyTokens(t *testing.T) {
	expired := validClaims()
	expired["exp"] = jwt.NewNumericDate(time.Now().Add(-time.Hour))

	noExpiry := validClaims()
	delete(noExpiry, "exp")

	noSubject := validClaims()
	delete(noSubject, "sub")

	tests := []struct {
		name  string
		token string
	}{
		{"expired", sign(t, jwt.SigningMethodHS256, []byte(secret), expired)},
		{"signed with another secret", sign(t, jwt.SigningMethodHS256, []byte("another-secret-entirely"), validClaims())},
		{"no expiry", sign(t, jwt.SigningMethodHS256, []byte(secret), noExpiry)},
		{"no subject", sign(t, jwt.SigningMethodHS256, []byte(secret), noSubject)},
		{"unsigned", sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, validClaims())},
		{"not a token at all", "clearly-not-a-jwt"},
		{"empty", ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := verifier(t, "", "").Verify(context.Background(), test.token); err == nil {
				t.Fatal("Verify() = nil, want the token to be rejected")
			}
		})
	}
}

func TestVerifyChecksIssuerAndAudience(t *testing.T) {
	claims := validClaims()
	claims["iss"] = "somebody-else"
	claims["aud"] = "another-api"

	if _, err := verifier(t, "discordia-identity", "").Verify(context.Background(),
		sign(t, jwt.SigningMethodHS256, []byte(secret), claims)); err == nil {
		t.Error("Verify() accepted a token from an unexpected issuer")
	}

	if _, err := verifier(t, "", "discordia-api").Verify(context.Background(),
		sign(t, jwt.SigningMethodHS256, []byte(secret), claims)); err == nil {
		t.Error("Verify() accepted a token for an unexpected audience")
	}
}

func TestNewVerifierRefusesUnusableConfigurations(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.JWT
	}{
		{"unsupported algorithm", config.JWT{Algorithm: "HS512", Secret: secret}},
		{"HS256 without a secret", config.JWT{Algorithm: config.AlgHS256}},
		{"RS256, not implemented yet", config.JWT{Algorithm: config.AlgRS256, JWKSURL: "http://identity/jwks"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := auth.NewVerifier(test.cfg); err == nil {
				t.Fatal("NewVerifier() = nil, want a startup failure rather than an unprotected gateway")
			}
		})
	}
}

func TestBearerToken(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   string
		ok     bool
	}{
		{"well formed", "Bearer abc.def.ghi", "abc.def.ghi", true},
		{"scheme is case insensitive", "bearer abc.def.ghi", "abc.def.ghi", true},
		{"absent", "", "", false},
		{"wrong scheme", "Basic dXNlcjpwYXNz", "", false},
		{"no token", "Bearer", "", false},
		{"empty token", "Bearer   ", "", false},
		{"too many fields", "Bearer abc def", "", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if test.header != "" {
				request.Header.Set("Authorization", test.header)
			}

			got, err := auth.BearerToken(request)
			if test.ok != (err == nil) {
				t.Fatalf("BearerToken() error = %v, want ok=%v", err, test.ok)
			}
			if got != test.want {
				t.Errorf("BearerToken() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestClaimsTravelThroughTheContext(t *testing.T) {
	if _, ok := auth.FromContext(context.Background()); ok {
		t.Error("FromContext() reported an identity on a bare context")
	}

	recorder := auth.NewRecorder()
	ctx := auth.WithRecorder(context.Background(), recorder)
	ctx = auth.WithClaims(ctx, &auth.Claims{Subject: "user-1"})

	claims, ok := auth.FromContext(ctx)
	if !ok || claims.Subject != "user-1" {
		t.Fatalf("FromContext() = %+v, %v; want the stored identity", claims, ok)
	}

	// The recorder is how an outer middleware, on a context that predates
	// authentication, still learns who the request belonged to.
	if recorded := recorder.Claims(); recorded == nil || recorded.Subject != "user-1" {
		t.Errorf("Recorder.Claims() = %+v, want the identity resolved further in", recorded)
	}
}

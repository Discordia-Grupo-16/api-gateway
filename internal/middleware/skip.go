package middleware

import (
	"net/http"
	"slices"
)

// Skip returns a middleware that bypasses inner for the listed exact paths.
//
// It exists so middlewares can be registered on the root router - where they
// run before routing, which is what CORS preflight and rate limiting need -
// while still leaving the monitoring endpoints untouched.
func Skip(inner func(http.Handler) http.Handler, paths ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := inner(next)

		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if slices.Contains(paths, r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			wrapped.ServeHTTP(w, r)
		})
	}
}

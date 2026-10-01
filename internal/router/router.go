// Package router assembles the gateway: it turns the declarative route table
// into an HTTP handler with the right middleware chain on every route.
package router

import (
	"fmt"
	"net/http"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/health"
	"github.com/Discordia-Grupo-16/api-gateway/internal/middleware"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
	"github.com/Discordia-Grupo-16/api-gateway/internal/proxy"
	"github.com/Discordia-Grupo-16/api-gateway/internal/ratelimit"
	"github.com/Discordia-Grupo-16/api-gateway/internal/resilience"
	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
)

// The monitoring endpoints, exempted from throttling and access logging.
const (
	pathLive  = "/livez"
	pathReady = "/readyz"
)

// monitoringPaths is the exemption list passed to middleware.Skip.
var monitoringPaths = []string{pathLive, pathReady}

// Dependencies are the collaborators the gateway is built from. Passing them in
// rather than constructing them here is what makes the router testable against
// fake upstreams.
type Dependencies struct {
	Config   config.Config
	Routes   config.RouteTable
	Verifier auth.Verifier
	// Checker is the token revocation blacklist (ADR-0010). A nil checker
	// skips the lookup, which is what keeps the tests free of a live Redis.
	Checker auth.RevocationChecker
	Logger  zerolog.Logger
}

// Gateway is the assembled HTTP handler plus the resources it owns.
type Gateway struct {
	handler  http.Handler
	limiters []ratelimit.Limiter
	breakers map[string]*resilience.Breaker
}

// ServeHTTP dispatches a request through the gateway.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.handler.ServeHTTP(w, r)
}

// Close releases the resources held by the rate limiters.
func (g *Gateway) Close() error {
	for _, limiter := range g.limiters {
		_ = limiter.Close()
	}
	return nil
}

// upstreams reports the circuit breaker state of every upstream service, so
// /readyz can show which one is degraded without failing the gateway itself.
func (g *Gateway) upstreams() map[string]string {
	states := make(map[string]string, len(g.breakers))
	for service, breaker := range g.breakers {
		states[service] = breaker.State().String()
	}
	return states
}

// New builds the gateway handler from the route table.
func New(deps Dependencies) (*Gateway, error) {
	if deps.Verifier == nil {
		return nil, fmt.Errorf("router: a JWT verifier is required")
	}
	gateway := &Gateway{breakers: make(map[string]*resilience.Breaker, len(deps.Routes.Services))}
	breaker := resilience.Options{
		FailureThreshold: deps.Config.CircuitBreaker.FailureThreshold,
		Cooldown:         deps.Config.CircuitBreaker.Cooldown,
		MaxProbes:        deps.Config.CircuitBreaker.MaxProbes,
	}
	for service := range deps.Routes.Services {
		gateway.breakers[service] = resilience.NewBreaker(breaker)
	}

	root := chi.NewRouter()
	root.NotFound(problem.NotFound)
	root.MethodNotAllowed(problem.MethodNotAllowed)

	// Every middleware is registered on the root router so it runs *before*
	// routing. That is what lets CORS answer a preflight on a path that has no
	// OPTIONS handler, and lets the rate limiter throttle a flood of requests
	// for paths that do not exist.
	//
	// The monitoring endpoints are exempted where it matters: a probe must
	// never be throttled, and one every few seconds would drown the access log.
	root.Use(middleware.CorrelationID)
	root.Use(middleware.InjectLogger(deps.Logger))
	root.Use(middleware.Recover)
	root.Use(middleware.Skip(middleware.AccessLog, monitoringPaths...))
	// A client must never be able to assert an identity by setting the headers
	// the gateway forwards, so they are dropped before anything else looks at
	// the request.
	root.Use(middleware.StripIdentityHeaders)
	root.Use(middleware.CORS(deps.Config.CORS.AllowedOrigins))

	if limiter := gateway.globalLimiter(deps.Config.RateLimit); limiter != nil {
		throttle := middleware.RateLimit(limiter, deps.Config.TrustProxyHeaders)
		root.Use(middleware.Skip(throttle, monitoringPaths...))
	}

	root.Get(pathLive, health.Live)
	// The gateway has no dependency that gates readiness: it holds no database
	// and no broker connection, and the route table is already loaded by the
	// time this handler is reachable. Redis is not one either, deliberately:
	// the revocation lookup fails open (ADR-0010), so an unreachable blacklist
	// degrades one check rather than stopping the gateway from serving.
	// Upstream health is reported, never gating: a dead `community` must not
	// pull the gateway out of rotation while it can still route and
	// authenticate everything else.
	root.Get(pathReady, health.Ready(nil, gateway.upstreams))

	if err := gateway.mount(root, deps); err != nil {
		return nil, err
	}

	gateway.handler = root
	return gateway, nil
}

// globalLimiter builds the coarse allowance applied to every API request, or
// nil when rate limiting is disabled.
func (g *Gateway) globalLimiter(cfg config.RateLimit) ratelimit.Limiter {
	if !cfg.Enabled {
		return nil
	}

	limiter := ratelimit.NewMemory(ratelimit.Rule{
		Requests: cfg.Requests,
		Window:   cfg.Window,
		Burst:    cfg.Burst,
	})
	g.limiters = append(g.limiters, limiter)
	return limiter
}

// mount registers every declared route with its own middleware chain.
func (g *Gateway) mount(api chi.Router, deps Dependencies) error {
	options := proxy.Options{
		Timeout:     deps.Config.UpstreamTimeout,
		MaxAttempts: 3,
	}

	for _, route := range deps.Routes.Routes {
		service, known := deps.Routes.Services[route.Service]
		if !known || service.Target == nil {
			return fmt.Errorf("router: route %s points at unresolved service %q", route.Path, route.Service)
		}

		options.Breaker = g.breakers[route.Service]
		options.Timeout = deps.Config.UpstreamTimeout
		if override := route.TimeoutDuration(); override > 0 {
			options.Timeout = override
		}

		handler := proxy.New(route, service.Target, options)
		chain := api.With(g.routeMiddleware(route, deps)...)

		for _, method := range route.NormalizedMethods() {
			chain.Method(method, route.Path, handler)
		}

		deps.Logger.Debug().
			Str("path", route.Path).
			Strs("methods", route.NormalizedMethods()).
			Str("service", route.Service).
			Str("auth", route.Auth).
			Dur("timeout", options.Timeout).
			Bool("websocket", route.WebSocket).
			Msg("route mounted")
	}
	return nil
}

// routeMiddleware builds the per-route chain.
//
// Authentication comes before the route's rate limiter on purpose: once the
// caller is known, the limit is charged per user instead of per IP, so many
// users behind one NAT do not exhaust each other's allowance.
func (g *Gateway) routeMiddleware(route config.Route, deps Dependencies) []func(http.Handler) http.Handler {
	var chain []func(http.Handler) http.Handler

	if route.RequiresAuth() {
		source := middleware.TokenFromHeader
		if route.WebSocket {
			source = middleware.TokenFromHeaderOrQuery
		}
		chain = append(chain, middleware.Authenticate(deps.Verifier, source, deps.Checker))
	}

	if rule := route.RateLimit; rule != nil {
		limiter := ratelimit.NewMemory(ratelimit.Rule{
			Requests: rule.Requests,
			Window:   rule.WindowDuration(),
			Burst:    rule.Burst,
		})
		g.limiters = append(g.limiters, limiter)
		chain = append(chain, middleware.RateLimit(limiter, deps.Config.TrustProxyHeaders))
	}

	return chain
}

// Package proxy forwards a matched request to its upstream service.
//
// It is where the gateway's routing responsibility lives: rewriting the path,
// asserting the caller's identity and applying resilience patterns.
package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
	"github.com/Discordia-Grupo-16/api-gateway/internal/resilience"
)

// Options configures a Handler.
type Options struct {
	// Timeout bounds a single upstream call. It is not applied to WebSocket
	// routes, whose connections are long lived by design.
	Timeout time.Duration
	// MaxAttempts is the number of attempts for safe methods, retries included.
	MaxAttempts int
	// Breaker guards the upstream service. It is shared by every route
	// pointing at the same service: a service is up or down as a whole, not
	// one endpoint at a time.
	Breaker *resilience.Breaker
}

// Handler forwards every request matching one route to its upstream service.
type Handler struct {
	route   config.Route
	target  *url.URL
	reverse *httputil.ReverseProxy
	breaker *resilience.Breaker
	timeout time.Duration
}

// New builds the handler for a single route.
func New(route config.Route, target *url.URL, opts Options) *Handler {
	if opts.Breaker == nil {
		opts.Breaker = resilience.NewBreaker(resilience.Options{})
	}

	handler := &Handler{
		route:   route,
		target:  target,
		breaker: opts.Breaker,
		timeout: opts.Timeout,
	}

	handler.reverse = &httputil.ReverseProxy{
		Rewrite:        handler.rewrite,
		ModifyResponse: handler.recordResponse,
		ErrorHandler:   handler.handleError,
		Transport: &resilience.RetryTransport{
			Base:        newTransport(),
			MaxAttempts: opts.MaxAttempts,
			BaseDelay:   50 * time.Millisecond,
		},
	}

	// Streaming responses and upgraded connections must not be buffered.
	if route.WebSocket {
		handler.reverse.FlushInterval = -1
	}
	return handler
}

// Breaker exposes the circuit breaker so readiness can report on it.
func (h *Handler) Breaker() *resilience.Breaker { return h.breaker }

// ServeHTTP forwards the request, unless the upstream's breaker is open.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.breaker.Allow() {
		logger := observability.Logger(r.Context())
		logger.Warn().
			Str("service", h.route.Service).
			Str("path", r.URL.Path).
			Msg("short circuited request: upstream breaker is open")

		problem.ServiceUnavailable(w, r,
			"The upstream service \""+h.route.Service+"\" is not responding and calls to it are "+
				"paused. Please retry shortly.")
		return
	}

	// A WebSocket connection is long lived on purpose, so the per-request
	// timeout would close every chat session as soon as it expired.
	if h.timeout > 0 && !h.route.WebSocket {
		ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
		defer cancel()
		r = r.WithContext(ctx)
	}

	h.reverse.ServeHTTP(w, r)
}

// rewrite turns the public request into the upstream one.
func (h *Handler) rewrite(request *httputil.ProxyRequest) {
	outbound := request.Out

	// The public prefix is a gateway concern: upstreams are addressed by their
	// own paths and stay unaware that a gateway sits in front of them.
	if prefix := h.route.StripPrefix; prefix != "" {
		outbound.URL.Path = trimPrefixPath(outbound.URL.Path, prefix)
		if outbound.URL.RawPath != "" {
			outbound.URL.RawPath = trimPrefixPath(outbound.URL.RawPath, prefix)
		}
	}

	// The WebSocket token travelled in the query string because the browser
	// cannot set headers there. It is removed before forwarding so it never
	// reaches an upstream access log.
	// The one-use ticket gets the same treatment: it is spent by now, but there
	// is no reason for it to show up in an upstream log either.
	if query := outbound.URL.Query(); query.Has(auth.QueryTokenParam) || query.Has(auth.QueryTicketParam) {
		query.Del(auth.QueryTokenParam)
		query.Del(auth.QueryTicketParam)
		outbound.URL.RawQuery = query.Encode()
	}

	request.SetURL(h.target)
	request.SetXForwarded()

	// The identity is asserted by the gateway alone. The inbound copies of
	// these headers were already dropped by the middleware.
	if claims, ok := auth.FromContext(request.In.Context()); ok {
		outbound.Header.Set(auth.HeaderUserID, claims.Subject)
		if claims.Email != "" {
			outbound.Header.Set(auth.HeaderUserEmail, claims.Email)
		}
		if claims.Role != "" {
			outbound.Header.Set(auth.HeaderUserRole, claims.Role)
		}
	}

	// `community` and `chat` read X-Correlation-Id, not X-Request-ID
	// (SCRUM-141). Same value under the name they expect, so one id ties the
	// gateway's log line to the services' and to the events they publish. A
	// copy sent by the client is dropped first: only the gateway assigns it.
	outbound.Header.Del(observability.CorrelationIDHeader)
	if id := observability.RequestID(request.In.Context()); id != "" {
		outbound.Header.Set(observability.CorrelationIDHeader, id)
	}
}

// recordResponse feeds the breaker with the outcome of the upstream call.
func (h *Handler) recordResponse(response *http.Response) error {
	// A 5xx is the upstream failing to serve; anything else means it is alive,
	// even when it rejects the request.
	if response.StatusCode >= http.StatusInternalServerError {
		h.breaker.Failure()
	} else {
		h.breaker.Success()
	}

	return nil
}

// handleError maps an upstream failure onto an RFC 7807 response.
func (h *Handler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	logger := observability.Logger(r.Context())

	switch {
	case errors.Is(err, context.Canceled):
		// The client hung up. Nothing to answer, and not the upstream's fault.
		logger.Debug().Str("service", h.route.Service).Msg("client cancelled the request")

	case errors.Is(err, context.DeadlineExceeded):
		h.breaker.Failure()
		logger.Error().Err(err).Str("service", h.route.Service).Msg("upstream timed out")
		problem.GatewayTimeout(w, r, h.route.Service)

	default:
		h.breaker.Failure()
		logger.Error().Err(err).Str("service", h.route.Service).Msg("upstream call failed")
		problem.BadGateway(w, r, h.route.Service)
	}
}

// trimPrefixPath removes prefix from path, keeping the result a valid path.
func trimPrefixPath(path, prefix string) string {
	trimmed := strings.TrimPrefix(path, prefix)
	if trimmed == "" || trimmed[0] != '/' {
		return "/" + trimmed
	}
	return trimmed
}

// newTransport returns the HTTP transport used to reach upstream services,
// tuned for many short lived calls to a small set of hosts.
func newTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.MaxIdleConnsPerHost = 64
	transport.IdleConnTimeout = 90 * time.Second
	transport.ResponseHeaderTimeout = 0 // governed by the per-request context
	return transport
}

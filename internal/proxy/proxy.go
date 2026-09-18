// Package proxy forwards a matched request to its upstream service.
//
// It is where the gateway's routing responsibility lives: rewriting the path,
// asserting the caller's identity, applying resilience patterns and reporting
// the call on the bus.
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
	"github.com/Discordia-Grupo-16/api-gateway/internal/bus"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
	"github.com/Discordia-Grupo-16/api-gateway/internal/resilience"
	"github.com/Discordia-Grupo-16/pubsub"
	"github.com/google/uuid"
)

// publishTimeout bounds the asynchronous publish of a route event.
const publishTimeout = 5 * time.Second

// Options configures a Handler.
type Options struct {
	// Timeout bounds a single upstream call. It is not applied to WebSocket
	// routes, whose connections are long lived by design.
	Timeout time.Duration
	// MaxAttempts is the number of attempts for safe methods, retries included.
	MaxAttempts int
	// Publisher receives the events declared by the route.
	Publisher bus.Publisher
	// Breaker guards the upstream service. It is shared by every route
	// pointing at the same service: a service is up or down as a whole, not
	// one endpoint at a time.
	Breaker *resilience.Breaker
}

// Handler forwards every request matching one route to its upstream service.
type Handler struct {
	route     config.Route
	target    *url.URL
	reverse   *httputil.ReverseProxy
	breaker   *resilience.Breaker
	publisher bus.Publisher
	timeout   time.Duration
}

// New builds the handler for a single route.
func New(route config.Route, target *url.URL, opts Options) *Handler {
	if opts.Publisher == nil {
		opts.Publisher = bus.NoopPublisher{}
	}
	if opts.Breaker == nil {
		opts.Breaker = resilience.NewBreaker(resilience.Options{})
	}

	handler := &Handler{
		route:     route,
		target:    target,
		breaker:   opts.Breaker,
		publisher: opts.Publisher,
		timeout:   opts.Timeout,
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
	if query := outbound.URL.Query(); query.Has(auth.QueryTokenParam) {
		query.Del(auth.QueryTokenParam)
		outbound.URL.RawQuery = query.Encode()
	}

	request.SetURL(h.target)
	request.SetXForwarded()

	// The identity is asserted by the gateway alone. The inbound copies of
	// these headers were already dropped by the middleware. Both are required
	// by identity/community/chat's XUserId/XUserRole parameters, and the
	// verifier already rejected any token missing sub or role, so they are
	// always set together on an authenticated request.
	if claims, ok := auth.FromContext(request.In.Context()); ok {
		outbound.Header.Set(auth.HeaderUserID, claims.Subject)
		outbound.Header.Set(auth.HeaderUserRole, claims.Role)
	}
}

// recordResponse feeds the breaker and publishes the route's event.
func (h *Handler) recordResponse(response *http.Response) error {
	// A 5xx is the upstream failing to serve; anything else means it is alive,
	// even when it rejects the request.
	if response.StatusCode >= http.StatusInternalServerError {
		h.breaker.Failure()
	} else {
		h.breaker.Success()
	}

	if h.route.Publish != "" && response.Request != nil {
		h.publish(response.Request.Context(), response.Request.Method, response.StatusCode)
	}
	return nil
}

// publish emits the route's event without blocking or failing the request.
//
// An event is an audit trail, not part of the user's operation: losing one
// must never stop somebody from logging in.
func (h *Handler) publish(ctx context.Context, method string, status int) {
	logger := observability.Logger(ctx)

	data := map[string]any{
		"method":  method,
		"path":    h.route.Path,
		"service": h.route.Service,
		"status":  status,
	}
	if claims, ok := auth.FromContext(ctx); ok {
		data["userId"] = claims.Subject
	}

	opts := []pubsub.EnvelopeOption{}
	// The bus envelope requires correlationId to be a UUID (INF-02); the
	// gateway's own request id only has to be a printable token, so a
	// client-supplied non-UUID X-Request-ID is left out here rather than
	// rejected by NewEnvelope below - the request still succeeds, only the
	// cross-service trace link for this one event is lost.
	if requestID := observability.RequestID(ctx); isUUID(requestID) {
		opts = append(opts, pubsub.WithCorrelationID(requestID))
	}

	event, err := pubsub.NewEnvelope(h.route.Publish, bus.Producer, data, opts...)
	if err != nil {
		logger.Error().Err(err).Str("event_type", h.route.Publish).Msg("building route event")
		return
	}

	// The request context is cancelled as soon as the response is written, so
	// publishing continues on a detached one with its own deadline.
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)

	go func() {
		defer cancel()
		if err := h.publisher.Publish(detached, event); err != nil {
			logger.Error().Err(err).Str("event_type", event.EventType).Msg("publishing route event")
		}
	}()
}

// isUUID reports whether id parses as a UUID, which INF-02 requires of a
// bus envelope's correlationId.
func isUUID(id string) bool {
	_, err := uuid.Parse(id)
	return err == nil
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

// Package middleware holds the HTTP middlewares applied to every request that
// reaches the gateway.
package middleware

import (
	"bufio"
	"net"
	"net/http"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/problem"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// CorrelationID gives every request the correlation id ADR-0009 requires: a
// UUID the gateway generates, propagated to the upstream service and echoed
// back to the client. Services copy it into the `correlationId` of every event
// that derives from the request.
//
// An incoming header is only reused when it already is a well formed UUID.
// That keeps a trace started elsewhere intact while guaranteeing the shape the
// event envelope demands - and it is also what stops a client from forging log
// entries, since a UUID cannot carry a newline.
func CorrelationID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := canonicalUUID(r.Header.Get(observability.CorrelationIDHeader))
		if id == "" {
			id = uuid.NewString()
		}

		r.Header.Set(observability.CorrelationIDHeader, id)
		w.Header().Set(observability.CorrelationIDHeader, id)

		next.ServeHTTP(w, r.WithContext(observability.WithCorrelationID(r.Context(), id)))
	})
}

// canonicalUUID returns id in canonical form, or "" when it is not a UUID.
//
// Emitting the canonical form rather than the raw header is also what keeps a
// client from forging log entries through it.
func canonicalUUID(id string) string {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return ""
	}
	return parsed.String()
}

// InjectLogger attaches a request scoped logger, tagged with the correlation
// id, to the context so every layer logs under the same identifier.
func InjectLogger(logger zerolog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			scoped := logger.With().Str("correlation_id", observability.CorrelationID(ctx)).Logger()
			next.ServeHTTP(w, r.WithContext(observability.WithLogger(ctx, scoped)))
		})
	}
}

// AccessLog writes one structured line per request once it completes.
//
// It is applied to the proxied API only, not to the monitoring endpoints: a
// liveness probe every few seconds would bury the lines that matter.
func AccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scoped := observability.Logger(r.Context())
		recorder := newRecorder(w)
		identity := auth.NewRecorder()
		started := time.Now()

		r = r.WithContext(auth.WithRecorder(r.Context(), identity))

		defer func() {
			event := scoped.Info()
			switch {
			case recorder.status >= http.StatusInternalServerError:
				event = scoped.Error()
			case recorder.status >= http.StatusBadRequest:
				event = scoped.Warn()
			}
			// Authentication runs further in and on a derived context, so the
			// identity comes back through the recorder rather than the request.
			if claims := identity.Claims(); claims != nil {
				event = event.Str("user_id", claims.Subject)
			}

			event.
				Str("method", r.Method).
				Str("path", r.URL.Path).
				Int("status", recorder.status).
				Int64("bytes", recorder.bytes).
				Dur("duration", time.Since(started)).
				Msg("request completed")
		}()

		next.ServeHTTP(recorder, r)
	})
}

// Recover turns a panic into a logged RFC 7807 500 instead of a dropped
// connection, so one broken handler cannot take the gateway down.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			// The client disconnected mid-response; there is nothing to report.
			if recovered == http.ErrAbortHandler {
				panic(recovered)
			}

			logger := observability.Logger(r.Context())
			logger.Error().
				Interface("panic", recovered).
				Str("method", r.Method).
				Str("path", r.URL.Path).
				Bytes("stack", stack()).
				Msg("recovered from panic")

			problem.Internal(w, r)
		}()

		next.ServeHTTP(w, r)
	})
}

// recorder wraps a ResponseWriter to capture the status code and payload size.
//
// It forwards Hijack, Flush and Unwrap: without them WebSocket upgrades and
// streaming responses would break behind this middleware.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

// newRecorder wraps w, defaulting to 200 as net/http does.
func newRecorder(w http.ResponseWriter) *recorder {
	return &recorder{ResponseWriter: w, status: http.StatusOK}
}

// WriteHeader records the status before delegating.
func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Write records the payload size before delegating.
func (r *recorder) Write(payload []byte) (int, error) {
	written, err := r.ResponseWriter.Write(payload)
	r.bytes += int64(written)
	return written, err
}

// Hijack lets the WebSocket proxy take over the underlying connection.
func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	r.status = http.StatusSwitchingProtocols
	return hijacker.Hijack()
}

// Flush keeps streaming responses streaming.
func (r *recorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap exposes the wrapped writer to http.ResponseController.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

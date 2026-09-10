// Package health exposes the two monitoring endpoints required of every
// service, with deliberately different semantics.
//
//	/livez  answers "is this process alive?" using local checks only. A failure
//	        means restarting the container is the right remedy.
//	/readyz answers "can this process do its job?" by checking the dependencies
//	        the gateway itself needs. A failure means traffic should go
//	        elsewhere until it recovers.
//
// They share no logic on purpose: an endpoint that answers 200 without
// verifying what its own semantics promise is worse than having no endpoint.
package health

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
)

// probeTimeout bounds how long a single readiness dependency check may take.
const probeTimeout = 2 * time.Second

// Dependency is one thing the gateway needs in order to operate.
type Dependency struct {
	// Name identifies the dependency in the response body.
	Name string
	// Probe reports whether the dependency is usable right now.
	Probe func(ctx context.Context) error
}

// Live handles /livez.
//
// It performs no I/O whatsoever: reaching this handler already proves the
// process is scheduled, the HTTP server accepted the connection and the router
// dispatched it. Checking anything else here would make a healthy process look
// dead because something else broke.
func Live(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"alive"}`))
}

// Ready builds the /readyz handler over the gateway's critical dependencies.
//
// Only dependencies the gateway cannot work without belong here. The health of
// the upstream microservices deliberately does not: if `community` is down and
// the gateway reported itself unready, the load balancer would pull it out of
// rotation and take login down with it, even though login was fine. Upstream
// failures are contained by the per-service circuit breakers instead, and
// surfaced through `report` for diagnosis.
func Ready(dependencies []Dependency, report func() map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		checks := make(map[string]string, len(dependencies))
		ready := true

		for _, dependency := range dependencies {
			ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
			err := dependency.Probe(ctx)
			cancel()

			if err != nil {
				ready = false
				checks[dependency.Name] = "error: " + err.Error()
				logger := observability.Logger(r.Context())
				logger.Error().Err(err).Str("dependency", dependency.Name).Msg("readiness probe failed")
				continue
			}
			checks[dependency.Name] = "ok"
		}

		body := map[string]any{"status": "ready", "checks": checks}
		if report != nil {
			body["upstreams"] = report()
		}

		status := http.StatusOK
		if !ready {
			status = http.StatusServiceUnavailable
			body["status"] = "not ready"
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)

		if err := json.NewEncoder(w).Encode(body); err != nil {
			logger := observability.Logger(r.Context())
			logger.Error().Err(err).Msg("writing readiness response")
		}
	}
}

package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Supported values for the `auth` field of a route.
const (
	// AuthPublic lets the request through without a token.
	AuthPublic = "public"
	// AuthRequired rejects the request with 401 unless it carries a valid token.
	AuthRequired = "required"
	// AuthTicket is for WebSocket routes: the handshake must carry a one-use
	// ticket issued by the ws-ticket handler instead of the access token.
	AuthTicket = "ticket"
)

// Supported values for the `handler` field of a route.
const (
	// HandlerWSTicket answers POST /ws-ticket inside the gateway: it issues the
	// one-use ticket a client redeems when it opens the WebSocket.
	HandlerWSTicket = "ws-ticket"
)

// RouteTable is the declarative description of what the gateway exposes and
// where it forwards each request. It is the single place that changes when the
// OpenAPI contracts (INF-01) evolve: no gateway code has to be touched.
type RouteTable struct {
	Services map[string]*Service `yaml:"services"`
	Routes   []Route             `yaml:"routes"`
}

// Service is an upstream microservice the gateway can forward requests to.
type Service struct {
	// URL is the upstream base address, injected from the environment.
	URL string `yaml:"url"`
	// Target is the parsed form of URL, resolved while loading the table.
	Target *url.URL `yaml:"-"`
}

// Route maps a public path exposed by the gateway to an upstream service.
type Route struct {
	// Path is a chi routing pattern, e.g. /api/v1/servers/{serverId}.
	Path string `yaml:"path"`
	// Methods restricts the route to these HTTP verbs. Empty means all of them.
	Methods []string `yaml:"methods"`
	// Service is the key of the upstream in the Services map. Routes answered by
	// the gateway itself (see Handler) have none.
	Service string `yaml:"service"`
	// Handler names a built-in gateway handler that answers the route instead of
	// an upstream. It excludes Service.
	Handler string `yaml:"handler"`
	// Auth is AuthPublic, AuthRequired or AuthTicket.
	Auth string `yaml:"auth"`
	// StripPrefix is removed from the path before forwarding, so upstreams do
	// not need to know about the gateway's public prefix.
	StripPrefix string `yaml:"strip_prefix"`
	// WebSocket marks routes that are upgraded instead of proxied as plain HTTP.
	WebSocket bool `yaml:"websocket"`
	// RateLimit tightens the global allowance for this route. Nil means the
	// route is only subject to the global limit.
	RateLimit *RateLimitRule `yaml:"rate_limit"`
}

// RateLimitRule is a per-route allowance declared in the route table.
//
// It exists so a sensitive endpoint such as login can be throttled far more
// aggressively than the rest of the API without touching any code.
type RateLimitRule struct {
	// Requests is the sustained number of requests allowed per Window.
	Requests int `yaml:"requests"`
	// Window is a Go duration such as "1m" or "15s".
	Window string `yaml:"window"`
	// Burst is the number of requests allowed back to back. Defaults to Requests.
	Burst int `yaml:"burst"`
}

// WindowDuration returns the parsed Window. The value is validated when the
// route table is loaded, so a parse failure here yields a zero duration.
func (r RateLimitRule) WindowDuration() time.Duration {
	window, err := time.ParseDuration(r.Window)
	if err != nil {
		return 0
	}
	return window
}

// RequiresAuth reports whether the route is behind JWT verification.
func (r Route) RequiresAuth() bool { return r.Auth == AuthRequired }

// UsesTicket reports whether the route is opened with a one-use ticket.
func (r Route) UsesTicket() bool { return r.Auth == AuthTicket }

// LoadRouteTable reads, expands and validates the route table at path.
//
// Occurrences of ${VAR} in the file are replaced with the corresponding
// environment variable, which keeps upstream addresses out of version control
// while the topology itself stays reviewable.
func LoadRouteTable(path string) (RouteTable, error) {
	// The path is ROUTES_FILE, set by whoever deploys the gateway: it is
	// operator configuration and never reaches this function from a request.
	// Cleaning it normalises the value that shows up in the error below.
	// #nosec G304 -- operator supplied configuration path, not client input
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return RouteTable{}, fmt.Errorf("reading route table: %w", err)
	}

	var table RouteTable
	if err := yaml.Unmarshal([]byte(os.ExpandEnv(string(raw))), &table); err != nil {
		return RouteTable{}, fmt.Errorf("parsing route table %s: %w", path, err)
	}

	if err := table.resolve(); err != nil {
		return RouteTable{}, fmt.Errorf("invalid route table %s: %w", path, err)
	}
	return table, nil
}

// resolve parses every upstream URL and checks that the table is coherent.
func (t RouteTable) resolve() error {
	if len(t.Routes) == 0 {
		return fmt.Errorf("no routes declared")
	}

	for name, service := range t.Services {
		if service == nil || strings.TrimSpace(service.URL) == "" {
			return fmt.Errorf("service %q has no url: is its UPSTREAM_*_URL variable set?", name)
		}

		target, err := url.Parse(service.URL)
		if err != nil || target.Scheme == "" || target.Host == "" {
			return fmt.Errorf("service %q has an invalid url %q: want an absolute http(s) address", name, service.URL)
		}
		service.Target = target
	}

	seen := make(map[string]struct{}, len(t.Routes))
	for i, route := range t.Routes {
		if !strings.HasPrefix(route.Path, "/") {
			return fmt.Errorf("route %d: path %q must start with /", i, route.Path)
		}
		if route.Handler != "" {
			if route.Handler != HandlerWSTicket {
				return fmt.Errorf("route %s: unknown handler %q", route.Path, route.Handler)
			}
			if route.Service != "" {
				return fmt.Errorf("route %s: handler %q is answered by the gateway, so it takes no service",
					route.Path, route.Handler)
			}
			if route.Auth != AuthRequired {
				return fmt.Errorf("route %s: handler %q needs auth %q, got %q",
					route.Path, route.Handler, AuthRequired, route.Auth)
			}
		} else if _, exists := t.Services[route.Service]; !exists {
			return fmt.Errorf("route %s: unknown service %q", route.Path, route.Service)
		}
		switch route.Auth {
		case AuthPublic, AuthRequired:
		case AuthTicket:
			if !route.WebSocket {
				return fmt.Errorf("route %s: auth %q only makes sense on a websocket route",
					route.Path, AuthTicket)
			}
		default:
			return fmt.Errorf("route %s: auth must be %q, %q or %q, got %q",
				route.Path, AuthPublic, AuthRequired, AuthTicket, route.Auth)
		}
		if route.StripPrefix != "" && !strings.HasPrefix(route.Path, route.StripPrefix) {
			return fmt.Errorf("route %s: strip_prefix %q is not a prefix of the path",
				route.Path, route.StripPrefix)
		}
		if limit := route.RateLimit; limit != nil {
			if limit.Requests <= 0 {
				return fmt.Errorf("route %s: rate_limit.requests must be greater than 0", route.Path)
			}
			if window, err := time.ParseDuration(limit.Window); err != nil || window <= 0 {
				return fmt.Errorf("route %s: rate_limit.window must be a positive duration such as \"1m\", got %q",
					route.Path, limit.Window)
			}
		}

		for _, method := range route.NormalizedMethods() {
			key := method + " " + route.Path
			if _, duplicated := seen[key]; duplicated {
				return fmt.Errorf("route %s is declared twice for method %s", route.Path, method)
			}
			seen[key] = struct{}{}
		}
	}
	return nil
}

// NormalizedMethods returns the route's HTTP verbs in upper case, defaulting to
// the full set of verbs the gateway forwards when none is declared.
func (r Route) NormalizedMethods() []string {
	if len(r.Methods) == 0 {
		return []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	}

	methods := make([]string, 0, len(r.Methods))
	for _, method := range r.Methods {
		methods = append(methods, strings.ToUpper(strings.TrimSpace(method)))
	}
	return methods
}

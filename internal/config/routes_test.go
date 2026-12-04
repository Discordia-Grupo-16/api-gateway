package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
)

// writeTable writes a route table to a temporary file and returns its path.
func writeTable(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "routes.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("writing the fixture: %v", err)
	}
	return path
}

const validTable = `
services:
  identity:
    url: ${TEST_IDENTITY_URL}
routes:
  - path: /api/v1/auth/login
    methods: [post]
    service: identity
    auth: public
    strip_prefix: /api/v1
    rate_limit:
      requests: 5
      window: 1m
  - path: /api/v1/users/me
    service: identity
    auth: required
`

func TestLoadRouteTableExpandsEnvironmentAndParsesRoutes(t *testing.T) {
	t.Setenv("TEST_IDENTITY_URL", "http://identity:8000")

	table, err := config.LoadRouteTable(writeTable(t, validTable))
	if err != nil {
		t.Fatalf("LoadRouteTable() = %v, want no error", err)
	}

	service := table.Services["identity"]
	if service.Target == nil || service.Target.Host != "identity:8000" {
		t.Fatalf("upstream target = %+v, want the value of TEST_IDENTITY_URL", service.Target)
	}

	login := table.Routes[0]
	if got := login.NormalizedMethods(); len(got) != 1 || got[0] != "POST" {
		t.Errorf("methods = %#v, want them upper cased", got)
	}
	if login.RequiresAuth() {
		t.Error("a public route must not require authentication")
	}
	if login.RateLimit.WindowDuration().Minutes() != 1 {
		t.Errorf("rate limit window = %v, want 1m", login.RateLimit.WindowDuration())
	}

	me := table.Routes[1]
	if !me.RequiresAuth() {
		t.Error("a route declared `required` must require authentication")
	}
	if got := me.NormalizedMethods(); len(got) != 5 {
		t.Errorf("methods = %#v, want the full default verb set when none is declared", got)
	}
}

func TestLoadRouteTableRejectsInvalidTables(t *testing.T) {
	tests := []struct {
		name  string
		table string
		want  string
	}{
		{
			name:  "unset upstream variable",
			table: "services:\n  identity:\n    url: ${TEST_UNSET_URL}\nroutes:\n  - path: /a\n    service: identity\n    auth: public\n",
			want:  "UPSTREAM_",
		},
		{
			name:  "unknown service",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    service: ghost\n    auth: public\n",
			want:  "unknown service",
		},
		{
			name:  "relative path",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: a\n    service: identity\n    auth: public\n",
			want:  "must start with /",
		},
		{
			name:  "unknown auth mode",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    service: identity\n    auth: maybe\n",
			want:  "auth must be",
		},
		{
			name:  "prefix that does not match",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    service: identity\n    auth: public\n    strip_prefix: /b\n",
			want:  "strip_prefix",
		},
		{
			name:  "duplicated route",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    methods: [GET]\n    service: identity\n    auth: public\n  - path: /a\n    methods: [GET]\n    service: identity\n    auth: public\n",
			want:  "declared twice",
		},
		{
			name:  "invalid rate limit window",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    service: identity\n    auth: public\n    rate_limit:\n      requests: 5\n      window: soon\n",
			want:  "rate_limit.window",
		},
		{
			name:  "ticket auth outside a websocket route",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    service: identity\n    auth: ticket\n",
			want:  "websocket",
		},
		{
			name:  "unknown built-in handler",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    handler: nope\n    auth: required\n",
			want:  "unknown handler",
		},
		{
			name:  "handler together with a service",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    handler: ws-ticket\n    service: identity\n    auth: required\n",
			want:  "takes no service",
		},
		{
			name:  "handler on a public route",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes:\n  - path: /a\n    handler: ws-ticket\n    auth: public\n",
			want:  "needs auth",
		},
		{
			name:  "no routes",
			table: "services:\n  identity:\n    url: http://identity:8000\nroutes: []\n",
			want:  "no routes declared",
		},
		{
			name:  "upstream that is not an absolute url",
			table: "services:\n  identity:\n    url: identity:8000\nroutes:\n  - path: /a\n    service: identity\n    auth: public\n",
			want:  "invalid url",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := config.LoadRouteTable(writeTable(t, test.table))
			if err == nil {
				t.Fatal("LoadRouteTable() = nil, want an error")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("error = %v, want it to mention %q", err, test.want)
			}
		})
	}
}

func TestLoadRouteTableReportsMissingFile(t *testing.T) {
	if _, err := config.LoadRouteTable("does/not/exist.yaml"); err == nil {
		t.Fatal("LoadRouteTable() = nil, want an error for a missing file")
	}
}

func TestShippedRouteTableIsValid(t *testing.T) {
	// The table committed to the repository must always load: a typo in it
	// stops the gateway from booting, which blocks the whole team.
	for _, variable := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+variable+"_URL", "http://"+strings.ToLower(variable)+":8000")
	}

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}
	if len(table.Routes) == 0 {
		t.Fatal("the committed routes.yaml declares no routes")
	}
}

func TestShippedRouteTableCoversTheRoleAndMemberEndpoints(t *testing.T) {
	// A route that exists in community but not here answers 404 at the gateway,
	// and nothing else in the suite notices: the upstream is never reached, so
	// no proxy test fails. These are the endpoints the permission and member
	// screens use.
	for _, variable := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+variable+"_URL", "http://"+strings.ToLower(variable)+":8000")
	}

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}

	methodsByPath := make(map[string]map[string]bool, len(table.Routes))
	for _, route := range table.Routes {
		methods := make(map[string]bool, len(route.Methods))
		for _, method := range route.Methods {
			methods[method] = true
		}
		methodsByPath[route.Path] = methods
	}

	wanted := map[string][]string{
		"/api/v1/servers/{serverId}/members/":                        {"GET"},
		"/api/v1/servers/{serverId}/roles/":                          {"GET", "POST"},
		"/api/v1/servers/{serverId}/roles/{roleId}":                  {"PATCH"},
		"/api/v1/servers/{serverId}/roles/{roleId}/members/{userId}": {"PUT", "DELETE"},
		"/api/v1/servers/{serverId}/roles/{roleId}/default":          {"PUT"},
		"/api/v1/servers/{serverId}/bans/":                           {"GET"},
		"/api/v1/servers/{serverId}/bans/{userId}":                   {"PUT", "DELETE"},
		"/api/v1/servers/{serverId}/members/{userId}":                {"DELETE"},
		"/api/v1/servers/{serverId}/mutes/{userId}":                  {"PUT", "DELETE"},
	}
	for path, methods := range wanted {
		declared, ok := methodsByPath[path]
		if !ok {
			t.Errorf("%s is not declared: every client calling it would get a 404 here", path)
			continue
		}
		for _, method := range methods {
			if !declared[method] {
				t.Errorf("%s %s is not declared, want it routed to community", method, path)
			}
		}
	}
}

func TestShippedRouteTableDeclaresTheWebSocketTicketFlow(t *testing.T) {
	for _, variable := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+variable+"_URL", "http://"+strings.ToLower(variable)+":8000")
	}

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}

	byPath := make(map[string]config.Route, len(table.Routes))
	for _, route := range table.Routes {
		byPath[route.Path] = route
	}

	socket := byPath["/api/v1/ws"]
	if !socket.UsesTicket() || !socket.WebSocket {
		t.Errorf("/api/v1/ws = auth %q websocket %v, want a ticket websocket route", socket.Auth, socket.WebSocket)
	}

	ticket, ok := byPath["/api/v1/ws-ticket"]
	if !ok {
		t.Fatal("/api/v1/ws-ticket is not declared: clients could not get a ticket")
	}
	if ticket.Handler != config.HandlerWSTicket || !ticket.RequiresAuth() {
		t.Errorf("/api/v1/ws-ticket = handler %q auth %q, want the ws-ticket handler behind a token", ticket.Handler, ticket.Auth)
	}
	if ticket.RateLimit == nil || ticket.RateLimit.Requests != 30 {
		t.Errorf("/api/v1/ws-ticket rate limit = %+v, want 30 a minute", ticket.RateLimit)
	}
}

func TestShippedRouteTableRoutesPasswordRecoveryPubliclyWithTightLimits(t *testing.T) {
	// Recovery is requested by someone with no session, so these routes are
	// public, and that is exactly why they carry the per-IP limit the assignment
	// asks for. A route that went missing or lost its limit would pass every
	// other test: the upstream is never reached and nothing else reads this file.
	for _, variable := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+variable+"_URL", "http://"+strings.ToLower(variable)+":8000")
	}

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}

	wanted := map[string]struct {
		requests int
		window   time.Duration
	}{
		"/api/v1/password-resets":         {5, 15 * time.Minute},
		"/api/v1/password-resets/check":   {10, time.Minute},
		"/api/v1/password-resets/confirm": {10, time.Minute},
	}
	found := make(map[string]bool, len(wanted))
	for _, route := range table.Routes {
		want, ok := wanted[route.Path]
		if !ok {
			continue
		}
		found[route.Path] = true
		if route.Service != "identity" || route.RequiresAuth() {
			t.Errorf("%s = service %q, requires auth %v, want identity and public", route.Path, route.Service, route.RequiresAuth())
		}
		if len(route.Methods) != 1 || route.Methods[0] != "POST" {
			t.Errorf("%s methods = %v, want only POST", route.Path, route.Methods)
		}
		if route.RateLimit == nil {
			t.Errorf("%s has no rate_limit: a public recovery endpoint must be throttled per IP", route.Path)
			continue
		}
		if route.RateLimit.Requests != want.requests || route.RateLimit.WindowDuration() != want.window {
			t.Errorf("%s rate limit = %d per %v, want %d per %v",
				route.Path, route.RateLimit.Requests, route.RateLimit.WindowDuration(), want.requests, want.window)
		}
	}
	for path := range wanted {
		if !found[path] {
			t.Errorf("%s is not declared: password recovery would answer 404 at the gateway", path)
		}
	}
}

func TestShippedRouteTableRoutesTwoFactorWithTheRightAuthAndLimits(t *testing.T) {
	// /sessions/mfa is the second step of a login, so it is public (the caller has
	// only the mfaToken) and throttled per IP. The /users/me/mfa/* routes need a
	// session, and the three that check a typed secret carry their own limit. A
	// route that went missing, turned public or lost its limit would pass every
	// other test: the upstream is never reached.
	for _, variable := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+variable+"_URL", "http://"+strings.ToLower(variable)+":8000")
	}

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}

	type want struct {
		public   bool
		requests int // 0 means no per-route limit
		window   time.Duration
	}
	wanted := map[string]want{
		"/api/v1/sessions/mfa":                {true, 5, time.Minute},
		"/api/v1/users/me/mfa/setup":          {false, 0, 0},
		"/api/v1/users/me/mfa/enable":         {false, 5, time.Minute},
		"/api/v1/users/me/mfa/recovery-codes": {false, 5, time.Minute},
		"/api/v1/users/me/mfa/disable":        {false, 5, time.Minute},
	}
	found := make(map[string]bool, len(wanted))
	for _, route := range table.Routes {
		w, ok := wanted[route.Path]
		if !ok {
			continue
		}
		found[route.Path] = true
		if route.Service != "identity" || route.RequiresAuth() == w.public {
			t.Errorf("%s = service %q, requires auth %v, want identity and public=%v", route.Path, route.Service, route.RequiresAuth(), w.public)
		}
		if len(route.Methods) != 1 || route.Methods[0] != "POST" {
			t.Errorf("%s methods = %v, want only POST", route.Path, route.Methods)
		}
		if w.requests == 0 {
			continue
		}
		if route.RateLimit == nil {
			t.Errorf("%s has no rate_limit: it checks a secret the caller types, so it must be throttled per IP", route.Path)
			continue
		}
		if route.RateLimit.Requests != w.requests || route.RateLimit.WindowDuration() != w.window {
			t.Errorf("%s rate limit = %d per %v, want %d per %v",
				route.Path, route.RateLimit.Requests, route.RateLimit.WindowDuration(), w.requests, w.window)
		}
	}
	for path := range wanted {
		if !found[path] {
			t.Errorf("%s is not declared: two-factor authentication would answer 404 at the gateway", path)
		}
	}
}

func TestShippedRouteTableRoutesPresenceToChatWithASession(t *testing.T) {
	// Both paths sit under prefixes that other services own (/servers is
	// community's, /users/me is identity's), so the service is what matters.
	for _, variable := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+variable+"_URL", "http://"+strings.ToLower(variable)+":8000")
	}

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}

	wanted := map[string]string{
		"/api/v1/servers/{serverId}/presence": "GET",
		"/api/v1/users/me/presence":           "PUT",
	}
	for _, route := range table.Routes {
		method, ok := wanted[route.Path]
		if !ok {
			continue
		}
		delete(wanted, route.Path)
		if route.Service != "chat" || !route.RequiresAuth() || route.StripPrefix != "/api/v1" {
			t.Errorf("%s: service %q, auth required %v, strip prefix %q; want chat, true, /api/v1",
				route.Path, route.Service, route.RequiresAuth(), route.StripPrefix)
		}
		if len(route.Methods) != 1 || route.Methods[0] != method {
			t.Errorf("%s methods = %v, want [%s]", route.Path, route.Methods, method)
		}
	}
	for path := range wanted {
		t.Errorf("%s is not declared", path)
	}
}

func TestShippedRouteTableHasNoDeadAuthRoutes(t *testing.T) {
	// identity serves login and refresh at /sessions and /sessions/refresh. The
	// /auth/* paths pointed at endpoints it does not have, so they only ever
	// produced a 404 from the upstream, on a public route with its own allowance.
	for _, variable := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+variable+"_URL", "http://"+strings.ToLower(variable)+":8000")
	}

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}

	for _, route := range table.Routes {
		if strings.HasPrefix(route.Path, "/api/v1/auth/") {
			t.Errorf("%s is declared, but identity has no such endpoint", route.Path)
		}
	}
}

func TestShippedRouteTableRoutesGoogleLoginPubliclyWithALimit(t *testing.T) {
	// The caller holds a Google ID token and no session, so the route is public,
	// and that is exactly why it carries a per-IP limit. A route that went missing,
	// turned protected or lost its limit would pass every other test: the upstream
	// is never reached.
	for _, variable := range []string{"IDENTITY", "COMMUNITY", "CHAT"} {
		t.Setenv("UPSTREAM_"+variable+"_URL", "http://"+strings.ToLower(variable)+":8000")
	}

	table, err := config.LoadRouteTable(filepath.Join("..", "..", "configs", "routes.yaml"))
	if err != nil {
		t.Fatalf("the committed routes.yaml does not load: %v", err)
	}

	for _, route := range table.Routes {
		if route.Path != "/api/v1/sessions/google" {
			continue
		}
		if route.Service != "identity" || route.RequiresAuth() {
			t.Errorf("%s = service %q, requires auth %v, want identity and public", route.Path, route.Service, route.RequiresAuth())
		}
		if len(route.Methods) != 1 || route.Methods[0] != "POST" {
			t.Errorf("%s methods = %v, want only POST", route.Path, route.Methods)
		}
		if route.StripPrefix != "/api/v1" {
			t.Errorf("%s strip_prefix = %q, want /api/v1: identity serves /sessions/google", route.Path, route.StripPrefix)
		}
		if route.RateLimit == nil || route.RateLimit.Requests != 10 || route.RateLimit.WindowDuration() != time.Minute {
			t.Errorf("%s rate limit = %+v, want 10 a minute", route.Path, route.RateLimit)
		}
		return
	}
	t.Error("/api/v1/sessions/google is not declared: the Google login would answer 404 at the gateway")
}

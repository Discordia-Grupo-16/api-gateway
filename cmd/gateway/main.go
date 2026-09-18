// Command gateway is the single entry point to the Discordia platform.
//
// It routes every client request to the owning microservice, verifies session
// tokens, enforces rate limits and publishes audit events to the bus.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/auth"
	"github.com/Discordia-Grupo-16/api-gateway/internal/bus"
	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/Discordia-Grupo-16/api-gateway/internal/observability"
	"github.com/Discordia-Grupo-16/api-gateway/internal/router"
	"github.com/rs/zerolog"
)

// readHeaderTimeout bounds how long a client may take to send its headers,
// which is what closes the door on slowloris style connections.
const readHeaderTimeout = 10 * time.Second

// busConnectTimeout bounds the initial connection to the broker. It only
// applies to BUS_DRIVER=rabbitmq; noop and log never touch the network.
const busConnectTimeout = 10 * time.Second

// probeTimeout bounds the self health check.
const probeTimeout = 2 * time.Second

// defaultPort mirrors the documented default of the PORT variable.
const defaultPort = 8080

// healthProbe makes the binary check its own liveness endpoint and exit with
// the result.
//
// The runtime image is distroless: it carries no shell and no curl, so the
// container health check has nothing to call. Letting the binary probe itself
// keeps that hardening without giving up on health checks.
var healthProbe = flag.Bool("health", false,
	"probe the local liveness endpoint, print the outcome and exit 0 when healthy")

func main() {
	flag.Parse()

	if *healthProbe {
		if err := probe(); err != nil {
			fmt.Fprintln(os.Stderr, "api-gateway: unhealthy:", err)
			os.Exit(1)
		}
		fmt.Println("healthy")
		return
	}

	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "api-gateway:", err)
		os.Exit(1)
	}
}

// probe calls the gateway's own liveness endpoint over the loopback interface.
//
// The port is parsed into an integer before the address is built, so the only
// thing the environment can influence is which local port is contacted. The
// host is a loopback literal and cannot be redirected elsewhere.
func probe() error {
	port := defaultPort
	if raw := os.Getenv("PORT"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 65535 {
			return fmt.Errorf("PORT must be a number between 1 and 65535, got %q", raw)
		}
		port = parsed
	}

	client := &http.Client{Timeout: probeTimeout}

	// The taint analyser follows PORT from the environment into this address
	// and reports SSRF. It cannot see that the value is no longer a string: the
	// host is the loopback literal and `port` is an integer already bounded to
	// [1, 65535] above, so the only reachable destination is this process.
	// #nosec G704 -- loopback literal host with a validated integer port
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/livez", port))
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("liveness endpoint answered %d", response.StatusCode)
	}
	return nil
}

// run wires the gateway together and serves until it is asked to stop.
func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}

	logger := observability.NewLogger(cfg.LogLevel, cfg.Environment, os.Stdout)

	routes, err := config.LoadRouteTable(cfg.RoutesFile)
	if err != nil {
		return err
	}

	verifier, err := auth.NewVerifier(cfg.JWT)
	if err != nil {
		return fmt.Errorf("building the token verifier: %w", err)
	}

	busCtx, cancelBus := context.WithTimeout(context.Background(), busConnectTimeout)
	defer cancelBus()

	publisher, err := bus.New(busCtx, cfg.Bus.Driver, logger)
	if err != nil {
		return fmt.Errorf("building the event publisher: %w", err)
	}
	defer publisher.Close()

	gateway, err := router.New(router.Dependencies{
		Config:    cfg,
		Routes:    routes,
		Verifier:  verifier,
		Publisher: publisher,
		Logger:    logger,
	})
	if err != nil {
		return err
	}
	defer gateway.Close()

	server := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           gateway,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout is intentionally left unset. It would cap the lifetime
		// of every response, closing the long lived WebSocket connections the
		// messaging service depends on. Individual calls are bounded by the
		// per-request timeout the proxy applies instead.
	}

	logger.Info().
		Str("addr", server.Addr).
		Str("environment", cfg.Environment).
		Int("routes", len(routes.Routes)).
		Str("bus_driver", cfg.Bus.Driver).
		Bool("rate_limit", cfg.RateLimit.Enabled).
		Msg("api gateway starting")

	return serve(server, cfg.ShutdownTimeout, logger)
}

// serve runs the server until an interrupt or termination signal arrives, then
// drains it.
//
// Draining matters for deployments: a container being replaced receives
// SIGTERM, and without this every request in flight would be cut mid-response.
func serve(server *http.Server, shutdownTimeout time.Duration, logger zerolog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	failed := make(chan error, 1)
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
		close(failed)
	}()

	select {
	case err := <-failed:
		if err != nil {
			return fmt.Errorf("listening on %s: %w", server.Addr, err)
		}
		return nil

	case <-ctx.Done():
		logger.Info().Dur("grace", shutdownTimeout).Msg("shutdown signal received, draining")
	}

	drainCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if err := server.Shutdown(drainCtx); err != nil {
		// The grace period expired with requests still running; the process
		// still has to exit, so this is reported rather than retried.
		logger.Error().Err(err).Msg("shutdown did not finish within the grace period")
		return err
	}

	logger.Info().Msg("api gateway stopped cleanly")
	return nil
}

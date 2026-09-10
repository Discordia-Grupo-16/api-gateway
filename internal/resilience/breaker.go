// Package resilience holds the patterns the gateway applies when calling an
// upstream service: retrying transient failures and tripping a circuit breaker
// when a service is consistently down.
package resilience

import (
	"sync"
	"time"
)

// State is the position of a breaker in its lifecycle.
type State int

const (
	// StateClosed lets every call through: the upstream is considered healthy.
	StateClosed State = iota
	// StateOpen rejects calls immediately: the upstream is considered down.
	StateOpen
	// StateHalfOpen lets a limited number of probes through to find out whether
	// the upstream recovered.
	StateHalfOpen
)

// String renders the state for logs and the readiness endpoint.
func (s State) String() string {
	switch s {
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half-open"
	default:
		return "closed"
	}
}

// Breaker stops the gateway from calling an upstream that keeps failing.
//
// Without it, a service that is down turns every request into a timeout: the
// gateway's connections pile up waiting and the whole platform degrades
// because of one component. Failing fast keeps the failure contained.
type Breaker struct {
	threshold int
	cooldown  time.Duration
	maxProbes int
	now       func() time.Time

	mu       sync.Mutex
	state    State
	failures int
	openedAt time.Time
	probes   int
}

// Options configures a Breaker. Zero values fall back to sensible defaults.
type Options struct {
	// FailureThreshold is the number of consecutive failures that opens the
	// breaker. Default: 5.
	FailureThreshold int
	// Cooldown is how long the breaker stays open before probing again.
	// Default: 30s.
	Cooldown time.Duration
	// MaxProbes is how many requests are allowed through while half open.
	// Default: 1.
	MaxProbes int
}

// NewBreaker builds a breaker with the given options.
func NewBreaker(opts Options) *Breaker {
	if opts.FailureThreshold <= 0 {
		opts.FailureThreshold = 5
	}
	if opts.Cooldown <= 0 {
		opts.Cooldown = 30 * time.Second
	}
	if opts.MaxProbes <= 0 {
		opts.MaxProbes = 1
	}

	return &Breaker{
		threshold: opts.FailureThreshold,
		cooldown:  opts.Cooldown,
		maxProbes: opts.MaxProbes,
		now:       time.Now,
	}
}

// Allow reports whether a call may proceed right now.
//
// A caller that gets true must report the outcome with Success or Failure,
// otherwise a half-open breaker never resolves.
func (b *Breaker) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case StateClosed:
		return true

	case StateOpen:
		if b.now().Sub(b.openedAt) < b.cooldown {
			return false
		}
		b.state = StateHalfOpen
		b.probes = 1
		return true

	default: // StateHalfOpen
		if b.probes >= b.maxProbes {
			return false
		}
		b.probes++
		return true
	}
}

// Success reports a healthy call, closing a half-open breaker.
func (b *Breaker) Success() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.failures = 0
	b.probes = 0
	b.state = StateClosed
}

// Failure reports a failed call, opening the breaker once the threshold is hit.
// A failure while half open reopens it immediately: the upstream is not back.
func (b *Breaker) Failure() {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.state == StateHalfOpen {
		b.trip()
		return
	}

	b.failures++
	if b.failures >= b.threshold {
		b.trip()
	}
}

// trip moves the breaker to open and restarts the cooldown.
func (b *Breaker) trip() {
	b.state = StateOpen
	b.openedAt = b.now()
	b.probes = 0
}

// State returns the current state, for logging and readiness reporting.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

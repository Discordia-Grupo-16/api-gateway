// Package ratelimit throttles requests entering the gateway.
//
// The gateway is the single entry point to the platform, which makes it the one
// place where a limit can be enforced for every service at once.
package ratelimit

import (
	"sync"
	"time"
)

// Rule describes an allowance: Requests per Window, absorbing bursts up to Burst.
type Rule struct {
	// Requests is the sustained number of requests allowed per Window.
	Requests int
	// Window is the period Requests is measured over.
	Window time.Duration
	// Burst is the maximum number of requests allowed back to back. When zero
	// it defaults to Requests.
	Burst int
}

// IsZero reports whether the rule imposes no limit at all.
func (r Rule) IsZero() bool { return r.Requests <= 0 || r.Window <= 0 }

// capacity is the bucket size the rule implies.
func (r Rule) capacity() float64 {
	if r.Burst > 0 {
		return float64(r.Burst)
	}
	return float64(r.Requests)
}

// refillPerSecond is how fast the bucket recovers.
func (r Rule) refillPerSecond() float64 {
	return float64(r.Requests) / r.Window.Seconds()
}

// Decision is the outcome of a limit check.
type Decision struct {
	// Allowed reports whether the request may proceed.
	Allowed bool
	// Limit is the sustained allowance, reported to the client.
	Limit int
	// Remaining is how many requests are left in the current bucket.
	Remaining int
	// RetryAfter is how long the caller should wait. Zero when allowed.
	RetryAfter time.Duration
}

// Limiter decides whether a request identified by key may proceed.
//
// It is an interface because an in-memory limiter only constrains a single
// process: once the gateway runs more than one instance in the cloud, a client
// can evade the limit by landing on another one. A shared backend (Redis) can
// then be substituted here without any caller changing.
type Limiter interface {
	// Allow consumes one unit of the allowance for key.
	Allow(key string) Decision
	// Close releases any resources held by the limiter.
	Close() error
}

// bucket is one caller's token bucket.
type bucket struct {
	tokens float64
	seenAt time.Time
}

// Memory is an in-process token bucket limiter.
//
// Suitable for local development and a single gateway instance. See Limiter for
// why a shared backend is needed once the gateway is replicated.
type Memory struct {
	rule Rule
	now  func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket

	stop chan struct{}
	once sync.Once
}

// NewMemory builds an in-process limiter enforcing rule and starts a janitor
// that evicts idle buckets so memory does not grow with the number of callers.
func NewMemory(rule Rule) *Memory {
	limiter := &Memory{
		rule:    rule,
		now:     time.Now,
		buckets: make(map[string]*bucket),
		stop:    make(chan struct{}),
	}
	go limiter.collectIdle(rule.Window * 10)
	return limiter
}

// Allow consumes one token for key, refilling the bucket for the elapsed time.
func (m *Memory) Allow(key string) Decision {
	if m.rule.IsZero() {
		return Decision{Allowed: true}
	}

	capacity := m.rule.capacity()
	refill := m.rule.refillPerSecond()
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()

	current, known := m.buckets[key]
	if !known {
		current = &bucket{tokens: capacity, seenAt: now}
		m.buckets[key] = current
	}

	if elapsed := now.Sub(current.seenAt).Seconds(); elapsed > 0 {
		current.tokens = min(capacity, current.tokens+elapsed*refill)
	}
	current.seenAt = now

	if current.tokens < 1 {
		missing := 1 - current.tokens
		return Decision{
			Limit:      m.rule.Requests,
			Remaining:  0,
			RetryAfter: time.Duration(missing / refill * float64(time.Second)),
		}
	}

	current.tokens--
	return Decision{
		Allowed:   true,
		Limit:     m.rule.Requests,
		Remaining: int(current.tokens),
	}
}

// Close stops the janitor goroutine. It is safe to call more than once.
func (m *Memory) Close() error {
	m.once.Do(func() { close(m.stop) })
	return nil
}

// collectIdle periodically drops buckets that have been unused long enough to
// have fully refilled, since they are indistinguishable from a new caller.
func (m *Memory) collectIdle(ttl time.Duration) {
	if ttl <= 0 {
		ttl = time.Hour
	}
	ticker := time.NewTicker(ttl)
	defer ticker.Stop()

	for {
		select {
		case <-m.stop:
			return
		case <-ticker.C:
			m.collectIdleOnce(ttl)
		}
	}
}

// collectIdleOnce drops every bucket untouched for longer than ttl.
func (m *Memory) collectIdleOnce(ttl time.Duration) {
	cutoff := m.now().Add(-ttl)

	m.mu.Lock()
	defer m.mu.Unlock()

	for key, current := range m.buckets {
		if current.seenAt.Before(cutoff) {
			delete(m.buckets, key)
		}
	}
}

// Unlimited is a Limiter that allows everything. It keeps the middleware free
// of nil checks when rate limiting is disabled.
type Unlimited struct{}

// Allow always allows.
func (Unlimited) Allow(string) Decision { return Decision{Allowed: true} }

// Close does nothing.
func (Unlimited) Close() error { return nil }

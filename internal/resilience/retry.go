package resilience

import (
	"errors"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

// RetryTransport retries transient failures when calling an upstream service.
//
// It deliberately retries very little:
//
//   - Only safe methods. Replaying a POST could create two servers or send a
//     message twice, and the gateway cannot know whether the first attempt
//     reached the upstream.
//   - Only transport errors. A 500 is the upstream answering, which means it is
//     a bug to surface, not a blip to paper over.
//   - Never a protocol upgrade. A WebSocket handshake hijacks the connection
//     and cannot be replayed.
type RetryTransport struct {
	// Base is the transport that performs the actual call.
	Base http.RoundTripper
	// MaxAttempts is the total number of attempts, retries included. Values
	// below 2 disable retrying.
	MaxAttempts int
	// BaseDelay is the first backoff step; it doubles on each retry.
	BaseDelay time.Duration
}

// RoundTrip performs the request, retrying transient transport failures.
func (t *RetryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}

	attempts := t.MaxAttempts
	if attempts < 1 || !retryable(request) {
		attempts = 1
	}

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		response, err := base.RoundTrip(request)
		if err == nil {
			return response, nil
		}
		lastErr = err

		// The caller gave up or the deadline passed: retrying cannot help.
		if request.Context().Err() != nil {
			return nil, err
		}
		if attempt == attempts {
			break
		}

		select {
		case <-time.After(t.backoff(attempt)):
		case <-request.Context().Done():
			return nil, errors.Join(err, request.Context().Err())
		}
	}
	return nil, lastErr
}

// backoff returns the delay before the given attempt's retry: an exponential
// step with full jitter, so simultaneous clients do not retry in lockstep and
// hit a recovering upstream all at once.
func (t *RetryTransport) backoff(attempt int) time.Duration {
	base := t.BaseDelay
	if base <= 0 {
		base = 50 * time.Millisecond
	}

	step := base << (attempt - 1)

	// The jitter exists to stop simultaneous clients from retrying in lockstep
	// against a recovering upstream. It protects no secret and defends against
	// no adversary: an attacker who could predict the delay would learn only
	// when this gateway retries an internal call. A cryptographic source would
	// cost a syscall per retry and buy nothing.
	// #nosec G404 -- non-cryptographic jitter; the value guards no secret
	return step/2 + time.Duration(rand.Int64N(int64(step/2)+1))
}

// retryable reports whether replaying the request is safe.
func retryable(request *http.Request) bool {
	if strings.EqualFold(request.Header.Get("Connection"), "Upgrade") ||
		request.Header.Get("Upgrade") != "" {
		return false
	}

	switch request.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

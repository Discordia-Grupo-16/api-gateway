package resilience

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// at returns a breaker whose clock the test controls.
func at(opts Options, clock *time.Time) *Breaker {
	breaker := NewBreaker(opts)
	breaker.now = func() time.Time { return *clock }
	return breaker
}

func TestBreakerOpensAfterConsecutiveFailures(t *testing.T) {
	clock := time.Now()
	breaker := at(Options{FailureThreshold: 3, Cooldown: time.Minute}, &clock)

	for range 2 {
		if !breaker.Allow() {
			t.Fatal("the breaker opened before reaching the threshold")
		}
		breaker.Failure()
	}
	if breaker.State() != StateClosed {
		t.Fatalf("State() = %v, want closed below the threshold", breaker.State())
	}

	breaker.Allow()
	breaker.Failure()

	if breaker.State() != StateOpen {
		t.Fatalf("State() = %v, want open at the threshold", breaker.State())
	}
	if breaker.Allow() {
		t.Fatal("an open breaker let a call through, want it to fail fast")
	}
}

func TestSuccessResetsTheFailureCount(t *testing.T) {
	clock := time.Now()
	breaker := at(Options{FailureThreshold: 2, Cooldown: time.Minute}, &clock)

	breaker.Failure()
	breaker.Success()
	breaker.Failure()

	if breaker.State() != StateClosed {
		t.Fatalf("State() = %v, want closed: a success in between must clear the streak", breaker.State())
	}
}

func TestBreakerProbesAfterTheCooldownAndClosesOnSuccess(t *testing.T) {
	clock := time.Now()
	breaker := at(Options{FailureThreshold: 1, Cooldown: 30 * time.Second}, &clock)

	breaker.Failure()
	if breaker.Allow() {
		t.Fatal("the breaker allowed a call during its cooldown")
	}

	clock = clock.Add(31 * time.Second)

	if !breaker.Allow() {
		t.Fatal("the breaker did not probe once the cooldown elapsed")
	}
	if breaker.State() != StateHalfOpen {
		t.Fatalf("State() = %v, want half-open", breaker.State())
	}
	if breaker.Allow() {
		t.Fatal("a half-open breaker allowed a second concurrent probe")
	}

	breaker.Success()

	if breaker.State() != StateClosed {
		t.Fatalf("State() = %v, want closed after a successful probe", breaker.State())
	}
}

func TestFailedProbeReopensTheBreaker(t *testing.T) {
	clock := time.Now()
	breaker := at(Options{FailureThreshold: 1, Cooldown: 30 * time.Second}, &clock)

	breaker.Failure()
	clock = clock.Add(31 * time.Second)
	breaker.Allow()
	breaker.Failure()

	if breaker.State() != StateOpen {
		t.Fatalf("State() = %v, want open again: the upstream is still down", breaker.State())
	}
	if breaker.Allow() {
		t.Fatal("the cooldown did not restart after the failed probe")
	}
}

func TestStateNames(t *testing.T) {
	for state, want := range map[State]string{StateClosed: "closed", StateOpen: "open", StateHalfOpen: "half-open"} {
		if got := state.String(); got != want {
			t.Errorf("State(%d).String() = %q, want %q", state, got, want)
		}
	}
}

// flakyTransport fails a fixed number of times before succeeding.
type flakyTransport struct {
	failures int32
	attempts atomic.Int32
}

func (f *flakyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	if f.attempts.Add(1) <= f.failures {
		return nil, errors.New("connection refused")
	}
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func TestRetryRecoversATransientFailureOnASafeMethod(t *testing.T) {
	transport := &flakyTransport{failures: 2}
	client := &RetryTransport{Base: transport, MaxAttempts: 3, BaseDelay: time.Millisecond}

	response, err := client.RoundTrip(httptest.NewRequest(http.MethodGet, "/channels", nil))
	if err != nil {
		t.Fatalf("RoundTrip() = %v, want the retry to recover", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", response.StatusCode)
	}
	if got := transport.attempts.Load(); got != 3 {
		t.Errorf("attempts = %d, want 3", got)
	}
}

func TestRetryDoesNotReplayUnsafeMethods(t *testing.T) {
	transport := &flakyTransport{failures: 2}
	client := &RetryTransport{Base: transport, MaxAttempts: 3, BaseDelay: time.Millisecond}

	if _, err := client.RoundTrip(httptest.NewRequest(http.MethodPost, "/servers", nil)); err == nil {
		t.Fatal("RoundTrip() = nil, want the failure surfaced")
	}
	if got := transport.attempts.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1: replaying a POST could create the resource twice", got)
	}
}

func TestRetryDoesNotReplayProtocolUpgrades(t *testing.T) {
	transport := &flakyTransport{failures: 2}
	client := &RetryTransport{Base: transport, MaxAttempts: 3, BaseDelay: time.Millisecond}

	request := httptest.NewRequest(http.MethodGet, "/channels/7/ws", nil)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")

	if _, err := client.RoundTrip(request); err == nil {
		t.Fatal("RoundTrip() = nil, want the failure surfaced")
	}
	if got := transport.attempts.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1: a hijacked connection cannot be replayed", got)
	}
}

func TestRetryGivesUpWhenTheCallerCancels(t *testing.T) {
	transport := &flakyTransport{failures: 10}
	client := &RetryTransport{Base: transport, MaxAttempts: 5, BaseDelay: time.Millisecond}

	request := httptest.NewRequest(http.MethodGet, "/channels", nil)
	ctx, cancel := contextWithImmediateCancel()
	defer cancel()

	if _, err := client.RoundTrip(request.WithContext(ctx)); err == nil {
		t.Fatal("RoundTrip() = nil, want the cancellation surfaced")
	}
	if got := transport.attempts.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1: a cancelled request must not be retried", got)
	}
}

func TestBackoffGrowsAndStaysWithinBounds(t *testing.T) {
	client := &RetryTransport{BaseDelay: 100 * time.Millisecond}

	for attempt := 1; attempt <= 4; attempt++ {
		step := time.Duration(100*(1<<(attempt-1))) * time.Millisecond
		delay := client.backoff(attempt)

		if delay < step/2 || delay > step {
			t.Errorf("backoff(%d) = %v, want it jittered within [%v, %v]", attempt, delay, step/2, step)
		}
	}
}

func TestRetryDefaultsToTheSharedTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer server.Close()

	client := &RetryTransport{}
	request, err := http.NewRequest(http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}

	response, err := client.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip() = %v, want it to fall back on the default transport", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusTeapot {
		t.Errorf("status = %d, want 418", response.StatusCode)
	}
}

func TestRetryableRejectsUpgradeVariants(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Connection", strings.ToLower("upgrade"))

	if retryable(request) {
		t.Error("retryable() = true for a lower-cased Connection: upgrade header")
	}
}

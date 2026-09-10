package ratelimit

import (
	"testing"
	"time"
)

// at returns a limiter whose clock the test controls.
func at(rule Rule, clock *time.Time) *Memory {
	limiter := NewMemory(rule)
	limiter.now = func() time.Time { return *clock }
	return limiter
}

func TestAllowSpendsTheAllowanceThenRefuses(t *testing.T) {
	clock := time.Now()
	limiter := at(Rule{Requests: 3, Window: time.Minute}, &clock)
	defer limiter.Close()

	for attempt := 1; attempt <= 3; attempt++ {
		decision := limiter.Allow("ip:1.2.3.4")
		if !decision.Allowed {
			t.Fatalf("attempt %d was refused, want it allowed", attempt)
		}
		if decision.Limit != 3 {
			t.Errorf("Limit = %d, want 3", decision.Limit)
		}
	}

	decision := limiter.Allow("ip:1.2.3.4")
	if decision.Allowed {
		t.Fatal("the fourth attempt was allowed, want it refused")
	}
	if decision.Remaining != 0 {
		t.Errorf("Remaining = %d, want 0", decision.Remaining)
	}
	if decision.RetryAfter <= 0 {
		t.Error("RetryAfter = 0, want the time until a token is back")
	}
}

func TestAllowanceRefillsOverTime(t *testing.T) {
	clock := time.Now()
	limiter := at(Rule{Requests: 60, Window: time.Minute}, &clock)
	defer limiter.Close()

	for range 60 {
		limiter.Allow("ip:1.2.3.4")
	}
	if limiter.Allow("ip:1.2.3.4").Allowed {
		t.Fatal("the bucket was not exhausted")
	}

	// One token per second at 60 requests per minute.
	clock = clock.Add(2 * time.Second)

	if !limiter.Allow("ip:1.2.3.4").Allowed {
		t.Fatal("the bucket did not refill as time passed")
	}
}

func TestCallersAreLimitedIndependently(t *testing.T) {
	clock := time.Now()
	limiter := at(Rule{Requests: 1, Window: time.Minute}, &clock)
	defer limiter.Close()

	limiter.Allow("user:alice")

	if !limiter.Allow("user:bob").Allowed {
		t.Fatal("bob was refused because alice spent her allowance")
	}
}

func TestBurstAllowsBackToBackRequestsAboveTheRate(t *testing.T) {
	clock := time.Now()
	limiter := at(Rule{Requests: 1, Window: time.Minute, Burst: 5}, &clock)
	defer limiter.Close()

	for attempt := 1; attempt <= 5; attempt++ {
		if !limiter.Allow("ip:1.2.3.4").Allowed {
			t.Fatalf("attempt %d was refused, want the burst absorbed", attempt)
		}
	}
	if limiter.Allow("ip:1.2.3.4").Allowed {
		t.Fatal("the burst was exceeded but the request was allowed")
	}
}

func TestZeroRuleImposesNoLimit(t *testing.T) {
	limiter := NewMemory(Rule{})
	defer limiter.Close()

	for range 100 {
		if !limiter.Allow("ip:1.2.3.4").Allowed {
			t.Fatal("a rule with no requests configured must not limit anything")
		}
	}
}

func TestUnlimitedAllowsEverything(t *testing.T) {
	limiter := Unlimited{}
	defer limiter.Close()

	if !limiter.Allow("anyone").Allowed {
		t.Fatal("Unlimited refused a request")
	}
}

func TestIdleBucketsAreEvicted(t *testing.T) {
	clock := time.Now()
	limiter := at(Rule{Requests: 1, Window: time.Millisecond}, &clock)
	defer limiter.Close()

	limiter.Allow("ip:1.2.3.4")

	clock = clock.Add(time.Hour)
	limiter.collectIdleOnce(time.Minute)

	limiter.mu.Lock()
	remaining := len(limiter.buckets)
	limiter.mu.Unlock()

	if remaining != 0 {
		t.Errorf("buckets remaining = %d, want the idle one evicted so memory does not grow per caller", remaining)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	limiter := NewMemory(Rule{Requests: 1, Window: time.Minute})

	if err := limiter.Close(); err != nil {
		t.Fatalf("Close() = %v, want no error", err)
	}
	if err := limiter.Close(); err != nil {
		t.Fatalf("second Close() = %v, want no error", err)
	}
}

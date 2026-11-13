package auth

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
)

// memoryKV is a ticketKV with Redis semantics: Take is atomic and a missing
// key is reported as errKeyNotFound.
type memoryKV struct {
	mu      sync.Mutex
	values  map[string][]byte
	ttls    map[string]time.Duration
	putErr  error
	takeErr error
}

func newMemoryKV() *memoryKV {
	return &memoryKV{values: map[string][]byte{}, ttls: map[string]time.Duration{}}
}

func (m *memoryKV) Put(_ context.Context, key string, value []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.putErr != nil {
		return m.putErr
	}
	m.values[key] = value
	m.ttls[key] = ttl
	return nil
}

func (m *memoryKV) Take(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.takeErr != nil {
		return nil, m.takeErr
	}
	value, ok := m.values[key]
	if !ok {
		return nil, errKeyNotFound
	}
	delete(m.values, key)
	return value, nil
}

var someone = TicketIdentity{UserID: "user-42", Role: "member", JTI: "jti-1"}

func TestIssuedTicketRedeemsToTheSameIdentity(t *testing.T) {
	store := newTicketStore(newMemoryKV())

	ticket, err := store.Issue(context.Background(), someone)
	if err != nil {
		t.Fatalf("Issue() = %v, want no error", err)
	}
	got, err := store.Redeem(context.Background(), ticket)
	if err != nil {
		t.Fatalf("Redeem() = %v, want no error", err)
	}
	if got != someone {
		t.Errorf("Redeem() = %+v, want %+v", got, someone)
	}
}

func TestTicketCanOnlyBeRedeemedOnce(t *testing.T) {
	store := newTicketStore(newMemoryKV())
	ticket, _ := store.Issue(context.Background(), someone)

	if _, err := store.Redeem(context.Background(), ticket); err != nil {
		t.Fatalf("first Redeem() = %v, want no error", err)
	}
	if _, err := store.Redeem(context.Background(), ticket); !errors.Is(err, ErrTicketInvalid) {
		t.Errorf("second Redeem() = %v, want ErrTicketInvalid", err)
	}
}

func TestTicketsAreUnique(t *testing.T) {
	store := newTicketStore(newMemoryKV())

	seen := map[string]bool{}
	for range 100 {
		ticket, err := store.Issue(context.Background(), someone)
		if err != nil {
			t.Fatalf("Issue() = %v, want no error", err)
		}
		if seen[ticket] {
			t.Fatalf("ticket %q was issued twice", ticket)
		}
		seen[ticket] = true
	}
}

// Redis must never hold a ticket someone could still redeem: the key is the
// hash, the payload carries no secret, and the lifetime is the documented one.
func TestStoredTicketIsHashedAndShortLived(t *testing.T) {
	kv := newMemoryKV()
	store := newTicketStore(kv)

	ticket, err := store.Issue(context.Background(), someone)
	if err != nil {
		t.Fatalf("Issue() = %v, want no error", err)
	}

	if len(kv.values) != 1 {
		t.Fatalf("stored %d entries, want 1", len(kv.values))
	}
	for key, value := range kv.values {
		if !strings.HasPrefix(key, "wsticket:") {
			t.Errorf("key = %q, want the wsticket: prefix", key)
		}
		if strings.Contains(key, ticket) || strings.Contains(string(value), ticket) {
			t.Error("the plain ticket was stored; only its hash may be")
		}
		if kv.ttls[key] != 30*time.Second {
			t.Errorf("ttl = %s, want 30s", kv.ttls[key])
		}
	}
}

func TestRedeemRejectsUnknownAndEmptyTickets(t *testing.T) {
	store := newTicketStore(newMemoryKV())

	for _, ticket := range []string{"", "never-issued"} {
		if _, err := store.Redeem(context.Background(), ticket); !errors.Is(err, ErrTicketInvalid) {
			t.Errorf("Redeem(%q) = %v, want ErrTicketInvalid", ticket, err)
		}
	}
}

func TestRedeemTreatsACorruptEntryAsInvalid(t *testing.T) {
	kv := newMemoryKV()
	kv.values[ticketKey("bad")] = []byte("{not json")
	kv.values[ticketKey("blank")] = []byte(`{"role":"member"}`)
	store := newTicketStore(kv)

	for _, ticket := range []string{"bad", "blank"} {
		if _, err := store.Redeem(context.Background(), ticket); !errors.Is(err, ErrTicketInvalid) {
			t.Errorf("Redeem(%q) = %v, want ErrTicketInvalid", ticket, err)
		}
	}
}

// An unreachable Redis is not an invalid ticket: the caller must be able to
// tell "try again" from "you are not allowed".
func TestStoreFailuresAreNotReportedAsInvalidTickets(t *testing.T) {
	down := errors.New("connection refused")
	kv := newMemoryKV()
	kv.putErr, kv.takeErr = down, down
	store := newTicketStore(kv)

	if _, err := store.Issue(context.Background(), someone); !errors.Is(err, down) {
		t.Errorf("Issue() = %v, want the store error", err)
	}
	if _, err := store.Redeem(context.Background(), "x"); !errors.Is(err, down) || errors.Is(err, ErrTicketInvalid) {
		t.Errorf("Redeem() = %v, want the store error and not ErrTicketInvalid", err)
	}
}

func TestCloseWithoutAPoolIsANoop(t *testing.T) {
	if err := newTicketStore(newMemoryKV()).Close(); err != nil {
		t.Errorf("Close() = %v, want no error", err)
	}
}

// TestRedisTicketStoreAgainstARealRedis exercises the GETDEL and the TTL for
// real. It runs only when TEST_REDIS_ADDR points at a Redis (host:port), so CI
// without one still passes.
func TestRedisTicketStoreAgainstARealRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR not set")
	}
	host, port, _ := strings.Cut(addr, ":")
	store := NewRedisTicketStore(config.Redis{Host: host, Port: port})
	t.Cleanup(func() { _ = store.Close() })

	ticket, err := store.Issue(context.Background(), someone)
	if err != nil {
		t.Skipf("Redis at %s is not reachable: %v", addr, err)
	}

	got, err := store.Redeem(context.Background(), ticket)
	if err != nil || got != someone {
		t.Fatalf("Redeem() = %+v, %v, want %+v", got, err, someone)
	}
	if _, err := store.Redeem(context.Background(), ticket); !errors.Is(err, ErrTicketInvalid) {
		t.Errorf("second Redeem() = %v, want ErrTicketInvalid", err)
	}
}

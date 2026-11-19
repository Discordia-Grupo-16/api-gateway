package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/redis/go-redis/v9"
)

// TicketTTL is how long an issued ticket can be redeemed. It only has to cover
// the round trip between asking for the ticket and opening the socket, so a
// ticket that leaks into a log is worthless a few seconds later.
const TicketTTL = 30 * time.Second

// QueryTicketParam carries the ticket on the WebSocket handshake, where the
// browser cannot set an Authorization header.
const QueryTicketParam = "ticket"

// ticketKeyPrefix namespaces the tickets inside the Redis shared with the
// revocation blacklist.
const ticketKeyPrefix = "wsticket:"

// ErrTicketInvalid means the ticket is unknown, expired or already redeemed.
// The three cases are deliberately indistinguishable to the caller.
var ErrTicketInvalid = errors.New("ticket is invalid, expired or already used")

// TicketIdentity is what a ticket stands for: the verified caller at the time
// it was issued, plus the jti of the access token, so the handshake can check
// that the session was not revoked in the meantime.
type TicketIdentity struct {
	UserID string `json:"userId"`
	Role   string `json:"role,omitempty"`
	JTI    string `json:"jti,omitempty"`
}

// TicketStore issues and redeems one-use WebSocket tickets.
//
// The interface keeps the middleware and the handler testable without Redis.
type TicketStore interface {
	// Issue stores the identity under a new random ticket that lives TicketTTL.
	Issue(ctx context.Context, identity TicketIdentity) (string, error)
	// Redeem consumes the ticket. It returns ErrTicketInvalid when the ticket
	// is unknown, expired or was already redeemed; any other error means the
	// store could not be reached.
	Redeem(ctx context.Context, ticket string) (TicketIdentity, error)
}

// ticketKV is the slice of Redis the store needs. Both operations have to be
// atomic across gateway instances, which is what makes a ticket single use.
type ticketKV interface {
	// Put stores value under key for ttl.
	Put(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Take returns the value under key and deletes it in the same step. A
	// missing key is reported as errKeyNotFound.
	Take(ctx context.Context, key string) ([]byte, error)
}

var errKeyNotFound = errors.New("key not found")

// RedisTicketStore keeps the tickets in the Redis the gateway already uses for
// revocation, so a ticket issued by one instance can be redeemed on another.
type RedisTicketStore struct {
	kv ticketKV
	// closer releases the Redis pool; nil for stores built over a fake.
	closer func() error
}

// NewRedisTicketStore connects to the Redis described by cfg.
//
// The caller is responsible for calling Close when the store is no longer
// needed.
func NewRedisTicketStore(cfg config.Redis) *RedisTicketStore {
	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Addr(),
		Password: cfg.Password,
		DB:       cfg.DB,
	})
	return &RedisTicketStore{kv: redisKV{client: client}, closer: client.Close}
}

// newTicketStore builds a store over any key-value backend.
func newTicketStore(kv ticketKV) *RedisTicketStore {
	return &RedisTicketStore{kv: kv}
}

// Issue creates a 256-bit random ticket. Only its SHA-256 is stored, so a read
// of Redis does not give anyone a ticket they could still redeem.
func (s *RedisTicketStore) Issue(ctx context.Context, identity TicketIdentity) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating a ticket: %w", err)
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)

	payload, err := json.Marshal(identity)
	if err != nil {
		return "", fmt.Errorf("encoding the ticket identity: %w", err)
	}
	if err := s.kv.Put(ctx, ticketKey(ticket), payload, TicketTTL); err != nil {
		return "", fmt.Errorf("storing the ticket: %w", err)
	}
	return ticket, nil
}

// Redeem consumes a ticket. The read and the delete are one atomic GETDEL, so
// two concurrent handshakes with the same ticket cannot both succeed.
func (s *RedisTicketStore) Redeem(ctx context.Context, ticket string) (TicketIdentity, error) {
	if ticket == "" {
		return TicketIdentity{}, ErrTicketInvalid
	}

	payload, err := s.kv.Take(ctx, ticketKey(ticket))
	if errors.Is(err, errKeyNotFound) {
		return TicketIdentity{}, ErrTicketInvalid
	}
	if err != nil {
		return TicketIdentity{}, fmt.Errorf("redeeming the ticket: %w", err)
	}

	var identity TicketIdentity
	if err := json.Unmarshal(payload, &identity); err != nil || identity.UserID == "" {
		// Nothing but Issue writes under this prefix, so this is corruption.
		// The ticket is already consumed; the client just asks for another.
		return TicketIdentity{}, ErrTicketInvalid
	}
	return identity, nil
}

// Close releases the underlying connection pool.
func (s *RedisTicketStore) Close() error {
	if s.closer == nil {
		return nil
	}
	return s.closer()
}

// ticketKey hashes the ticket so the secret itself never sits in Redis.
func ticketKey(ticket string) string {
	sum := sha256.Sum256([]byte(ticket))
	return ticketKeyPrefix + hex.EncodeToString(sum[:])
}

// redisKV adapts a go-redis client to ticketKV.
type redisKV struct {
	client *redis.Client
}

func (k redisKV) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return k.client.Set(ctx, key, value, ttl).Err()
}

func (k redisKV) Take(ctx context.Context, key string) ([]byte, error) {
	value, err := k.client.GetDel(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, errKeyNotFound
	}
	return value, err
}

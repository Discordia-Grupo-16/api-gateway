package auth

import (
	"context"
	"fmt"

	"github.com/Discordia-Grupo-16/api-gateway/internal/config"
	"github.com/redis/go-redis/v9"
)

// keyPrefix is the Redis key namespace shared with `identity`.
// Identity writes "revoked:<jti>" on logout; the gateway reads it here.
const keyPrefix = "revoked:"

// RevocationChecker reports whether a token has been revoked.
//
// The interface exists so the middleware stays testable without a live Redis.
type RevocationChecker interface {
	// IsRevoked returns true when the given JTI has been blacklisted.
	// An error means the revocation status is unknown (e.g. Redis is down).
	IsRevoked(ctx context.Context, jti string) (bool, error)

	// Ping checks whether the backing store is reachable.
	Ping(ctx context.Context) error
}

// RedisChecker checks the revocation blacklist stored in a shared Redis
// instance.
type RedisChecker struct {
	client *redis.Client
}

// NewRedisChecker connects to the Redis described by cfg.
//
// The caller is responsible for calling Close when the checker is no longer
// needed.
func NewRedisChecker(cfg config.Redis) *RedisChecker {
	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Addr(),
		Password: cfg.Password,
		DB:       cfg.DB,
	})
	return &RedisChecker{client: client}
}

// IsRevoked returns true when the JTI has been blacklisted by `identity`.
func (r *RedisChecker) IsRevoked(ctx context.Context, jti string) (bool, error) {
	n, err := r.client.Exists(ctx, keyPrefix+jti).Result()
	if err != nil {
		return false, fmt.Errorf("checking revocation for jti %q: %w", jti, err)
	}
	return n > 0, nil
}

// Ping checks connectivity to the Redis instance.
func (r *RedisChecker) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

// Close releases the underlying connection pool.
func (r *RedisChecker) Close() error {
	return r.client.Close()
}

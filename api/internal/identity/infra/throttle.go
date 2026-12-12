package infra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"enclave/api/internal/identity/app"
	"enclave/api/internal/identity/domain"
)

// LoginThrottle counts failed logins in Redis with fixed windows: the first failure creates a
// counter that expires after domain.FailureWindow, later failures only increment it.
type LoginThrottle struct {
	client *goredis.Client
}

// NewLoginThrottle returns a LoginThrottle backed by client.
func NewLoginThrottle(client *goredis.Client) *LoginThrottle {
	return &LoginThrottle{client: client}
}

// accountKey counts failures for one address from one client. The address is hashed: Redis
// keys show up in monitoring and dumps, and an e-mail address is personal data.
func accountKey(key app.LoginKey) string {
	sum := sha256.Sum256([]byte(key.Email + "\x00" + key.ClientIP))
	return "auth:login-failures:account:" + hex.EncodeToString(sum[:16])
}

// clientKey counts failures from one client address, across every account it tries.
func clientKey(key app.LoginKey) string {
	return "auth:login-failures:client:" + key.ClientIP
}

// RetryAfter returns how long the longer of the two blocks still lasts, or zero when the client
// is under both limits.
func (t *LoginThrottle) RetryAfter(ctx context.Context, key app.LoginKey) (time.Duration, error) {
	pipe := t.client.Pipeline()
	account := pipe.Get(ctx, accountKey(key))
	accountTTL := pipe.PTTL(ctx, accountKey(key))
	client := pipe.Get(ctx, clientKey(key))
	clientTTL := pipe.PTTL(ctx, clientKey(key))
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, goredis.Nil) {
		return 0, fmt.Errorf("read login failures: %w", err)
	}
	var wait time.Duration
	if count, _ := account.Int(); count >= domain.MaxFailuresPerAccount {
		wait = max(wait, accountTTL.Val())
	}
	if count, _ := client.Int(); count >= domain.MaxFailuresPerClient {
		wait = max(wait, clientTTL.Val())
	}
	return wait, nil
}

// RecordFailure adds one failure to both counters. EXPIRE NX sets the window only on the first
// failure, so failing again does not extend the block.
func (t *LoginThrottle) RecordFailure(ctx context.Context, key app.LoginKey) error {
	pipe := t.client.TxPipeline()
	for _, k := range []string{accountKey(key), clientKey(key)} {
		pipe.Incr(ctx, k)
		pipe.ExpireNX(ctx, k, domain.FailureWindow)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("record login failure: %w", err)
	}
	return nil
}

// ClearFailures forgets the account's failures from this client. The client's own counter stays:
// one correct password must not reset a guesser trying many accounts.
func (t *LoginThrottle) ClearFailures(ctx context.Context, key app.LoginKey) error {
	if err := t.client.Del(ctx, accountKey(key)).Err(); err != nil {
		return fmt.Errorf("clear login failures: %w", err)
	}
	return nil
}

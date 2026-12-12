package infra

import (
	"crypto/rand"
	"fmt"
	"testing"

	"enclave/api/internal/identity/app"
	"enclave/api/internal/identity/domain"
	"enclave/internal/platform/testenv"
)

func TestLoginThrottle(t *testing.T) {
	throttle := NewLoginThrottle(testenv.Redis(t))
	ctx := t.Context()
	// A client address unique to this run (documentation range, RFC 5737), so runs never
	// share counters.
	clientIP := "203.0.113.1-" + rand.Text()[:10]
	key := func(email string) app.LoginKey { return app.LoginKey{Email: email, ClientIP: clientIP} }

	t.Run("a fresh client is allowed", func(t *testing.T) {
		wait, err := throttle.RetryAfter(ctx, key("a@example.com"))
		if err != nil || wait != 0 {
			t.Fatalf("RetryAfter = %v, %v; want 0, nil", wait, err)
		}
	})

	t.Run("the account limit blocks for the rest of the window", func(t *testing.T) {
		for range domain.MaxFailuresPerAccount {
			if err := throttle.RecordFailure(ctx, key("a@example.com")); err != nil {
				t.Fatal(err)
			}
		}
		wait, err := throttle.RetryAfter(ctx, key("a@example.com"))
		if err != nil || wait <= 0 || wait > domain.FailureWindow {
			t.Fatalf("RetryAfter = %v, %v; want within the window", wait, err)
		}
		if err := throttle.ClearFailures(ctx, key("a@example.com")); err != nil {
			t.Fatal(err)
		}
		if wait, _ := throttle.RetryAfter(ctx, key("a@example.com")); wait != 0 {
			t.Fatalf("after ClearFailures RetryAfter = %v, want 0", wait)
		}
	})

	t.Run("the client limit blocks every account from that client", func(t *testing.T) {
		// MaxFailuresPerAccount failures were already counted for this client above.
		for i := domain.MaxFailuresPerAccount; i < domain.MaxFailuresPerClient; i++ {
			if err := throttle.RecordFailure(ctx, key(fmt.Sprintf("user%d@example.com", i))); err != nil {
				t.Fatal(err)
			}
		}
		wait, err := throttle.RetryAfter(ctx, key("someone-new@example.com"))
		if err != nil || wait <= 0 {
			t.Fatalf("RetryAfter = %v, %v; want blocked", wait, err)
		}
		other := app.LoginKey{Email: "someone-new@example.com", ClientIP: clientIP + "-other"}
		if wait, _ := throttle.RetryAfter(ctx, other); wait != 0 {
			t.Fatalf("another client RetryAfter = %v, want 0", wait)
		}
	})
}

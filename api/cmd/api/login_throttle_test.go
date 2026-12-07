package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"enclave/internal/platform/testenv"
)

// clientFailuresKey is the per-client failure counter every test request shares, since they
// all come from 127.0.0.1 (see identity/infra/throttle.go).
const clientFailuresKey = "auth:login-failures:client:127.0.0.1"

func TestLoginThrottling(t *testing.T) {
	env := newTestEnv(t)
	// Earlier test runs within the window must not push this client over its own limit.
	redisClient := testenv.Redis(t)
	redisClient.Del(t.Context(), clientFailuresKey)
	t.Cleanup(func() { redisClient.Del(t.Context(), clientFailuresKey) })

	bob := env.newUser(t, "Bob")
	carol := env.newUser(t, "Carol")

	t.Run("five wrong passwords block the account from this client", func(t *testing.T) {
		for i := range 5 {
			status, body, _ := env.login(t, bob.Email, "wrong password!")
			wantStatus(t, "wrong password "+strconv.Itoa(i+1), status, http.StatusUnauthorized, body)
		}
		status, body, header := env.login(t, bob.Email, testPassword)
		wantStatus(t, "correct password while blocked", status, http.StatusTooManyRequests, body)
		if errorCode(body) != "too_many_attempts" {
			t.Fatalf("code = %s, want too_many_attempts", errorCode(body))
		}
		wait, err := strconv.Atoi(header.Get("Retry-After"))
		if err != nil || wait < 1 || wait > 15*60 {
			t.Fatalf("Retry-After = %q, want 1..900 seconds", header.Get("Retry-After"))
		}
	})

	t.Run("other accounts from the same client are not blocked", func(t *testing.T) {
		status, body, _ := env.login(t, carol.Email, testPassword)
		wantStatus(t, "carol login", status, http.StatusOK, body)
	})

	t.Run("a successful login resets the account's failures", func(t *testing.T) {
		for round := range 2 {
			for range 4 {
				status, body, _ := env.login(t, carol.Email, "wrong password!")
				wantStatus(t, "carol wrong password", status, http.StatusUnauthorized, body)
			}
			status, body, _ := env.login(t, carol.Email, testPassword)
			wantStatus(t, "carol login round "+strconv.Itoa(round+1), status, http.StatusOK, body)
		}
	})

	t.Run("unknown addresses are counted like known ones", func(t *testing.T) {
		nobody := "nobody-" + strings.ToLower(rand.Text()[:10]) + "@example.com"
		for range 5 {
			status, body, _ := env.login(t, nobody, "wrong password!")
			wantStatus(t, "unknown address", status, http.StatusUnauthorized, body)
		}
		status, body, _ := env.login(t, nobody, "wrong password!")
		wantStatus(t, "unknown address blocked", status, http.StatusTooManyRequests, body)
	})
}

// login posts credentials without a cookie jar and returns the status, JSON body and headers.
func (env *testEnv) login(t *testing.T, email, password string) (int, map[string]any, http.Header) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"email": email, "password": password})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, env.server.URL+"/v1/auth/login", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var body map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode login response %q: %v", raw, err)
		}
	}
	return resp.StatusCode, body, resp.Header
}

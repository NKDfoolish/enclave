# Identity flows (accounts and login)

Accounts, login and how the Core API knows who is calling. Login state lives in signed JWTs plus
a Redis revocation list, not in Postgres ([ADR 0002](../adr/0002-jwt-authentication.md)).
Tables and keys: [users](../database.md#users), [Redis `auth:*`](../database.md#redis).
Index of all flows: [README.md](README.md).

- [5. Register](#5-register)
- [6. Login](#6-login)
- [7. Session on page load](#7-session-on-page-load)
- [8. Authenticated request](#8-authenticated-request)
- [9. Refresh tokens](#9-refresh-tokens)
- [10. Logout](#10-logout)

---

### 5. Register

`api/internal/identity/app/service.go` (`Register`). Registering does not log in; the UI calls
login right after.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: POST /v1/auth/register {email, display_name, password}
    API->>API: ReadJSON — JSON content type only, size limit, no unknown fields
    API->>API: normalise email, check name and password length
    alt invalid input
        API-->>B: 400 invalid_input
    end
    API->>API: hash password with argon2id + random 16-byte salt
    API->>PG: INSERT users
    alt email already registered (case-insensitive, citext)
        PG-->>API: unique violation
        API-->>B: 409 email_taken
    else
        API-->>B: 201 {id, email, display_name}
    end
```

### 6. Login

`identity/app/service.go` (`Login`), `identity/app/tokens.go`, `identity/infra/throttle.go`
(failed-login limits, [ADR 0016](../adr/0016-login-throttling.md)).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant R as Redis
    participant PG as Postgres

    B->>API: POST /v1/auth/login {email, password}
    API->>API: client = TCP peer address (X-Forwarded-For is not trusted)
    API->>R: GET + PTTL auth:login-failures:account:{sha256(email, client)} and :client:{client}
    alt account count >= 5 or client count >= 50
        API-->>B: 429 too_many_attempts, Retry-After = seconds left, "try again in N minutes"
        Note over API: The password is not checked, even a correct one
    end
    API->>PG: SELECT user by email
    alt unknown email
        API->>API: verify against a dummy hash — same timing as a real account
        API->>R: INCR both counters, EXPIRE NX 15 min
        API-->>B: 401 invalid_credentials
    else known email
        API->>API: argon2id verify (constant-time compare)
        alt wrong password
            API->>R: INCR both counters, EXPIRE NX 15 min
            API-->>B: 401 invalid_credentials (same response as unknown email)
        else correct
            API->>R: DEL the account counter (the client counter stays)
            API->>API: new login family fid
            API->>API: sign access JWT (15 min) and refresh JWT (7 days) with Ed25519
            API-->>B: 200 user + Set-Cookie enclave_access (Path=/) + enclave_refresh (Path=/v1/auth)
        end
    end
    Note over B,API: Both cookies are HttpOnly and SameSite=Lax. No database row is written: login state lives in the signed tokens.
    Note over API,R: Redis down: the login fails with 500 (fail closed)
```

### 7. Session on page load

`web/static/app.js` (`start`, `api`), `identity/transport/http.go` (`me`). The UI cannot read its
HttpOnly cookies, so it asks the API who is logged in.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser (app.js)
    participant API as Core API

    B->>B: read #accept=TOKEN from the address bar if present (flow 16)
    B->>API: GET /v1/me + cookies
    alt access token valid (flow 8)
        API-->>B: 200 {id, email} — taken from the token, no database read
        B->>B: show the workspaces view (flow 12), or the accept view if an invite is pending
    else 401
        B->>API: POST /v1/auth/refresh (flow 9), then GET /v1/me once more
        alt refresh worked
            API-->>B: 200 {id, email}
        else still 401
            B->>B: show the login / register forms
        end
    end
```

### 8. Authenticated request

`identity/transport/http.go` (`RequireAuth`), `workspace/app/service.go` (`membership`). Identity
comes from the token; permissions always come from Postgres.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant MW as RequireAuth
    participant R as Redis
    participant APP as Use case (workspace / document / chat)
    participant PG as Postgres

    B->>MW: request + Cookie enclave_access
    MW->>MW: verify JWT — EdDSA only, signature, issuer, audience, expiry, token_use=access
    MW->>R: EXISTS auth:revoked-family:fid
    alt bad token, or family revoked
        MW-->>B: 401 unauthenticated
    else Redis unreachable
        MW-->>B: 500 — fail closed, never trust an unchecked token
    else valid
        MW->>APP: ctx carries Principal{user, email}
        APP->>PG: caller's membership and role in this workspace
        alt not a member
            APP-->>B: 404 not_found — existence not revealed
        else role not allowed
            APP-->>B: 403 forbidden
        else allowed
            APP->>PG: SQL scoped by workspace_id
            APP-->>B: 2xx
        end
    end
```

### 9. Refresh tokens

`identity/app/service.go` (`Refresh`), `identity/infra/redis.go`. The UI calls this when any
request returns 401, then retries once.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant R as Redis

    B->>API: any request with an expired access token
    API-->>B: 401
    B->>API: POST /v1/auth/refresh + Cookie enclave_refresh (sent only to /v1/auth)
    API->>API: verify refresh JWT (token_use=refresh)
    API->>R: EXISTS auth:revoked-family:fid
    API->>R: SET auth:used-refresh:jti now NX GET (TTL = token's remaining life)
    alt first use of this refresh token
        API->>API: sign new access + refresh tokens, same fid
        API-->>B: 204 + new cookies
        B->>API: retry the original request
    else already used less than 10 s ago (two tabs racing)
        API-->>B: 409 refresh_conflict — cookies are already fresh, just retry
    else already used long ago (a copy is in use)
        API->>R: SET auth:revoked-family:fid (TTL 7 days)
        API-->>B: 401 + clear cookies — the whole login is revoked, the thief's too
    end
```

### 10. Logout

`identity/app/service.go` (`Logout`). Works even with an expired access token.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant R as Redis

    B->>API: POST /v1/auth/logout + cookies
    API->>API: read fid from the refresh token, else from the access token (signature checked, expiry ignored)
    opt a token of ours was found
        API->>R: SET auth:revoked-family:fid (TTL 7 days)
    end
    API-->>B: 204 + delete both cookies
    Note over API,R: Every token of that login, including stolen copies, is now rejected (flows 8 and 9).
```

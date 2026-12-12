# ADR 0016: Failed logins are throttled per account and client, in Redis

- Status: accepted
- Date: 2026-12-07

## Context

`POST /v1/auth/login` answered every attempt. Argon2id makes each guess cost about 50 ms of
server CPU, but nothing stopped a script from trying a password list against one account, or one
common password against many accounts (password spraying). OWASP's authentication guidance asks
for a limit on failed attempts that does not let an attacker lock real users out.

## Decision

1. **Two counters of failed logins, in Redis**, both in a fixed 15-minute window that starts at
   the first failure (`INCR`, then `EXPIRE NX` so later failures do not extend it):
   - `auth:login-failures:account:{hash}` — one e-mail address from one client address,
     limit **5**. The key is a SHA-256 of address and client, so no e-mail appears in Redis.
   - `auth:login-failures:client:{ip}` — every failure from one client address, limit **50**.
     This catches password spraying across many accounts.
2. **Checked before the password.** Over either limit, the API answers `429 too_many_attempts`
   with `Retry-After` (seconds until the counter expires) and "try again in N minutes", without
   loading the user or running argon2 — a blocked guesser costs the server one Redis round trip.
   Even the correct password is refused until the window ends; otherwise the 429 itself would
   tell the attacker which guess was right.
3. **Unknown addresses count like known ones**, so the limit does not reveal which accounts
   exist (the 401 was already identical; flow 6).
4. **A successful login clears the account counter**, not the client counter: one correct
   password must not reset a sprayer working through other accounts.
5. **Client address = the TCP peer** (`RemoteAddr`). `X-Forwarded-For` is ignored because any
   client can set it. Behind a reverse proxy every request would share the proxy's address, so a
   deployment there must take the address from the header *that proxy* sets, and only when the
   request comes from it: `API_TRUSTED_PROXIES` ([ADR 0018](0018-local-https.md)).
6. **Fail closed**: if Redis cannot be read, the login fails with 500, like token checks (§7.6).

Alternatives considered:

- **Lock the account after N failures** (the classic lockout). Simple, but anyone who knows a
  colleague's address can lock them out from anywhere. Keying by account *and* client limits the
  guesser without handing them that switch.
- **Exponential back-off per account** (each failure doubles the wait). Smoother for real users,
  same lock-out problem, and harder to explain in a message. A fixed window gives a clear
  "try again in N minutes".
- **Sliding window or token bucket** (as the gateway's rate limit, ADR 0010). More precise, but a
  failure counter does not need it: what matters is a hard ceiling per window, and `INCR` +
  `EXPIRE` is two commands anyone can read.
- **A CAPTCHA after a few failures.** Stops scripts better, but needs a third-party service and
  hurts accessibility; a later layer if attacks are seen.
- **Count in Postgres** (`failed_logins` column). Survives a Redis restart, but adds a write to
  every failure on the main database; losing the counters only resets a 15-minute window.

## Consequences

- A user who mistypes five times waits up to 15 minutes, or logs in from another network.
  Support can clear the key by hand (`DEL auth:login-failures:account:...`), which needs the hash.
- People behind one NAT share the client limit of 50 failures per 15 minutes; a busy office
  could reach it. The number is a constant in `identity/domain` and can be raised.
- A distributed attack (many IPs, one guess each) is not stopped; that needs breached-password
  checks and multi-factor login, which are out of scope.
- Flow: [6](../flows/identity.md#6-login).

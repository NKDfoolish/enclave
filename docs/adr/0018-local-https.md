# ADR 0018: Local HTTPS through Caddy, and trusting only known proxies

- Status: accepted
- Date: 2026-12-07

## Context

Locally the UI ran on plain `http://localhost:8080` with `API_SECURE_COOKIES=false`. Production
runs behind TLS, so several things were never exercised locally: `Secure` cookies, presigned
uploads to an `https` storage origin (CORS and the signed `Host`), the CSP with an `https`
`connect-src`, and — new with the failed-login limits (ADR 0016) — a reverse proxy between the
browser and the API, which hides the client's address.

## Decision

1. **Caddy in Docker Compose** (profile `https`, `make https`), configured by
   [https/Caddyfile](../../https/Caddyfile):
   - `https://localhost:8443` → the Core API on the host (`host.docker.internal:8080`);
   - `https://localhost:9443` → object storage, so presigned URLs can be `https` too. Caddy
     passes the `Host` header through unchanged; a SigV4 presigned URL signs the host the
     browser sends, so the storage must see the same `localhost:9443`.
2. **`local_certs`**: Caddy is its own certificate authority. It creates a root certificate once
   (in the `caddy-data` volume) and issues and renews a short-lived certificate for `localhost`.
   Browsers trust it only after the root is added to the system trust store; `make https-trust`
   copies it to `https/root.crt` (git-ignored) and prints the command, which needs the
   developer's password and is therefore left to them.
3. **`API_TRUSTED_PROXIES`** (comma-separated CIDRs or addresses, default empty): the
   `httpserver.TrustedProxies` middleware, first in the API's chain, replaces `RemoteAddr` with
   the client from `X-Forwarded-For` — but only when the TCP peer is a trusted proxy, and taking
   the right-most entry that is not itself a trusted proxy (entries further left were written by
   the client). Logs, traces and the login limits then see the client, not the proxy.
4. Plain `http://localhost:8080` keeps working; HTTPS mode is opt-in:
   `API_SECURE_COOKIES=true`, `OBJECTSTORE_PUBLIC_ENDPOINT=https://localhost:9443`,
   `API_TRUSTED_PROXIES=127.0.0.1`. The bucket's CORS rules list both origins.

Alternatives considered:

- **mkcert** (a local CA installed with one command, certificates mounted into a proxy). Fewer
  moving parts in the proxy, but one more tool to install; Caddy issues and renews by itself.
- **TLS in the Go server** (`ListenAndServeTLS`). No proxy, but production will terminate TLS in
  a load balancer, so the local setup would test the wrong shape — and object storage would
  still need its own TLS.
- **Trusting `X-Forwarded-For` from anyone** (what many frameworks' "real IP" helpers do). Then
  any client could choose its own address and walk around the per-client limits.
- **The PROXY protocol** (the proxy prepends the client address to the TCP stream). Cannot be
  spoofed by clients, but needs support on both sides; HTTP headers are what AWS ALB sends.

## Consequences

- Verified end to end over `https://localhost:8443` with Caddy's root as the only trusted CA:
  login sets `Secure` cookies, a presigned `PUT` through `:9443` is accepted, the document is
  indexed, the download redirect is fetched, and the bucket answers CORS for the https origin.
- With Colima (the Docker runtime used here), connections from a container to
  `host.docker.internal` reach the host as `127.0.0.1`, so `API_TRUSTED_PROXIES=127.0.0.1` is the local value. It also trusts
  any other local process that sets the header — acceptable on a laptop, never in production,
  where the value is the load balancer's subnet.
- No HSTS locally: it would pin `localhost` to HTTPS in the browser for every other project.
- Flow: [76](../flows/platform.md#76-https-through-caddy).

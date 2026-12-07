# TLS, certificates and reverse proxies (Caddy)

## 1. What it is

**TLS** encrypts a TCP connection and proves to the client that it talks to the server named in
the URL. **Caddy** is a web server and reverse proxy written in Go whose distinctive feature is
automatic HTTPS: it obtains, installs and renews certificates by itself — from Let's Encrypt
(ACME) for public names, or from its own local authority for `localhost`. Enclave uses it to
serve the UI and object storage over HTTPS locally ([ADR 0018](../../adr/0018-local-https.md)).

## 2. How it works inside

### 2.1 The handshake (TLS 1.3)

1. **ClientHello**: the browser sends supported ciphers, a key share (an ephemeral
   Diffie-Hellman public key) and the server name it wants (**SNI**: `localhost`).
2. **ServerHello**: the server picks a cipher and sends its own key share. Both sides now derive
   the same secret; everything after this is encrypted. Ephemeral keys give **forward secrecy**:
   stealing the server's private key later does not decrypt recorded traffic.
3. The server sends its **certificate chain** and a signature over the handshake made with the
   certificate's private key — proof it holds the key, not just a copy of the certificate.
4. The browser verifies the chain up to a **root it already trusts**, that the name matches,
   and that nothing expired. One round trip in all (TLS 1.2 needed two).

### 2.2 Certificates and authorities

A certificate binds a public key to names (`localhost`), signed by an issuer. Browsers ship with
about 150 trusted root authorities; a root signs intermediates, intermediates sign server
certificates. Trust is only ever *configured*: a root you add to the system store (as
`make https-trust` suggests) is trusted exactly like a public one — which is why the command
needs your password, and why a local root's private key must never leave the machine.

How the server certificate is obtained:

| Way | Who signs | Used for |
|---|---|---|
| ACME (Let's Encrypt, ZeroSSL) | public CA, after proving you control the domain (HTTP-01 or DNS-01 challenge) | public sites; Caddy does it automatically |
| Local CA (Caddy `local_certs`, mkcert) | a root created on your machine | `localhost`, internal names in development |
| Cloud CA (AWS Certificate Manager) | AWS, attached to a load balancer | production behind an ALB (Part 8) |
| Self-signed, no CA | the certificate itself | nothing you want a browser to trust |

Caddy's local certificates live 12 hours and are renewed in the background; short lifetimes
mean a leaked key is useless soon, the same reasoning behind Let's Encrypt's 90 days.

### 2.3 The reverse proxy

Caddy accepts the browser's TLS connection, then opens its own connection to the upstream
(`host.docker.internal:8080`). The API therefore sees **Caddy** as its peer. To tell the API who
the client was, Caddy adds headers: `X-Forwarded-For` (client address, appended to any value
already there), `X-Forwarded-Proto: https`, `X-Forwarded-Host`.

The trap: those headers are plain text that **any client** can send. A server that believes
`X-Forwarded-For` from everyone lets attackers pick their own address — and walk around
per-address limits such as the login throttle (ADR 0016). The rule Enclave follows
(`httpserver.TrustedProxies`): believe the header only when the TCP peer is a configured proxy,
and read it from the right, skipping trusted proxies; the first other entry is the client.
Entries further left were written by whoever sent the request and prove nothing.

### 2.4 Presigned URLs through a proxy

An S3 presigned URL carries a signature over the method, path, query, and the `Host` header.
If a proxy rewrote `Host` (to `objectstore:9000`), the storage would compute a different
signature and answer 403. Caddy forwards `Host` unchanged by default, so the URL signed for
`localhost:9443` verifies.

## 3. How Enclave uses it

- `https/Caddyfile`: two sites, `localhost:8443` → API, `localhost:9443` → object storage.
- `compose.yaml`: service `caddy`, profile `https`, certificates in the `caddy-data` volume.
- `API_TRUSTED_PROXIES=127.0.0.1` locally: with Colima, container → host connections arrive
  from `127.0.0.1` (check yours: fail a login through Caddy and look at the
  `auth:login-failures:client:*` key in Redis).
- HTTPS mode switches: `API_SECURE_COOKIES=true`, `OBJECTSTORE_PUBLIC_ENDPOINT=https://localhost:9443`.

## 4. Other features

- **Automatic HTTPS with ACME** for real domain names, including on-demand certificates.
- **HTTP/3 (QUIC)** enabled by default on public sites.
- **Caddyfile vs JSON config**: the Caddyfile is an adapter to the native JSON config, which the
  admin API (`:2019`) can change at runtime without restarts.
- `reverse_proxy` load balancing, health checks and retries; `file_server`; `encode gzip zstd`.
- **HSTS** (`Strict-Transport-Security`): tells browsers to use HTTPS only for a domain. Not
  set locally — it would stick to `localhost` for every project.

## 5. Alternatives

| Tool | Strength | Why not here |
|---|---|---|
| nginx | everywhere, very fast, huge ecosystem | certificates managed separately (certbot), config more verbose |
| Traefik | discovers Docker/Kubernetes services by labels | more moving parts for two static routes |
| Envoy | service-mesh grade, dynamic config by API | built for fleets, heavy to configure by hand |
| AWS ALB | managed TLS with ACM certificates | production only (Part 8) |
| mkcert + any proxy | one command trusts a local CA | one more tool; Caddy issues its own |

## 6. Operating it

- `make https` (start), `make https-trust` (export the root), `docker-compose logs caddy`.
- Inspect what a server presents: `openssl s_client -connect localhost:8443 -servername
  localhost -showcerts </dev/null`, or `curl -v --cacert https/root.crt https://localhost:8443/healthz`.
- A browser warning after `docker volume rm` of `caddy-data` means a new root was created:
  remove the old one from Keychain Access and trust the new one.

## 7. Pitfalls

- Trusting `X-Forwarded-For` from anywhere (section 2.3).
- Reading the **left-most** forwarded entry: that is the one the client controls.
- Rewriting `Host` in front of S3 (section 2.4).
- Mixed content: an https page may not call `http://` APIs (browsers exempt `localhost` only).
- `Secure` cookies on plain HTTP: browsers drop them (Chrome exempts `localhost`, tools like
  curl and httpx do not), which is why HTTPS mode is opt-in.

## 8. Questions to test yourself

1. Why does the server sign the handshake, and what would a stolen certificate (without its
   key) let an attacker do?
2. A request arrives from the load balancer with `X-Forwarded-For: 6.6.6.6, 203.0.113.9`.
   Which address is the client, and why not the other one?
3. What breaks if Caddy rewrote the `Host` header for `localhost:9443`, and what status code
   would the browser see?
4. Why is the local root certificate's private key as sensitive as a password manager's?

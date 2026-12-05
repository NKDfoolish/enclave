# gRPC and Protocol Buffers

## 1. What it is

**Protocol Buffers** (protobuf) is a language-neutral schema and binary encoding for
structured data. **gRPC** is a remote-procedure-call framework: you declare services and
methods in a `.proto` file, generate client and server code in each language, and call a remote
method like a local function, over HTTP/2. Enclave's Core API (Go) calls the RAG service
(Python) this way.

## 2. How it works inside

### 2.1 The protobuf wire format

A message is encoded as a sequence of **fields**, each prefixed by a **tag** =
`(field_number << 3) | wire_type`:

| Wire type | Used for | Encoding |
|---|---|---|
| 0 VARINT | `int32/64`, `uint`, `bool`, `enum` | 7 bits per byte, high bit = "more follows"; `sint` uses zig-zag so small negatives stay short |
| 1 I64 | `fixed64`, `double` | 8 bytes little-endian |
| 2 LEN | `string`, `bytes`, nested messages, packed repeated | a varint length, then the bytes |
| 5 I32 | `fixed32`, `float` | 4 bytes |

Field **names are not on the wire**, only numbers. Hence the evolution rules:

- **Never change or reuse a field number.** Mark removed ones `reserved`.
- Adding a field is safe. Old readers skip unknown fields (and keep them when re-encoding);
  new readers see the default (zero) value for missing fields.
- In proto3, scalar fields have no "absent" state unless declared `optional`: `0` and "not set"
  look the same.

`buf breaking` checks these rules against the previous version.

### 2.2 HTTP/2 underneath

- One TCP (and TLS) connection carries many concurrent **streams**, each a request/response.
  This is **multiplexing**: no head-of-line blocking between requests at the HTTP layer, and
  no new connection per call.
- Headers are compressed with **HPACK** (a shared table of headers already sent).
- **Flow control** per stream and per connection: a slow reader makes the sender wait instead
  of filling memory.
- A gRPC call is a `POST /package.Service/Method` with `content-type: application/grpc`.
  Messages are length-prefixed frames in the body, and the call's **status** comes back in HTTP
  **trailers** (`grpc-status`, `grpc-message`) after the last message. That is how a stream can
  fail after sending data.

### 2.3 Four kinds of calls

| Kind | Shape | In Enclave |
|---|---|---|
| Unary | one request → one response | `Ping`, `Search`, `DocumentText` |
| Server streaming | one request → many responses | `Answer`: sources, then text deltas, then done; relayed to the browser as SSE |
| Client streaming | many requests → one response | (uploading chunks) |
| Bidirectional | both stream independently | (chat, live transcription) |

### 2.4 Deadlines, cancellation, status codes, metadata

- **Deadlines**: the client sets one, and it travels as the `grpc-timeout` header. The server's
  context is cancelled when it passes, and if the server calls another service it should pass
  the remaining time on. The Core API gives `Ping` 2 s, `Search`/`DocumentText` 30 s and a whole
  streamed `Answer` 3 minutes (`api/internal/ragclient`); a test checks `DeadlineExceeded`.
- **Cancellation**: when the browser disconnects, the API cancels its context, gRPC sends
  `RST_STREAM`, the Python server sees the call cancelled, and it stops calling the model.
- **Status codes**: `OK`, `INVALID_ARGUMENT`, `NOT_FOUND`, `PERMISSION_DENIED`,
  `UNAUTHENTICATED`, `RESOURCE_EXHAUSTED`, `UNAVAILABLE` (retryable), `DEADLINE_EXCEEDED`,
  `INTERNAL`... They map cleanly to HTTP statuses at the edge.
- **Rich error model**: a status can carry typed **details** (`google.rpc.Status.details`, a list
  of `Any` messages, sent in the `grpc-status-details-bin` trailer). Standard ones include
  `RetryInfo` (how long to wait), `BadRequest` (which field is wrong), `QuotaFailure` and
  `ErrorInfo` (a machine-readable reason). Enclave's RAG service answers a rate-limited call
  with `RESOURCE_EXHAUSTED` plus `RetryInfo{retry_delay}` (`grpcio-status` in Python), and the
  Core API reads it with `status.FromError(err).Details()` and `errdetails.RetryInfo`
  (`ragclient.RetryDelay`) to send `429` + `Retry-After` to the browser
  ([ADR 0010](../../adr/0010-rate-limit-errors.md), flow 63).
- **Metadata**: key-value headers per call. Enclave sends `authorization: Bearer <service
  token>`, checked in Python with a constant-time comparison (`rag/transport/grpc_server.py`),
  and `x-request-id` for log correlation.

### 2.5 Connections and load balancing

A gRPC client keeps **long-lived** HTTP/2 connections. A plain TCP (L4) load balancer therefore
pins all of one client's calls to one backend. Spreading calls needs **L7** balancing (Envoy,
an AWS ALB with gRPC support, a service mesh) or client-side balancing (`round_robin` over DNS
results). **Keepalive pings** detect dead connections that a NAT or load balancer silently
dropped.

## 3. How Enclave uses it

- Contract: `proto/enclave/rag/v1/rag.proto`, package `enclave.rag.v1` (versioned in the path,
  so a breaking change becomes `v2` next to `v1`).
- `make proto` runs `buf lint` and `buf generate`. Generated code is committed: Go in `gen/go/`,
  Python in `rag/gen/`. CI fails if it is stale.
- Go client: `api/internal/ragclient` (deadlines, metadata, error mapping). Python server:
  `rag/src/rag/transport/grpc_server.py` (`grpcio`, a thread pool).
- Why gRPC here and HTTP+JSON elsewhere: it is internal service-to-service, streaming is native,
  and the typed contract is shared between Go and Python. Browser-facing APIs stay JSON
  ([ADR 0005](../../adr/0005-rag-and-qa.md)).

## 4. Other features

| Feature | What | When |
|---|---|---|
| Interceptors | middleware for every call (auth, logging, metrics, retries) | move the service-token check out of each method |
| Health checking protocol (`grpc.health.v1`) | standard readiness endpoint | Kubernetes/ECS probes (Part 8) |
| Server reflection | clients discover services at runtime | `grpcurl` without the `.proto` file |
| Retries and hedging (service config) | automatic retries of `UNAVAILABLE`, parallel hedged requests | idempotent reads under load |
| Compression (gzip) | per message | large text responses over slow links |
| gRPC-Web / Connect | gRPC from browsers; Connect also speaks JSON over HTTP/1.1 | a typed browser API |
| TLS / mTLS | encryption plus client certificates | replace the shared service token with workload identity |

## 5. Alternatives

| Option | Trade-off |
|---|---|
| REST + JSON (+ OpenAPI) | universal and readable with curl; no built-in streaming (SSE or chunking instead), weaker typing, larger payloads |
| Connect (connectrpc) | gRPC-compatible protocol that also works over HTTP/1.1 and JSON; easier debugging |
| GraphQL | client-shaped queries for frontends; overkill between two services |
| Message queue | asynchronous work (that is what the ingestion stream is), not request/response |
| Thrift, Cap'n Proto, FlatBuffers | other IDLs; FlatBuffers and Cap'n Proto read data without decoding |

## 6. Operating it

```bash
buf lint
```

```bash
buf breaking --against '.git#branch=main'
```

```bash
grpcurl -plaintext -H "authorization: Bearer $RAG_SERVICE_TOKEN" -import-path proto -proto enclave/rag/v1/rag.proto localhost:50051 enclave.rag.v1.RagService/Ping
```

`curl localhost:8080/v1/debug/rag-ping` also exercises it, when debug routes are on.

## 7. Pitfalls

- **No deadline**: a stuck server hangs the caller forever. Always set one.
- **Reusing a field number** after deleting a field: old data decodes into the wrong field,
  silently.
- **Treating every error as retryable**: retry `UNAVAILABLE`, not `INVALID_ARGUMENT`; and only
  idempotent methods.
- **L4 load balancing**: one busy backend while the others sit idle.
- **Large messages**: the default maximum is 4 MB. Stream or paginate large payloads.

## 8. Questions to test yourself

1. Why can you rename a protobuf field freely but never renumber it?
2. How does a server-streaming call report an error after it has already sent messages?
3. The browser closes the tab during an answer. Trace the cancellation down to the model call.
4. Why does gRPC need L7 load balancing for even distribution?
5. What does `buf breaking` protect you from?

# ADR 0010: Rate limits reach the caller as 429 with a wait, through every hop

- Status: accepted
- Date: 2026-12-05

## Context

The LLM Gateway limits model calls per workspace (a token bucket in Redis, 60 a minute with a
burst of 20 by default) and answers `429 rate_limited` with `Retry-After` (flow 36). Nothing
after the gateway kept that information:

- the RAG service turned every retryable gateway failure into gRPC `UNAVAILABLE`;
- the Core API turned `UNAVAILABLE` into `503 answer_unavailable` ("answering is unavailable right
  now") for chat, and `502 tool_unavailable` for MCP tools;
- the agent read "unavailable" and stopped the run as `interrupted`, to be resumed by hand.

A member who asked questions quickly saw a generic outage message, not "wait a few seconds".
The full end-to-end run found it: the Q&A evaluation asks back to back, and 24 of 42 questions
failed this way. Retrying blindly is wrong as well: the client cannot tell a real outage, where
waiting may not help, from a limit that clears in a known number of seconds.

## Decision

A rate limit is its own error at every hop, and carries the wait the gateway asked for.

| Hop | Rate limit is | Wait travels as |
|---|---|---|
| Gateway → RAG (HTTP) | `429 rate_limited` | `Retry-After` header (seconds), unchanged |
| RAG (Python) | `RateLimitedError(GatewayError)`, still `retryable` for the ingestion worker | `retry_after_s` |
| RAG → Core API (gRPC) | status `RESOURCE_EXHAUSTED` | a `google.rpc.RetryInfo` detail (`retry_delay`) in the status, the gRPC rich error model; `grpcio-status` builds it in Python, `errdetails` reads it in Go (`ragclient.RetryDelay`) |
| Core API, chat and MCP access | `domain.RateLimitedError{RetryAfter}` in each context | — |
| Core API → browser or MCP server (HTTP) | `429 rate_limited`, a message that says how many seconds | `Retry-After` header; in a stream already started, `event: error` with `retry_after_s` |
| MCP server → its client | a tool error with that message (4xx messages are passed on) | in the text |
| Agent | `RateLimitedError(TransientError)` from the gateway (429) or an MCP tool error that says "rate limit" | LangGraph `RetryPolicy` on every step: up to 3 more attempts after about 2, 4 and 8 seconds; if the limit holds, the run is `interrupted` and resumable as before |

The web UI shows the message where the answer would have been and puts the question back in
the box. The Q&A evaluation asks again after a pause when it sees `rate_limited` (or
`answer_unavailable`, which still covers real outages), waiting the longer of `Retry-After` and
its own backoff, and reports how many questions it had to ask again.

Alternatives considered:

- **Trailing metadata (`retry-after: 3`) instead of `RetryInfo`.** No new Python dependency, but a
  private convention; `RetryInfo` is the standard detail every gRPC language reads, and keeps the
  wait typed (a `Duration`).
- **Retry inside the RAG service or the Core API.** Hides the limit, holds a request open for
  seconds and multiplies load at the moment the workspace is already over its budget. The caller
  decides whether to wait; only the agent, which runs in the background, waits on its own.
- **Raise the default limit.** It would hide the problem for one evaluation, not for a busy
  workspace; the limit stays a gateway setting (`GATEWAY_RATE_LIMIT_*`).

## Consequences

- Members and MCP clients see "try again in N seconds" instead of an outage message, and the
  limit no longer counts as an error in the API logs.
- The agent rides over short limits by itself; a run is interrupted only when the limit lasts
  longer than about 15 seconds.
- The RAG service depends on `grpcio-status` (and `googleapis-common-protos`); the Go module uses
  `genproto/googleapis/rpc/errdetails` directly.
- The agent recognises a rate limit in an MCP tool error by the words "rate limit", because the
  MCP protocol returns tool failures as text. The Core API's message is therefore a contract,
  checked by the MCP access test.
- Flows: [63](../flows/chat.md#63-a-rate-limit-reaches-the-caller); failure modes in
  [architecture.md](../architecture.md#8-failure-modes).

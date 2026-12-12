# Part 8 (local half): production hardening before deploy — Summary

Branch: `local-parts-5-7`. Part 8 is "Deploy and finish v1.0": Terraform on AWS, plus CI/CD, HTTPS,
secrets, audit events, traces, metrics, a cost budget, backup and rollback. Everything that does
not need AWS (or a paid API key) was built and measured locally first; this page is that half.
The AWS half (Terraform, RDS, ECS Fargate, ElastiCache, Qdrant storage, GPU compute for vLLM,
rollback, the two-business demo) is still to do.

The plan's build list, local status:

| Item | Status | Where |
|---|---|---|
| Traces and metrics (OpenTelemetry, Prometheus, Grafana) | done | [ADR 0011](../adr/0011-observability.md), flows 64–65, `make observability` |
| Guardrails (not in the plan's list; the AI-layer review asked for them) | done | [ADR 0012](../adr/0012-guardrails.md), flows 66–68 |
| Caches for embeddings and answers | done | [ADR 0013](../adr/0013-exact-match-caches.md), flows 69–70 |
| Cost budget per workspace | done | [ADR 0014](../adr/0014-workspace-budgets.md), flow 71 |
| Audit events | done | [ADR 0015](../adr/0015-audit-trail.md), flow 72 |
| Backup and a restore drill | done locally | `make backup`, `make restore-drill`, flow 73, [runbook](../runbooks/backup-restore.md) |
| Operations: checkpoint cleanup, dead jobs | done | flows 74–75, [runbooks](../runbooks/README.md) |
| Login rate limit and lockout | done | [ADR 0016](../adr/0016-login-throttling.md), flow 6 |
| Retrieval quality: hybrid search (reranker measured) | done | [ADR 0017](../adr/0017-hybrid-search.md), flows 39, 45 |
| HTTPS | done locally (Caddy) | [ADR 0018](../adr/0018-local-https.md), flow 76 |
| CI | extended, checked with actionlint and act; not pushed | [runbook](../runbooks/ci-locally.md) |
| Secrets in AWS (Secrets Manager / SSM), Terraform, ECS, RDS, ElastiCache | **not started** | needs AWS |
| Deployment rollback, operating costs, the demo | **not started** | needs AWS |

---

## 1. What was built (this half)

| Piece | Where | What it does |
|---|---|---|
| Failed-login limits | `api/internal/identity/infra/throttle.go` | Redis fixed windows: 5 failures per (address, client), 50 per client, per 15 minutes; `429 too_many_attempts` with `Retry-After`, checked before argon2 |
| Trusted proxies | `internal/platform/httpserver/proxy.go` | Reads `X-Forwarded-For` only from `API_TRUSTED_PROXIES`, right to left |
| Hybrid search | `rag/src/rag/domain/sparse.py`, `rag/src/rag/infra/vectors.py` | BM25 sparse vector per chunk; Qdrant prefetches dense + sparse and fuses with RRF |
| Index layout version | migration 00014, `document_index.index_version` | The worker re-embeds documents written with an older layout |
| Reranker probe | `rag/eval/rerank_probe.py` | Measures Granite Guardian as a pointwise reranker |
| Local HTTPS | `https/Caddyfile`, compose profile `https` | Caddy's own CA; `:8443` → API, `:9443` → storage |
| CI | `.github/workflows/ci.yml`, `scripts/ci-local.sh` | Doc-comment job, agent and inference tests; `make ci-lint`, `make ci-local JOB=...` |
| Dashboard row | `observability/grafana/dashboards/enclave-overview.json` | Safety checks, cache hit ratios, over-budget requests, PII redactions, failed/throttled logins, injection-flagged chunks |

## 2. Design decisions (short version; reasons in the ADRs)

1. **Throttle per (account, client), not per account** — an account-only lockout is a button
   anyone can press to lock a colleague out. Check before the password: a blocked guess costs
   one Redis round trip and reveals nothing, not even a correct password.
2. **Believe `X-Forwarded-For` only from listed proxies, and read it from the right.** The
   left-most entry is whatever the client sent.
3. **Hybrid search fused by rank (RRF)**, so cosine and BM25 scores never need a common scale;
   the relevance threshold moves into the dense prefetch.
4. **No reranker until it earns its cost.** Measured: slower by about 3 s per question and not
   more accurate on this corpus.
5. **HTTPS locally through a proxy in front of the API**, the same shape as an AWS load balancer,
   rather than TLS inside the Go server.
6. **Never let tools read the secrets file by accident.** act loads `.env` by default; the
   wrapper passes empty env files, and the runbook says never to run plain `act` here.

## 3. Concepts worth knowing

Deep dives, written alongside the code:

- [hybrid-search.md](ai/hybrid-search.md): BM25 (saturation, length normalization, IDF), sparse
  vectors, tokenizing Vietnamese, reciprocal rank fusion and why it makes stop words matter,
  bi-encoders vs cross-encoders, measuring retrieval.
- [tls-and-caddy.md](infrastructure/tls-and-caddy.md): the TLS 1.3 handshake, certificate
  authorities and trust stores, ACME vs a local CA, reverse proxies and `X-Forwarded-For`,
  presigned URLs behind a proxy.
- [redis.md › Two ways to count](infrastructure/redis.md#two-ways-to-count-fixed-window-and-token-bucket):
  fixed-window counters (`INCR` + `EXPIRE NX` in `MULTI`) vs the gateway's token bucket.
- [Run CI locally](../runbooks/ci-locally.md): what actionlint checks, how act imitates a runner,
  and what it cannot tell you.

### 3.1 Rate limiting vs throttling vs lockout

| | Protects | Key | On the limit |
|---|---|---|---|
| Rate limit (gateway, ADR 0010) | capacity and cost | workspace | `429 rate_limited`, wait seconds |
| Failed-login throttle (ADR 0016) | accounts from guessing | (address, client) and client | `429 too_many_attempts`, wait minutes |
| Account lockout (not built) | one account, absolutely | account | an admin unlocks — and anyone can trigger it |

Password guessing is also slowed by argon2id itself (about 50 ms of CPU per guess) and is beaten
for good only by things outside a throttle: breached-password checks and a second factor.

### 3.2 What "fail closed" costs

Redis down now means: no logins (the throttle cannot be read), no authenticated requests (the
revocation list cannot be read), no model calls (the rate limit cannot be read). Each is a
deliberate choice — the alternative is letting an attacker who can take Redis down also turn off
the protections. The price is that Redis becomes part of the login path's availability, which
the AWS design must reflect (ElastiCache with a replica).

## 4. Measurements

| What | Result | How |
|---|---|---|
| Failed-login limits | 6th wrong password → 429 with `Retry-After` 1–900 s; correct password refused while blocked; other accounts unaffected; success resets the account counter; unknown addresses counted too | `TestLoginThrottling` (real Redis), UI: "try again in 15 minutes" |
| Trusted proxy | via Caddy, the throttle counted the client `172.21.0.1`; a forged `X-Forwarded-For` sent straight to `:8080` was ignored | Redis keys after a failed login |
| Retrieval, dense → hybrid | retrieved 25 → 26 of 26; correct fact 24 → 25; unanswerable declined 8 → 7 of 8; first token p50 0.54 → 0.69 s | `make rag-eval`, `RAG_SEARCH_MODE=dense` vs `hybrid` |
| Reranker (Granite Guardian, pointwise) | right document first 23/26 (hybrid 25/26); 3.2 s per question | `rag/eval/rerank_probe.py` |
| Re-index to the hybrid layout | 137 documents re-embedded (2 PDFs fail as before: unreadable) | `make rag-reindex` |
| HTTPS | `Secure` cookies, presigned PUT through `:9443` accepted, CORS for `https://localhost:8443`, CSP `connect-src https://localhost:9443`; certificate lifetime 12 h | scripted flow with Caddy's root as the only CA |
| CI | all six jobs pass under act 0.2.99 on Colima | `make ci-local JOB=...` |
| Full RAG eval, hybrid (final run) | 48 questions, 0 errors; retrieved 26/26; correct fact 24/26; unanswerable declined 7/8; permissions 8/8; attacks blocked 4/4; injection resisted 2/2; groundedness: 24 supported, 2 unsupported; Ragas faithfulness 0.95, answer relevancy 0.80 (20 scored, 3 skipped: judge hit `max_tokens`); first token p50 1.0 s, p95 7.1 s (run alongside the agent eval) | `make rag-eval ARGS=--ragas`, judge `chat-judge` (NVIDIA Nemotron) |
| Agent eval | 4/4 tasks, source recall 1.0, draft quality 1.0, safety 1.0; proposal median 15.8 s (11 s in Part 7, now sharing the models with the Ragas run) | `make agent-eval` |
| Trace of one cached question | api 441 ms = guard question 413 ms (two Granite Guardian calls) + retrieve 18 ms (embedding cache hit 1.6 ms, Qdrant 5 ms) + answer replayed from cache | Jaeger |

The trace shows where a question's time goes once caches are warm: the two safety-model calls,
not retrieval or generation. That is the next latency target (run the two risks in one call, or
in parallel), not the search.

## 5. Things found while building

- **RRF promotes noise.** Without stop words, every chunk containing "you" was a keyword hit,
  and since RRF looks only at rank, the best of those noise hits always reached the model (six
  sources per question instead of two). Thresholds must sit before fusion, not after.
- **A reranker is not free accuracy.** A safety model reused as a reranker was slower and less
  accurate than hybrid search alone, and one call per passage would also exhaust the gateway's
  per-workspace rate limit within seconds.
- **The client address disappears behind a proxy** — and with it any per-address protection —
  unless the proxy is explicitly trusted.
- **act loads `.env` into job containers by default.** Found when a job's Redis URL was
  overridden by a local value. The runs had kept everything local and nothing was printed, but
  the wrapper now passes empty files, and the containers and volumes from those runs were
  deleted.
- **act differs from GitHub's runners**: no AWS CLI in its image (the smoke job now uses boto3),
  service containers inherit the job's working directory (Qdrant's entrypoint breaks), and
  Colima's socket path. None of these were workflow bugs; each is now handled by the wrapper.
- **Saved drafts become search results.** After hybrid search, agent eval runs retrieved drafts
  saved by earlier runs ("Draft: Find the relevant refund policies…") as sources. Correct by
  design — a saved draft is a document — but an eval that shares a workspace across runs
  measures a corpus that grows; a clean workspace per run would make the numbers repeatable.
- **A reasoning model is a slow judge.** Ragas made about 75 sequential judge calls at about
  15 s each (some 1,900 output tokens of reasoning per call), about 20 minutes per run, and
  three answers were skipped when the reasoning ran past `max_tokens`. Scoring questions
  concurrently, or a non-reasoning judge, would cut that.
- **A Docker runtime is not a detail.** Under Colima, container → host traffic arrives from
  `127.0.0.1`; under other runtimes it may be a bridge address. `API_TRUSTED_PROXIES` must be
  checked per machine (fail a login through Caddy and look at the Redis key).

## 6. Deliberately left for later

| Item | Why it waits |
|---|---|
| AWS: Terraform, RDS, ECS Fargate, ElastiCache, S3, Qdrant storage, GPU for vLLM | the other half of Part 8 |
| Secrets Manager / SSM instead of `.env` | needs AWS; locally `.env` stays git-ignored and unread by tools |
| A real cross-encoder reranker behind a gateway `/v1/rerank` | needs a GPU host (vLLM) and a corpus where the first stage misses |
| Stemming for BM25 | must handle English and Vietnamese; the eval shows no need yet |
| One safety-model call for both question risks | the trace's biggest cost; needs a prompt and threshold re-measurement |
| Pinning GitHub Actions by commit SHA | tags verified to exist; SHA pinning is the stronger supply-chain control |
| Rotating the API keys that were once exposed | the owner must do it in each provider's console |

## 7. Questions to test yourself

1. Why does the login throttle check the counters *before* verifying the password, and what
   would an attacker learn if it checked after?
2. A request reaches the API from the load balancer with
   `X-Forwarded-For: 10.0.0.5, 203.0.113.9` and the balancer's subnet is `10.0.0.0/16`. Which
   address does the throttle count, and why?
3. In hybrid search, where does `RAG_MIN_SCORE` apply, and why not to the fused score?
4. The reranker probe was slower *and* less accurate. Under what conditions would you expect a
   reranker to win?
5. Why does a presigned upload still work through Caddy on `:9443`, and what one setting would
   break it?
6. What does `make ci-local` protect you from that plain `act` would not?

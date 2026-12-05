# Part 5: Inference service (vLLM) — Summary

Branch: `local-parts-5-7`. Flow diagrams: [inference](../flows/inference.md) (flows 48–50).
Decisions and alternatives: [ADR 0007](../adr/0007-self-hosted-inference.md). Runbook:
[inference/README.md](../../inference/README.md).

The plan's "Done when" criteria:

- [ ] Q&A works with self-hosted embeddings and generation through the gateway. **Wiring done
  and checked end to end against an Ollama stand-in** (the gateway answers `chat-selfhosted`
  with `X-Enclave-Provider: vllm-chat`, `embed-selfhosted` returns vectors). The run on a real
  vLLM GPU host is pending: it needs a rented GPU (runbook §2).
- [ ] Quality, latency, throughput and cost recorded against an API baseline. **The benchmark
  exists and was run on the stand-in (section 4); the vLLM and quality rows are "not measured"
  until the GPU session.**

Tests: `inference/tests` (percentiles, throughput, cost and break-even maths; SSE parsing with
and without reported usage; embeddings), gateway `TestEffectiveBaseURL`, and the real catalog
still loads (`TestRealCatalogLoads`).

---

## 1. What was built

```text
inference/compose.gpu.yaml     vLLM chat (:8000, Qwen2.5-3B-Instruct) + embeddings (:8001, bge-m3)
inference/benchmark/           python -m benchmark: TTFT, decode speed, tok/s per concurrency,
                               embeddings/s, $/M tokens and break-even vs an API price
gateway/catalog.json           providers vllm-chat, vllm-embed; aliases chat-selfhosted, embed-selfhosted
gateway/internal/config        base_url_env: a provider's address can come from the environment
Makefile                       inference-bench; lint, test, fmt and setup cover inference/
```

## 2. Design decisions (short version; reasons in ADR 0007)

| Decision | Why |
|---|---|
| vLLM, not Ollama, for serving | Continuous batching + paged KV cache: one GPU serves many requests at once. Ollama stays the laptop server. |
| One vLLM process per model, stable served names | vLLM serves one model per process; `enclave-chat` hides which weights are loaded, so swapping a model needs no catalog change. |
| Single-route aliases, no fallback | A benchmark that silently fell back to Ollama would report the wrong model. |
| `base_url_env` in the catalog | Same catalog for the tunnel, the stand-in and AWS. |
| Ports on loopback + SSH tunnel | A temporary GPU host exposes nothing to the internet. |
| Benchmark calls the server directly | The gateway's rate limit (60/min) would cap measured throughput. Quality goes through the whole system (`make rag-eval`). |

## 3. Concepts worth knowing

### 3.1 How a model generates text: prefill and decode

A request has two phases with very different costs:

1. **Prefill** — the whole prompt goes through the model in one forward pass. Thousands of
   tokens are processed in parallel, so the GPU's arithmetic units are busy (*compute-bound*).
   Its length decides the **time to first token (TTFT)**.
2. **Decode** — then one token at a time. Each step must read **every weight** from GPU memory to
   produce one token for that request. A 3B model in BF16 is ~6 GB; an NVIDIA L4 reads memory at
   ~300 GB/s, so a single request can get at most ~50 tokens/s however fast the arithmetic is.
   Decode is *memory-bandwidth-bound*. The time between tokens is the **inter-token latency**
   (ITL, or TPOT: time per output token).

The key insight: in one decode step the weights are read once whether the batch holds 1 request
or 32. **Batching turns a memory-bound workload into a compute-bound one**: total throughput
grows almost linearly with the batch until the arithmetic units saturate, while each request
gets a little slower. Every serving engine is built around this trade-off.

### 3.2 The KV cache

Attention needs the keys and values of every earlier token. Recomputing them for each new token
would make generation quadratic, so they are kept in GPU memory: the **KV cache**.

Size per token = 2 (K and V) × layers × KV heads × head dimension × bytes per value. For
Qwen2.5-3B (36 layers, 2 KV heads thanks to grouped-query attention, head dimension 128, BF16):
2 × 36 × 2 × 128 × 2 B ≈ **36 KB per token**. A 4,000-token RAG request holds ~140 MB.

With the chat server's 55% of a 24 GB GPU (13 GB), minus ~6 GB of weights and ~1 GB of
activations, ~6 GB is left: about 170,000 tokens, i.e. ~40 RAG requests at once. **The KV cache,
not the compute, decides how many requests fit in a batch.** That is why
`--gpu-memory-utilization`, `--max-model-len` and quantization matter.

Grouped-query attention (several query heads sharing one KV head) is itself a serving
optimisation: Qwen2.5-3B's 16 query heads share 2 KV heads, an 8× smaller cache.

### 3.3 PagedAttention and continuous batching (vLLM's core)

- **PagedAttention.** Older servers reserved one contiguous block per request for its maximum
  length, wasting most of it. vLLM splits the KV cache into fixed-size blocks (16 tokens by
  default) and keeps a block table per request, like virtual-memory pages in an operating
  system. Memory is allocated as tokens are generated; waste is under one block per request.
  Blocks can be **shared**: requests with the same prefix point at the same blocks.
- **Continuous (in-flight) batching.** Static batching waits for a whole batch to finish before
  starting the next, so short answers wait for long ones. vLLM's scheduler re-forms the batch at
  **every step**: finished requests leave, waiting ones join while free blocks remain. If the
  cache fills, the newest request is *preempted* (its blocks freed and recomputed later).
- **Chunked prefill.** A long prompt is split into pieces mixed with other requests' decode
  steps, so one big prompt does not freeze everyone's streaming.
- **Automatic prefix caching.** Blocks are hashed by their content; a new request whose prompt
  starts with the same tokens (Enclave's identical RAG system prompt) reuses them and skips
  that part of the prefill — lower TTFT for free.

### 3.4 Quantization

Storing weights (and optionally the KV cache) in fewer bits:

| Format | Bits | Where | Notes |
|---|---|---|---|
| BF16 / FP16 | 16 | default | Full quality; 2 bytes per parameter. |
| FP8 | 8 | vLLM on Hopper/Ada GPUs (H100, L4) | Near-lossless, ~2× smaller, fast on hardware with FP8 units. Also usable for the KV cache (`--kv-cache-dtype fp8`). |
| INT8 (W8A8) | 8 | vLLM | Weights and activations; good on older GPUs. |
| AWQ, GPTQ | 4 (weights only) | vLLM | Calibrated on sample data to protect the important weights; ~4× smaller. Speeds up memory-bound decode; small quality loss, larger for small models. |
| GGUF k-quants (Q4_K_M, Q8_0, ...) | 2–8 | llama.cpp / Ollama | Mixed precision per block, designed for CPU and Apple GPUs. Ollama's `llama3.2:3b` is Q4_K_M. |

Smaller weights mean faster decode (less memory to read) and more room for KV cache (bigger
batches). The cost is quality, which must be measured on your own task (`make rag-eval`), not
assumed from a leaderboard.

### 3.5 Serving embeddings

An embedding model is an **encoder**: one forward pass over the text, then *pooling* (mean of
the token vectors, or the first token's) into one vector. There is no decode loop and no KV cache
to keep, so it is compute-bound and batches well. vLLM runs it with `--runner pooling` and serves
`/v1/embeddings`. bge-m3 returns 1024-dimension vectors; a new model means a new Qdrant
collection and a full re-index, because vectors of two models are not comparable.

### 3.6 Metrics that matter

| Metric | Measures | Who feels it |
|---|---|---|
| TTFT p50/p95 | queueing + prefill | the user waiting for the answer to start |
| ITL / decode tok/s per request | memory bandwidth ÷ batch | reading speed of a streamed answer |
| Output tok/s total | the batch's work | the operator's cost per token |
| Requests/s at an SLO | "goodput": throughput while TTFT and ITL stay acceptable | capacity planning |

Raising concurrency always raises total tok/s until saturation, and always worsens per-request
latency. Pick the operating point from an SLO (e.g. TTFT p95 < 1 s), not from the peak.

### 3.7 Cost: GPU-hour versus per-token API

A rented GPU costs the same per hour, busy or idle. Cost per million output tokens =
GPU $/hour ÷ (tokens/s × 3600) × 10⁶ — at 100% utilisation. The benchmark also prints the
**break-even rate**: the average tok/s above which the GPU is cheaper than the API. Small models
on cheap APIs are hard to beat; self-hosting wins on **data control** (nothing leaves Enclave),
predictable latency, custom or fine-tuned models, and very high steady volume.

## 4. Tools in depth

### 4.1 vLLM

**What it is.** An open-source inference and serving engine (UC Berkeley, 2023; now a large
community project) for LLMs and embedding models on GPUs (NVIDIA first; AMD, TPU, Intel and CPU
backends exist).

**How it works inside.**

```text
HTTP (OpenAI API: /v1/chat/completions, /v1/completions, /v1/embeddings, /v1/models, /metrics)
  └─ API server: auth, chat template, tokenizer, detokenizer, streaming
       └─ Engine core (separate process): scheduler loop
            ├─ Scheduler: waiting/running queues, token budget per step, preemption
            ├─ KV cache manager: block pool, block tables, prefix-cache hash map
            └─ Model executor → GPU worker(s): CUDA graphs, attention kernels
                 (FlashAttention / FlashInfer), one batched forward pass per step
```

Each step: the scheduler picks which requests run and how many tokens each gets (prefill chunks
and single decode tokens share one budget), the worker runs one forward pass for all of them,
samplers pick next tokens, and the API server streams the new text.

**Operating it.** One process per model. Key flags: `--gpu-memory-utilization`,
`--max-model-len`, `--max-num-seqs`, `--max-num-batched-tokens`, `--quantization`,
`--tensor-parallel-size`, `--enable-prefix-caching`, `--api-key`, `--served-model-name`. It
exposes Prometheus metrics at `/metrics` (queue length, KV cache usage, TTFT and ITL histograms)
— the numbers to alert on in Part 8.

**Other features worth knowing** (not used in Enclave yet):

- *Tensor and pipeline parallelism* — split one large model across several GPUs or machines.
- *Multi-LoRA serving* — many fine-tuned adapters on one base model, chosen per request.
- *Structured output* — constrain generation to a JSON schema, regex or grammar (guided decoding).
- *Tool calling and reasoning parsers* — OpenAI-style `tools` for supported model families.
- *Speculative decoding* — a small draft model (or n-grams, EAGLE heads) proposes tokens the big
  one verifies in one pass; lower latency at low batch sizes.
- *Multimodal models* — images, audio and video inputs.
- *Disaggregated prefill* — prefill and decode on different GPUs, for large deployments.
- *Offline batch inference* — the `LLM` Python class for scoring whole datasets without a server.

**When to use something else.** A laptop or single user: Ollama / llama.cpp / MLX. Maximum
NVIDIA performance at scale: TensorRT-LLM (NVIDIA NIM packages it). Heavy prefix reuse
(agents, multi-turn): SGLang. No operations team: a managed endpoint.

### 4.2 Ollama and llama.cpp

**What they are.** llama.cpp is a C/C++ inference engine for quantized GGUF models on CPUs,
Apple Silicon (Metal), CUDA and more. Ollama wraps it as a daemon with a model registry
(`ollama pull`), a `Modelfile` format (base weights + template + parameters), and native and
OpenAI-compatible APIs.

**How it works.** One model is loaded into memory on first use and unloaded after `keep_alive`
(5 minutes by default). Requests to a model are queued; `OLLAMA_NUM_PARALLEL` gives each loaded
model that many slots, splitting its context window between them. Weights are memory-mapped, so
`ollama cp` creates a new name for the same files.

**Other features.** Modelfiles (custom system prompts, parameters, adapters), structured output
via JSON schema, tool calling, vision models, `OLLAMA_MAX_LOADED_MODELS`, `OLLAMA_KEEP_ALIVE`,
`/api/ps` to see what is loaded. llama.cpp's `llama-server` adds speculative decoding, grammar
constraints and a slot-based continuous batching of its own.

**When to use.** Development, demos, offline and edge machines, Apple Silicon. Not for serving
many concurrent users — section 5 shows why.

## 5. Measurements

### 5.1 Ollama stand-in (measured 2026-12-05)

Apple M4, 16 GB, Ollama 0.40.17, `llama3.2:3b` (Q4_K_M) as `enclave-chat` and
`nomic-embed-text` as `enclave-embed`. `make inference-bench`, 8 requests per level, max 200
output tokens, temperature 0, the four RAG-style prompts of `benchmark/workload.py`.

| Ollama setting | Concurrency | TTFT p50 / p95 | Latency p50 / p95 | Decode tok/s per request | Output tok/s total |
|---|---|---|---|---|---|
| default | 1 | 0.08 / 0.36 s | 0.79 / 1.91 s | 44.1 | 40.8 |
| default | 4 | **3.43 / 4.28 s** | 4.76 / 6.15 s | 43.8 | **41.6** |
| `OLLAMA_NUM_PARALLEL=4` | 1 | 0.08 / 0.42 s | 0.79 / 1.95 s | 43.2 | 39.5 |
| `OLLAMA_NUM_PARALLEL=4` | 4 | **0.18 / 1.37 s** | 2.37 / 4.20 s | 26.5 | **75.5** |

Embeddings: 42.6 passages/s (~150 words each) in batches of 32, 768 dimensions.

What the numbers show:

- With one slot, four users do not get more work done (41 → 42 tok/s): they **queue**, and TTFT
  grows from 0.08 s to 3.4 s. That is the user-visible cost of a server without batching.
- With four slots, total throughput nearly **doubles** (41 → 76 tok/s) while each request
  decodes slower (44 → 27 tok/s): exactly the batching trade-off of §3.1, here limited by the M4's
  memory bandwidth and Ollama's fixed slots. vLLM's continuous batching pushes the same idea to
  dozens of requests.
- TTFT at concurrency 1 is tiny (0.08 s) because the four prompts repeat and Ollama reuses the
  cached prompt prefix of its slot: prefix caching (§3.3) in action. p95 shows the uncached case.
- The cost line the benchmark printed for this run is meaningless (a laptop has no hourly
  price); it only exercised the code path.

### 5.2 vLLM on a GPU — not measured yet

To be filled in from the GPU session (runbook §2.4). Planned runs:

| Run | Concurrency 1 / 4 / 16 / 32: TTFT p95, tok/s per request, tok/s total | $/M output tokens | Status |
|---|---|---|---|
| L4 24 GB, Qwen2.5-3B-Instruct BF16 | — | — | not measured |
| same, AWQ 4-bit | — | — | not measured |
| same, prefix caching off | — | — | not measured |
| bge-m3 embeddings, batch 32 | — | — | not measured |

### 5.3 Quality against the API baseline — not measured yet

`make rag-eval` (42 questions) with `embed-selfhosted` + `chat-selfhosted`, compared with Part 4's
local baseline (`embed-local` + `chat-fast`: retrieval 96%, cited 96%, facts 88%, refusals 100%,
permission probes 100%) and the NVIDIA API embeddings (retrieval 100%). Expected to watch: whether
bge-m3 finds the Vietnamese document for the English question that `nomic-embed-text` missed, and
which `RAG_MIN_SCORE` separates answerable from unanswerable questions for bge-m3.

## 6. Things found while building

- vLLM serves one model per process; two models on one GPU means two servers and a split of
  `--gpu-memory-utilization`. Leaving the default (0.9) on both would fail to start the second.
- Embedding models whose architecture name looks like a generator must be started with
  `--runner pooling`, or `/v1/embeddings` returns 404.
- Ollama accepts `stream_options.include_usage`, so the benchmark gets exact token counts from
  both servers; the chunk count is only a fallback.
- The gateway's rate limit (60 requests/minute per workspace) would have capped any throughput
  test going through it — a reminder that benchmarks must say exactly what path they measure.

## 7. Deliberately left for later

- The GPU session itself (runbook), then filling in §5.2 and §5.3.
- Monitoring vLLM's `/metrics` (KV cache usage, queue length) — Part 8 observability.
- Autoscaling, multi-GPU tensor parallelism, speculative decoding, LoRA adapters.
- A self-hosted reranker (cross-encoder) to improve retrieval precision.

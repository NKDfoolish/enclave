# ADR 0007: Self-hosted inference with vLLM

- Status: accepted (code and runbook done; GPU measurements pending)
- Date: 2026-12-05

## Context

Part 5 serves an embedding model and a small chat model on hardware Enclave controls, behind the
existing LLM Gateway, and compares quality, latency, throughput and cost with an API baseline.
Goals:

- workspace content stays inside the deployment, so no admin approval is needed (ADR 0004);
- nothing outside the gateway changes: the RAG service only switches aliases;
- the comparison is honest: a measurement must never silently fall back to another model.

Constraints: development happens on a Mac (no NVIDIA GPU, 16 GB RAM), and a GPU is rented only
for measurement sessions.

Flows: [inference](../flows/inference.md) (48–50), gateway startup (28). Concepts and numbers:
[Part 5 learnings](../learnings/part-5-inference.md). Runbook: [inference/README.md](../../inference/README.md).

## Decision

### Serving engine: vLLM

vLLM runs the models on an NVIDIA GPU with an OpenAI-compatible server
(`inference/compose.gpu.yaml`). It was chosen for continuous batching and PagedAttention (a KV
cache split into blocks, so many requests share GPU memory without fragmentation), automatic
prefix caching (the RAG system prompt is identical on every call), wide model and quantization
support (AWQ, GPTQ, FP8), and the OpenAI API the gateway already speaks.

| Option | Why not (for this part) |
|---|---|
| **Ollama / llama.cpp** | Excellent on a laptop (GGUF quantized weights, Metal, CPU), and it stays the development server. Built for one user: requests are queued or run with a small fixed parallelism, so throughput under load is far below a batching server. |
| **Hugging Face TGI** | Similar features (continuous batching, paged attention). Upstream moved it to maintenance mode in 2025 and recommends vLLM or SGLang. |
| **SGLang** | Comparable or faster on some workloads (RadixAttention prefix cache, structured output). A good alternative; vLLM has the wider model coverage and documentation for a first serving project. |
| **TensorRT-LLM / NVIDIA NIM** | Fastest on NVIDIA hardware, but models are compiled per GPU type and the toolchain is heavy. Worth it at scale, not for learning. |
| **Managed endpoints** (Bedrock, SageMaker, Hugging Face Inference Endpoints) | Less to operate, but hides exactly the serving mechanics this part is meant to teach. Part 8 can revisit. |

### Models and servers

- Chat: `Qwen/Qwen2.5-3B-Instruct` (Apache 2.0, multilingual including Vietnamese, small enough
  for one 24 GB GPU with room for KV cache). Embeddings: `BAAI/bge-m3` (multilingual, 1024
  dimensions, no query/passage prefixes) — it fixes Part 4's miss of an English question about a
  Vietnamese document with English-centred `nomic-embed-text`.
- One vLLM server per model (ports 8000, 8001) on the same GPU, splitting its memory 55% / 25%.
  vLLM serves one model per process; two processes also let each be restarted alone.
- Both are served under stable names (`enclave-chat`, `enclave-embed`), so the gateway catalog
  does not change when the weights or their quantization change.

### Gateway integration

- Two internal providers, `vllm-chat` and `vllm-embed`, and two aliases, `chat-selfhosted` and
  `embed-selfhosted`, each with **a single route**. A down GPU host fails the call (502) instead
  of falling back to Ollama, so every measured number comes from the model it claims.
- New catalog field `base_url_env`: the variable named there replaces `base_url` when set. One
  catalog then works on the laptop (SSH tunnel to `localhost:8000`), against an Ollama stand-in,
  and in AWS (Part 8), without editing the file per environment.
- `api_key_env: VLLM_API_KEY`: vLLM is started with `--api-key`, and the providers stay disabled
  while the key is unset, so a developer's gateway never tries to reach a GPU that is not there.

### Network

The vLLM ports are bound to the GPU host's loopback and reached through an SSH tunnel. Nothing
is exposed to the internet, and no TLS certificates are needed for a temporary host.

### Measurement

`inference/benchmark` calls the model server directly (not through the gateway, whose rate limit
would cap throughput): time to first token, decode speed per request, total output tokens per
second at several concurrency levels, embedding throughput, and the cost per million tokens at a
given GPU hourly price, with the break-even rate against an API price. Answer quality goes
through the whole system with `make rag-eval` (flow 49).

Locally the same benchmark and the gateway path run against Ollama serving the same names
(`ollama cp`), which checks the wiring end to end without a GPU.

## Consequences

- Self-hosting is a fixed hourly cost. It beats a per-token API only at sustained high
  utilisation (the benchmark prints the break-even rate); at a learning project's traffic the
  API is cheaper, and the reasons to self-host are data control and independence from
  providers, not price.
- A new embedding model means a new Qdrant collection and a full re-index; `RAG_MIN_SCORE` must
  be measured again for bge-m3 (thresholds do not transfer, ADR 0005).
- Operating cost moves to the team: GPU drivers, image versions, model downloads, memory
  tuning, monitoring. The runbook records each run's image tag and settings.
- Not done until a GPU is rented: the vLLM numbers in the learnings are marked "not measured".
  Not attempted: tensor parallelism across GPUs, speculative decoding, LoRA adapters, autoscaling.

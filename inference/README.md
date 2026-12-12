# inference — self-hosted models (Part 5)

Enclave's own chat and embedding models, served by [vLLM](https://docs.vllm.ai) on a rented
NVIDIA GPU and reached only through the LLM Gateway. Nothing else in the system knows where a
model runs: the RAG service switches between aliases.

| Alias (gateway) | Provider (catalog) | Served name | Default weights |
|---|---|---|---|
| `chat-selfhosted` | `vllm-chat` → `:8000` | `enclave-chat` | `Qwen/Qwen2.5-3B-Instruct` |
| `embed-selfhosted` | `vllm-embed` → `:8001` | `enclave-embed` | `BAAI/bge-m3` (1024 dimensions) |

Why vLLM, these models and this network layout: [ADR 0007](../docs/adr/0007-self-hosted-inference.md).
How a request flows through vLLM: [flow 48](../docs/flows/inference.md). What batching, the KV
cache and quantization are, and the measured numbers: [Part 5 learnings](../docs/learnings/part-5-inference.md).

```text
inference/
├── compose.gpu.yaml      two vLLM servers for the GPU host (chat :8000, embeddings :8001)
├── benchmark/            python -m benchmark: latency, throughput, cost of any OpenAI-compatible server
│   ├── workload.py       fixed RAG-shaped prompts and passages
│   ├── client.py         streamed chat with time to first token, embeddings (httpx)
│   ├── stats.py          percentiles, tok/s, $/M tokens, break-even rate (pure, tested)
│   └── report.py         Markdown report and raw JSON
└── tests/                unit tests (no network)
```

## 1. Without a GPU: Ollama as a stand-in

vLLM needs an NVIDIA GPU (on a Mac only an experimental CPU build exists). Ollama speaks the same
OpenAI API, so it can play the vLLM servers to check the wiring and the benchmark end to end.
It does not stand in for vLLM's performance: Ollama runs quantized GGUF weights and batches
little (section 4 of the learnings shows the difference).

```bash
ollama serve
```

```bash
ollama cp llama3.2:3b enclave-chat && ollama cp nomic-embed-text enclave-embed
```

`ollama cp` only adds a name to existing weights; no download, no extra disk. For a closer match
to the GPU models, `ollama pull qwen2.5:3b` and `ollama pull bge-m3` (about 3 GB) and copy those
instead.

Benchmark the stand-in directly:

```bash
make inference-bench ARGS='--label "Ollama stand-in" --base-url http://localhost:11434/v1 --chat-model enclave-chat --embed-model enclave-embed --concurrency 1,4 --requests 8'
```

Run it again with `OLLAMA_NUM_PARALLEL=4 ollama serve` to see what batching changes.

Through the gateway: set these in your environment file (see `.env.example`) and restart
`make run-gateway`. The log then shows `provider enabled ... vllm-chat ... base_url=http://localhost:11434/v1`.

```text
VLLM_API_KEY=standin          # any value; Ollama ignores it
VLLM_CHAT_BASE_URL=http://localhost:11434/v1
VLLM_EMBED_BASE_URL=http://localhost:11434/v1
```

Stop Ollama afterwards (`Ctrl+C`); it holds several GB of memory while a model is loaded.

## 2. On a GPU: runbook

### 2.1 Rent the GPU

Any provider that gives SSH access to a Linux machine with an NVIDIA GPU, Docker and the NVIDIA
Container Toolkit works (RunPod, Lambda, Vast.ai, an AWS `g6.xlarge` with one L4, ...).

| Need | Why |
|---|---|
| 24 GB GPU memory (L4, A10G, RTX 4090/3090) | 3B model in BF16 ≈ 7 GB + bge-m3 ≈ 1.2 GB + KV cache. A 16 GB card works with `--max-model-len 8192`. |
| 60 GB disk | Docker image ~10 GB, weights ~8 GB, room for a quantized variant |
| Ubuntu 22.04/24.04, NVIDIA driver, Docker, NVIDIA Container Toolkit | Most GPU clouds ship images with all of it; check with `nvidia-smi` and `docker run --rm --gpus all nvidia/cuda:12.4.1-base-ubuntu22.04 nvidia-smi` |

Write down the hourly price: the cost comparison needs it. Stop the machine as soon as you are
done; it is billed while it runs, idle or not.

### 2.2 Start vLLM

On the GPU host, with a copy of `inference/compose.gpu.yaml`:

```bash
export VLLM_API_KEY="$(openssl rand -hex 24)"
```

```bash
docker compose -f compose.gpu.yaml up -d && docker compose -f compose.gpu.yaml logs -f
```

The first start downloads the weights into the `models` volume (a few minutes). Ready when both
logs show the server listening; then on the host:

```bash
curl -s localhost:8000/v1/models -H "Authorization: Bearer $VLLM_API_KEY"
```

Keep the key on the GPU host and in your local environment file only; never paste it into a
chat, a commit or a command line that is logged. Settings worth knowing (all in the compose
file): `--gpu-memory-utilization` (share of GPU memory per server, the rest of each share becomes
KV cache), `--max-model-len` (longest prompt + answer), `--max-num-seqs` (most requests in one
batch), `--enable-prefix-caching`, `--quantization` (for AWQ/GPTQ weights,
e.g. `VLLM_CHAT_MODEL=Qwen/Qwen2.5-3B-Instruct-AWQ`).

### 2.3 Tunnel from the laptop

```bash
ssh -N -L 8000:localhost:8000 -L 8001:localhost:8001 user@gpu-host
```

The catalog's default base URLs (`localhost:8000`, `localhost:8001`) now reach the GPU, so leave
`VLLM_CHAT_BASE_URL` and `VLLM_EMBED_BASE_URL` empty, set `VLLM_API_KEY` to the host's key, and
restart the gateway.

### 2.4 Measure

1. **Serving** (direct to vLLM, no gateway rate limit). Replace the prices with the real ones:

   ```bash
   make inference-bench ARGS='--label "vLLM, L4, Qwen2.5-3B BF16" --base-url http://localhost:8000/v1 --chat-model enclave-chat --embed-base-url http://localhost:8001/v1 --embed-model enclave-embed --concurrency 1,4,16,32 --requests 32 --gpu-usd-per-hour 0.80 --api-usd-per-mtok 0.60 --out results/vllm-l4.json'
   ```

2. **Quality** (the whole system, flow 49): set `RAG_EMBEDDING_MODEL=embed-selfhosted`, restart
   the RAG worker, `make rag-reindex`, wait until every document is indexed, pick
   `RAG_MIN_SCORE` from the scores of answerable vs unanswerable questions (ADR 0005), set
   `RAG_CHAT_MODEL=chat-selfhosted`, restart the RAG server, then `make rag-eval`.
3. **Variants** worth one run each: an AWQ 4-bit chat model (memory and speed vs quality), and
   `--enable-prefix-caching` off (what the shared system prompt saves in TTFT).
4. Record each run in [docs/learnings/part-5-inference.md](../docs/learnings/part-5-inference.md):
   the GPU, its price, the vLLM image tag, the model and flags, and the reports.

### 2.5 Clean up

Stop the tunnel, set `RAG_*` back to `chat-fast` / `embed-local` (a restart; their Qdrant
collection is untouched), and **terminate the GPU machine**.

## 3. Development

```bash
cd inference && uv sync && uv run pytest && uv run ruff check .
```

`make lint` and `make test` include this directory.

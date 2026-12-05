r"""Measure latency, throughput and cost of an OpenAI-compatible model server.

Run it against vLLM on a rented GPU, or against Ollama as a local stand-in:

    uv run python -m benchmark --base-url http://localhost:8000/v1 --chat-model enclave-chat \
        --embed-base-url http://localhost:8001/v1 --embed-model enclave-embed \
        --gpu-usd-per-hour 0.80 --label "vLLM, L4"

The server is called directly, not through the gateway, so the gateway's per-workspace rate
limit does not cap the measured throughput. Answer quality is measured separately, through
the whole system, with `make rag-eval` (inference/README.md).
"""

import argparse
import json
import os
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from benchmark import report
from benchmark.client import EmbedSample, ModelServer
from benchmark.stats import ChatLevel
from benchmark.workload import chat_prompts, passages


def parse_args(argv: list[str]) -> argparse.Namespace:
    """Parse the command line."""
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--label", required=True, help="what was measured, e.g. 'vLLM, L4'")
    parser.add_argument("--base-url", required=True, help="chat server, e.g. .../v1")
    parser.add_argument("--chat-model", required=True)
    parser.add_argument("--embed-base-url", help="embedding server (default: --base-url)")
    parser.add_argument("--embed-model", help="skip embeddings when not given")
    parser.add_argument(
        "--api-key-env",
        default="VLLM_API_KEY",
        help="name of the environment variable holding the server's key (never the key itself)",
    )
    parser.add_argument("--concurrency", default="1,4,16", help="comma-separated levels")
    parser.add_argument("--requests", type=int, default=16, help="requests per level")
    parser.add_argument("--max-tokens", type=int, default=256)
    parser.add_argument("--embed-batch", type=int, default=32)
    parser.add_argument("--embed-requests", type=int, default=8)
    parser.add_argument("--gpu-usd-per-hour", type=float, default=0.0)
    parser.add_argument(
        "--api-usd-per-mtok",
        type=float,
        default=0.0,
        help="output price of the API model you compare against",
    )
    parser.add_argument("--out", type=Path, help="also write the raw results as JSON")
    return parser.parse_args(argv)


def run_chat_level(server: ModelServer, model: str, concurrency: int, args) -> ChatLevel:
    """Send args.requests chat requests with at most concurrency in flight."""
    prompts = chat_prompts()
    jobs = [prompts[i % len(prompts)] for i in range(args.requests)]
    started = time.perf_counter()
    with ThreadPoolExecutor(max_workers=concurrency) as pool:
        samples = list(pool.map(lambda p: server.stream_chat(model, p, args.max_tokens), jobs))
    return ChatLevel(concurrency, samples, time.perf_counter() - started)


def run_embeddings(server: ModelServer, model: str, args) -> list[EmbedSample]:
    """Send args.embed_requests batches of args.embed_batch passages, one at a time."""
    texts = passages(args.embed_batch)
    server.embed(model, texts[:1])  # warm-up: loads the model on servers that load lazily
    return [server.embed(model, texts) for _ in range(args.embed_requests)]


def main(argv: list[str]) -> int:
    """Run the benchmark and print a Markdown report."""
    args = parse_args(argv)
    api_key = os.environ.get(args.api_key_env, "")
    levels = [int(level) for level in args.concurrency.split(",")]

    chat = ModelServer(args.base_url, api_key)
    embed = ModelServer(args.embed_base_url or args.base_url, api_key)
    try:
        chat.stream_chat(args.chat_model, "Say OK.", 4)  # warm-up, not measured
        chat_levels = [run_chat_level(chat, args.chat_model, c, args) for c in levels]
        embed_samples = run_embeddings(embed, args.embed_model, args) if args.embed_model else []
    finally:
        chat.close()
        embed.close()

    print(report.markdown(args, chat_levels, embed_samples))
    if args.out:
        args.out.write_text(json.dumps(report.raw(args, chat_levels, embed_samples), indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

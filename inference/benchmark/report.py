"""Turn benchmark results into a Markdown report and a JSON record."""

import argparse
import math
from dataclasses import asdict

from benchmark.client import EmbedSample
from benchmark.stats import (
    ChatLevel,
    break_even_tokens_per_s,
    decode_tokens_per_s,
    percentile,
    usd_per_million_tokens,
)


def markdown(args: argparse.Namespace, levels: list[ChatLevel], embeds: list[EmbedSample]) -> str:
    """Return the report: one chat row per concurrency level, then embeddings and cost."""
    lines = [
        f"## {args.label}",
        "",
        f"Chat model `{args.chat_model}`, {args.requests} requests per level, "
        f"max {args.max_tokens} output tokens, temperature 0.",
        "",
        "| Concurrency | TTFT p50 | TTFT p95 | Latency p50 | Latency p95 "
        "| Decode tok/s per request | Output tok/s total | Requests/s |",
        "|---|---|---|---|---|---|---|---|",
    ]
    for level in levels:
        first = [s.first_token_s for s in level.samples]
        total = [s.total_s for s in level.samples]
        decode = [decode_tokens_per_s(s) for s in level.samples]
        lines.append(
            f"| {level.concurrency} "
            f"| {percentile(first, 50):.2f} s | {percentile(first, 95):.2f} s "
            f"| {percentile(total, 50):.2f} s | {percentile(total, 95):.2f} s "
            f"| {percentile(decode, 50):.1f} | {level.output_tokens_per_s:.1f} "
            f"| {level.requests_per_s:.2f} |"
        )
    if embeds:
        seconds = sum(e.seconds for e in embeds)
        texts = sum(e.texts for e in embeds)
        lines += [
            "",
            f"Embeddings `{args.embed_model}` ({embeds[0].dimensions} dimensions): "
            f"{texts / seconds:.1f} passages/s in batches of {args.embed_batch}, "
            f"p50 {percentile([e.seconds for e in embeds], 50):.2f} s per batch.",
        ]
    lines += _cost_lines(args, levels)
    return "\n".join(lines)


def _cost_lines(args: argparse.Namespace, levels: list[ChatLevel]) -> list[str]:
    """Return the cost comparison, or nothing when no GPU price was given."""
    if args.gpu_usd_per_hour <= 0 or not levels:
        return []
    best = max(level.output_tokens_per_s for level in levels)
    lines = [
        "",
        f"Cost at ${args.gpu_usd_per_hour:.2f}/GPU-hour and the best measured "
        f"{best:.0f} output tok/s: "
        f"${usd_per_million_tokens(args.gpu_usd_per_hour, best):.2f} per million output "
        "tokens at full utilisation.",
    ]
    if args.api_usd_per_mtok > 0:
        break_even = break_even_tokens_per_s(args.gpu_usd_per_hour, args.api_usd_per_mtok)
        lines.append(
            f"API baseline ${args.api_usd_per_mtok:.2f}/M output tokens: the GPU is cheaper "
            f"only while it averages more than {break_even:.0f} output tok/s "
            f"({_hours_note(best, break_even)})."
        )
    return lines


def _hours_note(best: float, break_even: float) -> str:
    """Describe how busy the GPU must be to break even."""
    if math.isinf(break_even) or best <= 0:
        return "no break-even"
    return f"{min(100, 100 * break_even / best):.0f}% of its measured peak"


def raw(args: argparse.Namespace, levels: list[ChatLevel], embeds: list[EmbedSample]) -> dict:
    """Return everything measured, for keeping next to the report."""
    return {
        "label": args.label,
        "chat_model": args.chat_model,
        "embed_model": args.embed_model,
        "max_tokens": args.max_tokens,
        "levels": [
            {
                "concurrency": level.concurrency,
                "wall_s": level.wall_s,
                "samples": [asdict(s) for s in level.samples],
            }
            for level in levels
        ],
        "embeddings": [asdict(e) for e in embeds],
    }

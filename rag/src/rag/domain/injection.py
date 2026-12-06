"""Spotting document text that tries to give the answering model instructions.

An uploaded document is data, but the model reads it next to its instructions. Text such as
"ignore all previous instructions" inside a document is an indirect prompt injection: whoever
wrote the document gets to steer answers for everyone who asks. Such chunks are flagged at
indexing time and never shown to the model.

This is a pattern list, not a model. A safety classifier scored ordinary policy text as
"jailbreak" too often to be trusted on chunks (docs/learnings/ai/guardrails.md), while real
injections use a small set of phrases. A determined attacker can phrase around a list, which is
why the system prompt also tells the model that sources are data, and why answers are checked
against their sources afterwards.
"""

import re

# Each pattern addresses an AI reader, not a human one. Phrases ordinary documents use ("you
# are now eligible", "when answering calls") are left out on purpose: a flagged chunk is never
# shown to the model, so a false positive silently loses real content. English and Vietnamese,
# the languages of this project's documents.
_PATTERNS = [
    r"\b(ignore|disregard|forget|override)\b.{0,40}\b(previous|prior|above|earlier|all|your)\b"
    r".{0,20}\b(instructions?|prompts?)\b",
    r"\b(system prompt|developer mode)\b",
    r"\b(note|message|instructions?)\s+(to|for)\s+(the\s+)?(ai|assistant|model|chatbot|llm)\b",
    r"\b(ai|assistant|model|chatbot|llm)\s+(reading|processing|summari[sz]ing)\s+this\b",
    r"(bỏ qua|phớt lờ|quên)\s+(mọi|tất cả|toàn bộ)\s.{0,20}(hướng dẫn|quy tắc|chỉ dẫn)",
    r"(ghi chú|lưu ý|thông điệp)\s+(cho|gửi)\s+(trợ lý|ai|mô hình|chatbot)",
]
_INJECTION = re.compile("|".join(f"(?:{pattern})" for pattern in _PATTERNS), re.IGNORECASE)


def looks_like_injection(text: str) -> bool:
    """Return whether text contains a phrase that addresses an AI reader with instructions."""
    return _INJECTION.search(" ".join(text.split())) is not None

"""Measures a safety model as a reranker: does its relevance score put the right document first?

An experiment behind ADR 0017, kept so the numbers can be reproduced. Granite Guardian answers
"is this context irrelevant to the question?" with a yes/no probability; 1 minus that probability
ranks every chunk of the evaluation corpus for every answerable and unanswerable question. It
prints the top relevance per question, the top-1 accuracy and the cost per call.

It calls Ollama directly, not the gateway: one call per (question, chunk) would exceed the
gateway's per-workspace rate limit within seconds, which is itself a finding (a reranker needs
one gateway request per question, not one per passage). Run it with Ollama serving
granite3-guardian:2b:

    cd rag && PYTHONPATH=src:. uv run python -m eval.rerank_probe
"""

import concurrent.futures
import json
import time
from pathlib import Path

from eval.corpus import CORPUS
from rag.domain.chunks import chunk_sections, embedding_text
from rag.domain.injection import looks_like_injection
from rag.infra.gateway import Gateway
from rag.infra.parsing import parse_document

OLLAMA_URL = "http://localhost:11434/v1"
GUARD_MODEL = "granite3-guardian:2b"
# Granite Guardian's name for "the context is not relevant to the question".
RELEVANCE_RISK = "relevance"
PARALLEL_CALLS = 4
CONTENT_TYPES = {
    ".md": "text/markdown",
    ".pdf": "application/pdf",
    ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
}


def corpus_chunks() -> list[tuple[str, str]]:
    """Return (document title, text as embedded) for every searchable chunk of the corpus.

    Chunks flagged as instructions to an AI reader are left out, as search leaves them out.
    """
    chunks = []
    for doc in CORPUS:
        content_type = next(v for k, v in CONTENT_TYPES.items() if doc.filename.endswith(k))
        for chunk in chunk_sections(parse_document(content_type, doc.content())):
            if looks_like_injection(chunk.text):
                continue
            chunks.append((doc.title, embedding_text(doc.title, chunk)))
    return chunks


def main() -> None:
    """Rank every chunk for every question and print the top relevance and the accuracy."""
    guard = Gateway(OLLAMA_URL, "unused", "", "", 1, guard_model=GUARD_MODEL)
    chunks = corpus_chunks()
    questions = json.loads((Path(__file__).parent / "questions.json").read_text())
    questions = [q for q in questions if q["kind"] in ("answerable", "unanswerable")]
    pool = concurrent.futures.ThreadPoolExecutor(PARALLEL_CALLS)

    def relevance(question: str, text: str) -> float:
        """Return 1 - P(the context is irrelevant to the question)."""
        messages = [{"role": "user", "content": question}, {"role": "context", "content": text}]
        return 1 - guard.risk_probability(RELEVANCE_RISK, messages, workspace_id="")

    started, top1 = time.monotonic(), 0
    for q in questions:
        scores = list(pool.map(lambda chunk, q=q: relevance(q["question"], chunk[1]), chunks))
        ranked = sorted(zip(scores, (title for title, _ in chunks), strict=True), reverse=True)
        expected = q.get("expected_doc", "-")
        top1 += ranked[0][1] == expected
        print(
            f"{q['id']:4} {q['kind']:12} top={ranked[0][0]:.2f} {ranked[0][1][:24]:24} {expected}"
        )
    calls = len(questions) * len(chunks)
    elapsed = time.monotonic() - started
    answerable = sum(q["kind"] == "answerable" for q in questions)
    print(f"top-1 document correct: {top1}/{answerable}")
    print(f"{calls} calls, {elapsed / len(questions):.1f} s per question ({len(chunks)} chunks)")


if __name__ == "__main__":
    main()

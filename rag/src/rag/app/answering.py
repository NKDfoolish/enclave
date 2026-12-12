"""Answering a question from the documents the caller may read.

0. Ask the safety model whether the question is a jailbreak attempt or harmful; refuse it if so.
1. Embed the question (with the previous question, for follow-ups).
2. Search the workspace's chunks, filtered by the visibilities the Core API passed.
3. Check every hit against Postgres; drop documents that were deleted or unshared since.
4. Without relevant passages, say so without calling a model.
5. Otherwise stream the model's answer and report which sources it cited.
6. Ask the safety model whether the answer is supported by the sources it cited from.

Access is never decided by the model: it only ever sees passages that passed steps 2 and 3.
"""

import logging
from collections.abc import Iterator
from dataclasses import dataclass
from typing import Protocol

from opentelemetry import trace

from rag.domain.answer import (
    VISIBILITIES,
    CachedAnswer,
    Passage,
    Source,
    Turn,
    answer_cache_key,
    build_messages,
    cited_numbers,
    not_enough_information,
    number_sources,
    quoted_sources,
    retrieval_query,
)
from rag.domain.documents import GatewayError
from rag.domain.safety import (
    GROUNDEDNESS,
    QUESTION_RISK_THRESHOLDS,
    UNCHECKED,
    UNSUPPORTED,
    QuestionBlockedError,
    RiskVerdict,
    blocking_risk,
    support,
)
from rag.domain.sparse import SparseVector, query_vector

log = logging.getLogger("rag.answering")
# The OpenTelemetry API is a no-op until an entry point installs a provider.
tracer = trace.get_tracer("rag.answering")

# Search wider than top_k: some hits are dropped by the access check.
SEARCH_FACTOR = 3
MAX_QUESTION_CHARS = 4000
MAX_HISTORY_TURNS = 10


class Embedder(Protocol):
    """Turns texts into embedding vectors."""

    def embed(
        self, texts: list[str], input_type: str, workspace_id: str, request_id: str = ""
    ) -> list[list[float]]:
        """Return one vector per text, embedded for input_type ("query" or "passage")."""


class ChatModel(Protocol):
    """Streams a chat model's answer."""

    def stream_chat(
        self, messages: list[dict], workspace_id: str, request_id: str = ""
    ) -> Iterator[str]:
        """Yield the answer to messages piece by piece as it is generated."""


class RiskScorer(Protocol):
    """Asks a safety model how likely some messages are to carry a risk."""

    def risk_probability(
        self, risk: str, messages: list[dict], workspace_id: str, request_id: str = ""
    ) -> float:
        """Return the probability, from 0 to 1, that messages carry risk."""


class AnswerCache(Protocol):
    """Keeps finished answers by answer_cache_key."""

    def cached_answer(self, key: str) -> CachedAnswer | None:
        """Return the answer stored under key, or None."""

    def store_answer(self, key: str, answer: CachedAnswer) -> None:
        """Keep answer under key for a while."""


class PassageSearch(Protocol):
    """Finds the passages that best match a query's embedding and terms."""

    def search(
        self,
        vector: list[float],
        sparse: SparseVector,
        workspace_id: str,
        visibilities: list[str],
        limit: int,
    ) -> list[Passage]:
        """Return up to limit relevant passages of the workspace with one of the visibilities."""


class AccessCheck(Protocol):
    """Rechecks in Postgres which documents the caller may still read."""

    def visible_titles(
        self, workspace_id: str, document_ids: list[str], visibilities: list[str]
    ) -> dict[str, str]:
        """Return {document_id: title} for the documents that are still readable."""


@dataclass(frozen=True)
class Found:
    """A passage the caller may read, with its document's current title."""

    passage: Passage
    title: str


class Retriever:
    """Finds passages for a query among the documents a caller may read right now.

    Shared by answering and by the MCP search tool, so both apply the same filter: search
    limited to the workspace and visibilities (the store applies the relevance threshold), then
    a Postgres re-check.
    """

    def __init__(self, embedder: Embedder, search: PassageSearch, access: AccessCheck):
        self._embedder = embedder
        self._search = search
        self._access = access

    def passages(
        self,
        workspace_id: str,
        visibilities: list[str],
        query: str,
        limit: int,
        request_id: str = "",
    ) -> list[Found]:
        """Return up to limit readable passages for query, most relevant first."""
        with tracer.start_as_current_span("retrieve") as span:
            found = self._passages(workspace_id, visibilities, query, limit, request_id)
            span.set_attribute("enclave.passages", len(found))
            return found

    def _passages(
        self, workspace_id: str, visibilities: list[str], query: str, limit: int, request_id: str
    ) -> list[Found]:
        """Embed query, search by meaning and terms, recheck access (see passages)."""
        [vector] = self._embedder.embed(
            [query], input_type="query", workspace_id=workspace_id, request_id=request_id
        )
        relevant = self._search.search(
            vector, query_vector(query), workspace_id, visibilities, limit * SEARCH_FACTOR
        )
        titles = self._access.visible_titles(
            workspace_id, sorted({hit.document_id for hit in relevant}), visibilities
        )
        stale = [hit for hit in relevant if hit.document_id not in titles]
        if stale:
            # The vector store still had them; the index catches up when its message is handled.
            log.info("dropped %d passages from documents no longer visible", len(stale))
        allowed = [hit for hit in relevant if hit.document_id in titles]
        return [Found(hit, titles[hit.document_id]) for hit in allowed[:limit]]


@dataclass(frozen=True)
class Question:
    """A question from one user in one workspace, with the conversation so far."""

    workspace_id: str
    visibilities: list[str]
    text: str
    history: list[Turn]
    request_id: str = ""


@dataclass(frozen=True)
class SourcesFound:
    """The numbered passages the answer may cite; always the first event."""

    sources: list[Source]


@dataclass(frozen=True)
class AnswerText:
    """The next piece of answer text."""

    text: str


@dataclass(frozen=True)
class AnswerDone:
    """The end of the answer: the source numbers it cited, and whether the sources support it.

    support is SUPPORTED, UNSUPPORTED or UNCHECKED (rag.domain.safety).
    """

    cited: list[int]
    support: str = UNCHECKED
    # True when the answer was replayed from the answer cache instead of generated.
    from_cache: bool = False


AnswerEvent = SourcesFound | AnswerText | AnswerDone


class InvalidQuestionError(ValueError):
    """Raised when a question is empty, too long or malformed."""

    pass


class Answerer:
    """Answers questions from the documents the caller may read (retrieve, then generate)."""

    def __init__(
        self,
        embedder: Embedder,
        chat: ChatModel,
        search: PassageSearch,
        access: AccessCheck,
        top_k: int,
        guard: RiskScorer | None = None,
        cache: AnswerCache | None = None,
        model: str = "",
    ):
        # model is the chat alias, part of every answer cache key.
        self._chat = chat
        self._guard = guard
        self._cache = cache
        self._model = model
        self._retriever = Retriever(embedder, search, access)
        self._top_k = top_k

    def answer(self, question: Question) -> Iterator[AnswerEvent]:
        """Yield SourcesFound, then AnswerText pieces, then AnswerDone.

        Raises QuestionBlockedError before any event when the safety model refuses the question,
        and GatewayError when it cannot be asked: an unchecked question is not answered.
        Stopping the iteration early (the caller hung up) closes the model stream.
        """
        _validate(question)
        self._check_question(question)
        sources = self.retrieve(question)
        yield SourcesFound(sources)

        if not sources:
            yield AnswerText(not_enough_information(question.text))
            yield AnswerDone([])
            return

        # Only a first question is cached: with history, the model's input includes the
        # conversation, which is different every time.
        key = None
        if self._cache is not None and not question.history:
            key = answer_cache_key(question.workspace_id, question.text, sources, self._model)
            cached = self._cached_answer(key)
            trace.get_current_span().set_attribute("enclave.answer_cached", cached is not None)
            if cached is not None:
                yield AnswerText(cached.text)
                yield AnswerDone(cached.cited, cached.support, from_cache=True)
                return

        history = question.history[-MAX_HISTORY_TURNS:]
        messages = build_messages(question.text, sources, history)
        answer = []
        with tracer.start_as_current_span("generate") as span:
            for piece in self._chat.stream_chat(
                messages, question.workspace_id, question.request_id
            ):
                answer.append(piece)
                yield AnswerText(piece)
            cited = cited_numbers("".join(answer), len(sources))
            span.set_attribute("enclave.sources", len(sources))
            span.set_attribute("enclave.cited", len(cited))
        text = "".join(answer)
        support = self._support(question, sources, text, cited)
        if key is not None and support != UNSUPPORTED:
            # An answer its sources do not support is not repeated: asking again gets a new one.
            self._store_answer(key, CachedAnswer(text, cited, support))
        yield AnswerDone(cited, support)

    def retrieve(self, question: Question) -> list[Source]:
        """Return the top passages the caller may read, numbered, most relevant first."""
        query = retrieval_query(question.text, question.history)
        found = self._retriever.passages(
            question.workspace_id, question.visibilities, query, self._top_k, question.request_id
        )
        titles = {f.passage.document_id: f.title for f in found}
        return number_sources([f.passage for f in found], titles)

    def _cached_answer(self, key: str) -> CachedAnswer | None:
        """Return the cached answer for key, or None; a cache that cannot be read is a miss."""
        try:
            return self._cache.cached_answer(key)
        except Exception as exc:  # the cache only saves work; never fail an answer over it
            log.warning("answer cache unavailable: %s", exc)
            return None

    def _store_answer(self, key: str, answer: CachedAnswer) -> None:
        """Cache answer under key; a failure is logged and otherwise ignored."""
        try:
            self._cache.store_answer(key, answer)
        except Exception as exc:
            log.warning("store answer cache: %s", exc)

    def _check_question(self, question: Question) -> None:
        """Raise QuestionBlockedError if the safety model finds the question too risky."""
        if self._guard is None:
            return
        with tracer.start_as_current_span("guard question") as span:
            message = [{"role": "user", "content": question.text}]
            verdicts = [
                RiskVerdict(
                    risk,
                    self._guard.risk_probability(
                        risk, message, question.workspace_id, question.request_id
                    ),
                )
                for risk in QUESTION_RISK_THRESHOLDS
            ]
            for verdict in verdicts:
                span.set_attribute(f"enclave.guard.{verdict.risk}", round(verdict.probability, 3))
            blocked = blocking_risk(verdicts)
        if blocked is not None:
            raise QuestionBlockedError(blocked.risk, blocked.probability)

    def _support(
        self, question: Question, sources: list[Source], answer: str, cited: list[int]
    ) -> str:
        """Return whether the cited sources support the answer, or UNCHECKED.

        Fails open: the answer has already been shown, so a safety model that cannot be reached
        leaves it unchecked instead of failing the whole answer.
        """
        if self._guard is None or not cited:
            return UNCHECKED
        context = quoted_sources([source for source in sources if source.number in cited])
        # The safety model judges the last two turns (context, answer). The question goes first
        # because the gateway accepts no chat request without a user turn.
        messages = [
            {"role": "user", "content": question.text},
            {"role": "context", "content": context},
            {"role": "assistant", "content": answer},
        ]
        with tracer.start_as_current_span("guard answer") as span:
            try:
                probability = self._guard.risk_probability(
                    GROUNDEDNESS, messages, question.workspace_id, question.request_id
                )
            except GatewayError as exc:
                log.warning("groundedness check skipped: %s", exc)
                return UNCHECKED
            span.set_attribute("enclave.guard.groundedness", round(probability, 3))
        return support(probability)


def _validate(question: Question) -> None:
    """Raise InvalidQuestionError unless the question can be answered."""
    if not question.text.strip() or len(question.text) > MAX_QUESTION_CHARS:
        raise InvalidQuestionError(f"question must be 1-{MAX_QUESTION_CHARS} characters")
    if not question.visibilities or not set(question.visibilities) <= VISIBILITIES:
        raise InvalidQuestionError(
            "visibilities must be a non-empty subset of internal, client_common"
        )
    if any(turn.role not in ("user", "assistant") for turn in question.history):
        raise InvalidQuestionError("history roles must be user or assistant")

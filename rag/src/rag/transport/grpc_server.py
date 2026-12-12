"""The RagService gRPC server, called by the Core API only."""

import hmac
import logging
import time
from concurrent import futures

import grpc
from enclave.rag.v1 import rag_pb2, rag_pb2_grpc
from google.protobuf import any_pb2
from google.rpc import code_pb2, error_details_pb2, status_pb2
from grpc_status import rpc_status
from opentelemetry.instrumentation.grpc import server_interceptor

from rag.app.answering import (
    AnswerDone,
    Answerer,
    AnswerText,
    InvalidQuestionError,
    Question,
    SourcesFound,
)
from rag.app.library import (
    DocumentUnavailableError,
    InvalidRequestError,
    Library,
    SearchRequest,
    TextRequest,
)
from rag.domain.answer import Turn
from rag.domain.documents import BudgetExceededError, GatewayError, ParseError, RateLimitedError
from rag.domain.safety import QuestionBlockedError
from rag.transport import metrics

SERVICE_NAME = "rag"
# google.rpc.ErrorInfo of a refused question; the Core API matches on both.
ERROR_DOMAIN = "rag.enclave"
BLOCKED_REASON = "QUESTION_BLOCKED"
BUDGET_REASON = "BUDGET_EXCEEDED"

log = logging.getLogger("rag.grpc")


class RagService(rag_pb2_grpc.RagServiceServicer):
    """The gRPC RagService: Ping, streamed Answer, Search and DocumentText."""

    def __init__(
        self, answerer: Answerer | None, service_token: str, library: Library | None = None
    ):
        if not service_token:
            raise ValueError("empty RAG service token")
        self._authorization = ("Bearer " + service_token).encode()
        # None only in tests that exercise other methods alone.
        self._answerer = answerer
        self._library = library

    def _authenticate(self, context: grpc.ServicerContext) -> None:
        """Abort the call unless it carries the Core API's service token."""
        authorization = dict(context.invocation_metadata()).get("authorization", "")
        if not hmac.compare_digest(authorization.encode(), self._authorization):
            context.abort(grpc.StatusCode.UNAUTHENTICATED, "invalid service credential")

    def Ping(self, request: rag_pb2.PingRequest, context: grpc.ServicerContext):  # noqa: N802 (gRPC name)
        """Echo the message back; used to check the service is reachable."""
        return rag_pb2.PingResponse(message=request.message, service=SERVICE_NAME)

    def Answer(self, request: rag_pb2.AnswerRequest, context: grpc.ServicerContext):  # noqa: N802 (gRPC name)
        """Check the service token, then stream the answer events for a question."""
        self._authenticate(context)
        question = Question(
            workspace_id=request.workspace_id,
            visibilities=list(request.visibilities),
            text=request.question,
            history=[Turn(turn.role, turn.content) for turn in request.history],
            request_id=request.request_id,
        )
        events = self._answerer.answer(question)
        started = time.monotonic()
        outcome = "answered"
        try:
            for event in events:
                if not context.is_active():
                    # The Core API cancelled (its caller hung up). Closing the generator
                    # closes the model stream, which tells the gateway to stop the provider.
                    log.info("answer %s cancelled by the caller", request.request_id)
                    outcome = "cancelled"
                    return
                if isinstance(event, SourcesFound) and not event.sources:
                    outcome = "no_sources"
                if isinstance(event, AnswerDone):
                    metrics.ANSWER_SUPPORT.labels(event.support).inc()
                    if outcome != "no_sources":
                        metrics.ANSWER_CACHE.labels("hit" if event.from_cache else "miss").inc()
                yield _to_proto(event)
        except InvalidQuestionError as exc:
            outcome = "invalid"
            context.abort(grpc.StatusCode.INVALID_ARGUMENT, str(exc))
        except QuestionBlockedError as exc:
            outcome = "blocked"
            log.info("answer %s: %s", request.request_id, exc)
            _abort_blocked(context, exc.risk)
        except GatewayError as exc:
            # Not retryable means a setting blocks the call (e.g. the workspace allows no
            # provider for the model): the Core API reports it instead of retrying.
            outcome = metrics.gateway_outcome(exc)
            log.warning("answer %s: %s", request.request_id, exc)
            _abort_for_gateway(context, exc)
        finally:
            events.close()
            metrics.ANSWERS.labels(outcome).inc()
            metrics.ANSWER_SECONDS.observe(time.monotonic() - started)

    def Search(self, request: rag_pb2.SearchRequest, context: grpc.ServicerContext):  # noqa: N802 (gRPC name)
        """Check the service token, then return the readable passages for a query."""
        self._authenticate(context)
        search = SearchRequest(
            workspace_id=request.workspace_id,
            visibilities=list(request.visibilities),
            query=request.query,
            limit=request.limit,
            request_id=request.request_id,
        )
        try:
            found = self._library.search(search)
        except InvalidRequestError as exc:
            metrics.SEARCHES.labels("invalid").inc()
            context.abort(grpc.StatusCode.INVALID_ARGUMENT, str(exc))
        except GatewayError as exc:
            metrics.SEARCHES.labels(metrics.gateway_outcome(exc)).inc()
            log.warning("search %s: %s", request.request_id, exc)
            _abort_for_gateway(context, exc)
        metrics.SEARCHES.labels("ok").inc()
        return rag_pb2.SearchResponse(
            passages=[
                rag_pb2.Passage(
                    document_id=f.passage.document_id,
                    title=f.title,
                    page=f.passage.page,
                    section=f.passage.heading,
                    text=f.passage.text,
                    score=f.passage.score,
                )
                for f in found
            ]
        )

    def DocumentText(self, request: rag_pb2.DocumentTextRequest, context: grpc.ServicerContext):  # noqa: N802 (gRPC name)
        """Check the service token, then return a readable document's text."""
        self._authenticate(context)
        text_request = TextRequest(
            workspace_id=request.workspace_id,
            document_id=request.document_id,
            visibilities=list(request.visibilities),
            max_chars=request.max_chars,
            request_id=request.request_id,
        )
        try:
            text = self._library.document_text(text_request)
        except InvalidRequestError as exc:
            context.abort(grpc.StatusCode.INVALID_ARGUMENT, str(exc))
        except DocumentUnavailableError:
            context.abort(grpc.StatusCode.NOT_FOUND, "document not found")
        except ParseError as exc:
            context.abort(grpc.StatusCode.FAILED_PRECONDITION, f"document cannot be read: {exc}")
        return rag_pb2.DocumentTextResponse(
            title=text.title,
            truncated=text.truncated,
            sections=[
                rag_pb2.Section(page=s.page, heading=s.heading, text=s.text) for s in text.sections
            ],
        )


def _abort_for_gateway(context: grpc.ServicerContext, exc: GatewayError) -> None:
    """End the call with the status that tells the Core API what to do about a gateway failure.

    RESOURCE_EXHAUSTED carries a google.rpc.RetryInfo detail with the wait the gateway asked
    for; UNAVAILABLE means retry later; FAILED_PRECONDITION means a setting blocks the call, with
    an ErrorInfo of reason BUDGET_EXCEEDED when that setting is the workspace's monthly budget.
    """
    if isinstance(exc, BudgetExceededError):
        error_info = error_details_pb2.ErrorInfo(reason=BUDGET_REASON, domain=ERROR_DOMAIN)
        detail = any_pb2.Any()
        detail.Pack(error_info)
        context.abort_with_status(
            rpc_status.to_status(
                status_pb2.Status(
                    code=code_pb2.FAILED_PRECONDITION,
                    message="the workspace has used its monthly AI budget",
                    details=[detail],
                )
            )
        )
    elif isinstance(exc, RateLimitedError):
        retry_info = error_details_pb2.RetryInfo()
        retry_info.retry_delay.FromSeconds(exc.retry_after_s)
        detail = any_pb2.Any()
        detail.Pack(retry_info)
        context.abort_with_status(
            rpc_status.to_status(
                status_pb2.Status(
                    code=code_pb2.RESOURCE_EXHAUSTED,
                    message="workspace rate limit exceeded",
                    details=[detail],
                )
            )
        )
    elif exc.retryable:
        context.abort(grpc.StatusCode.UNAVAILABLE, str(exc))
    else:
        context.abort(grpc.StatusCode.FAILED_PRECONDITION, str(exc))


def _abort_blocked(context: grpc.ServicerContext, risk: str) -> None:
    """End the call with INVALID_ARGUMENT and an ErrorInfo saying the safety model refused it.

    The reason tells the Core API this is not a malformed request; the message stays generic so
    nobody learns how close an attempt came to passing.
    """
    error_info = error_details_pb2.ErrorInfo(
        reason=BLOCKED_REASON, domain=ERROR_DOMAIN, metadata={"risk": risk}
    )
    detail = any_pb2.Any()
    detail.Pack(error_info)
    context.abort_with_status(
        rpc_status.to_status(
            status_pb2.Status(
                code=code_pb2.INVALID_ARGUMENT,
                message="the question was refused by the safety check",
                details=[detail],
            )
        )
    )


def _to_proto(event) -> rag_pb2.AnswerResponse:
    """Convert an answer event into its protobuf message."""
    if isinstance(event, SourcesFound):
        return rag_pb2.AnswerResponse(
            sources=rag_pb2.Sources(
                sources=[
                    rag_pb2.Source(
                        number=source.number,
                        document_id=source.document_id,
                        title=source.title,
                        page=source.page,
                        section=source.section,
                        snippet=source.snippet,
                    )
                    for source in event.sources
                ]
            )
        )
    if isinstance(event, AnswerText):
        return rag_pb2.AnswerResponse(delta=event.text)
    return rag_pb2.AnswerResponse(done=rag_pb2.Done(cited=event.cited, support=event.support))


def build_server(
    addr: str,
    answerer: Answerer | None,
    service_token: str,
    library: Library | None = None,
    max_workers: int = 10,
) -> tuple[grpc.Server, int]:
    """Create a gRPC server bound to addr. Returns the server and the bound port.

    The OpenTelemetry interceptor starts a server span per call and continues the trace the
    Core API sent in the call's metadata.
    """
    server = grpc.server(
        futures.ThreadPoolExecutor(max_workers=max_workers), interceptors=[server_interceptor()]
    )
    servicer = RagService(answerer, service_token, library)
    rag_pb2_grpc.add_RagServiceServicer_to_server(servicer, server)
    port = server.add_insecure_port(addr)
    return server, port

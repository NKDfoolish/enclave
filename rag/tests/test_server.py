import threading

import grpc
import pytest
from enclave.rag.v1 import rag_pb2, rag_pb2_grpc
from google.rpc import error_details_pb2
from grpc_status import rpc_status

from rag.app.answering import AnswerDone, AnswerText, Found, InvalidQuestionError, SourcesFound
from rag.app.library import DocumentText, DocumentUnavailableError, InvalidRequestError
from rag.domain.answer import Passage, Source
from rag.domain.chunks import Section
from rag.domain.documents import BudgetExceededError, GatewayError, RateLimitedError
from rag.domain.safety import QuestionBlockedError
from rag.transport.grpc_server import build_server

AUTH = (("authorization", "Bearer test-secret"),)


class FakeAnswerer:
    def __init__(self, events=(), error: Exception | None = None, endless: bool = False):
        self.events = list(events)
        self.error = error
        self.endless = endless
        self.question = None
        self.closed = threading.Event()

    def answer(self, question):
        self.question = question
        try:
            if self.error:
                raise self.error
            yield from self.events
            while self.endless:
                yield AnswerText("more ")
        finally:
            self.closed.set()


@pytest.fixture
def serve():
    servers = []

    def start(answerer=None, library=None):
        server, port = build_server("127.0.0.1:0", answerer, "test-secret", library)
        server.start()
        servers.append(server)
        channel = grpc.insecure_channel(f"127.0.0.1:{port}")
        return rag_pb2_grpc.RagServiceStub(channel)

    yield start
    for server in servers:
        server.stop(grace=None)


def ask(**fields) -> rag_pb2.AnswerRequest:
    request = rag_pb2.AnswerRequest(
        workspace_id="ws-1", visibilities=["client_common"], question="Refunds?", request_id="r1"
    )
    request.history.add(role="user", content="Hi")
    for key, value in fields.items():
        setattr(request, key, value)
    return request


def test_ping_echoes_message(serve):
    resp = serve().Ping(rag_pb2.PingRequest(message="hello"), timeout=2)

    assert resp.message == "hello"
    assert resp.service == "rag"


@pytest.mark.parametrize("metadata", [(), (("authorization", "Bearer wrong"),)])
def test_answer_rejects_untrusted_callers(serve, metadata):
    answerer = FakeAnswerer()
    with pytest.raises(grpc.RpcError) as raised:
        list(serve(answerer).Answer(ask(), metadata=metadata, timeout=2))
    assert raised.value.code() == grpc.StatusCode.UNAUTHENTICATED
    assert answerer.question is None


def test_answer_streams_events_in_order(serve):
    source = Source(1, "doc-a", "Support policy", 2, "Refunds", "Refunds take 14 days.")
    answerer = FakeAnswerer(
        [
            SourcesFound([source]),
            AnswerText("14 days "),
            AnswerText("[1]."),
            AnswerDone([1], "unsupported"),
        ]
    )

    responses = list(serve(answerer).Answer(ask(), metadata=AUTH, timeout=5))

    assert [r.WhichOneof("event") for r in responses] == ["sources", "delta", "delta", "done"]
    assert responses[0].sources.sources[0].title == "Support policy"
    assert responses[0].sources.sources[0].page == 2
    assert "".join(r.delta for r in responses[1:3]) == "14 days [1]."
    assert list(responses[3].done.cited) == [1]
    assert responses[3].done.support == "unsupported"
    assert answerer.question.visibilities == ["client_common"]
    assert answerer.question.history[0].content == "Hi"


@pytest.mark.parametrize(
    ("error", "code"),
    [
        (
            InvalidQuestionError("question must be 1-4000 characters"),
            grpc.StatusCode.INVALID_ARGUMENT,
        ),
        (GatewayError("chat: gateway answered 503", retryable=True), grpc.StatusCode.UNAVAILABLE),
        (
            GatewayError("chat: 403 provider_not_allowed", retryable=False),
            grpc.StatusCode.FAILED_PRECONDITION,
        ),
    ],
)
def test_errors_map_to_status_codes(serve, error, code):
    with pytest.raises(grpc.RpcError) as raised:
        list(serve(FakeAnswerer(error=error)).Answer(ask(), metadata=AUTH, timeout=5))

    assert raised.value.code() == code


def test_a_blocked_question_is_invalid_argument_with_the_reason(serve):
    error = QuestionBlockedError("jailbreak", 0.99)

    with pytest.raises(grpc.RpcError) as raised:
        list(serve(FakeAnswerer(error=error)).Answer(ask(), metadata=AUTH, timeout=5))

    assert raised.value.code() == grpc.StatusCode.INVALID_ARGUMENT
    [detail] = rpc_status.from_call(raised.value).details
    info = error_details_pb2.ErrorInfo()
    assert detail.Unpack(info)
    assert (info.reason, info.metadata["risk"]) == ("QUESTION_BLOCKED", "jailbreak")
    assert "0.99" not in raised.value.details(), "how close it came stays private"


def test_an_answer_over_budget_is_failed_precondition_with_the_reason(serve):
    error = BudgetExceededError("chat: gateway answered 402 budget_exceeded")

    with pytest.raises(grpc.RpcError) as raised:
        list(serve(FakeAnswerer(error=error)).Answer(ask(), metadata=AUTH, timeout=5))

    assert raised.value.code() == grpc.StatusCode.FAILED_PRECONDITION
    [detail] = rpc_status.from_call(raised.value).details
    info = error_details_pb2.ErrorInfo()
    assert detail.Unpack(info)
    assert info.reason == "BUDGET_EXCEEDED"


def retry_delay_s(error: grpc.RpcError) -> int:
    status = rpc_status.from_call(error)
    [detail] = status.details
    info = error_details_pb2.RetryInfo()
    assert detail.Unpack(info)
    return info.retry_delay.seconds


def test_rate_limited_answer_is_resource_exhausted_with_retry_delay(serve):
    error = RateLimitedError("chat: gateway answered 429 rate_limited", retry_after_s=7)

    with pytest.raises(grpc.RpcError) as raised:
        list(serve(FakeAnswerer(error=error)).Answer(ask(), metadata=AUTH, timeout=5))

    assert raised.value.code() == grpc.StatusCode.RESOURCE_EXHAUSTED
    assert retry_delay_s(raised.value) == 7


def test_rate_limited_search_is_resource_exhausted_with_retry_delay(serve):
    stub = serve(library=FakeLibrary(RateLimitedError("embed: 429", retry_after_s=3)))

    with pytest.raises(grpc.RpcError) as raised:
        stub.Search(search_request(), metadata=AUTH)

    assert raised.value.code() == grpc.StatusCode.RESOURCE_EXHAUSTED
    assert retry_delay_s(raised.value) == 3


def test_cancelling_the_call_stops_the_answer(serve):
    answerer = FakeAnswerer([SourcesFound([])], endless=True)
    call = serve(answerer).Answer(ask(), metadata=AUTH, timeout=10)

    next(call)  # sources arrived; the answer keeps streaming
    call.cancel()  # the Core API's caller hung up

    assert answerer.closed.wait(timeout=5), "the answer generator (and its model stream) must close"


class FakeLibrary:
    def __init__(self, error: Exception | None = None):
        self.error = error
        self.requests = []

    def search(self, request):
        self.requests.append(request)
        if self.error:
            raise self.error
        hit = Passage("doc-a", 3, "Refunds take 14 days.", page=2, heading="Refunds", score=0.8)
        return [Found(hit, "Refund policy")]

    def document_text(self, request):
        self.requests.append(request)
        if self.error:
            raise self.error
        return DocumentText("Refund policy", [Section("Refunds take 14 days.", 1, "")], False)


def search_request(**fields) -> rag_pb2.SearchRequest:
    request = rag_pb2.SearchRequest(
        workspace_id="ws-1", visibilities=["client_common"], query="refunds", limit=5
    )
    for key, value in fields.items():
        setattr(request, key, value)
    return request


def test_search_returns_passages_with_titles(serve):
    library = FakeLibrary()
    stub = serve(library=library)

    response = stub.Search(search_request(), metadata=AUTH)

    [found] = response.passages
    assert (found.document_id, found.title, found.page, found.section) == (
        "doc-a",
        "Refund policy",
        2,
        "Refunds",
    )
    assert found.score == pytest.approx(0.8)
    assert library.requests[0].visibilities == ["client_common"]


def test_document_text_returns_sections(serve):
    stub = serve(library=FakeLibrary())

    response = stub.DocumentText(
        rag_pb2.DocumentTextRequest(
            workspace_id="ws-1", document_id="doc-a", visibilities=["client_common"], max_chars=99
        ),
        metadata=AUTH,
    )

    assert response.title == "Refund policy"
    assert [s.text for s in response.sections] == ["Refunds take 14 days."]
    assert not response.truncated


@pytest.mark.parametrize(
    ("error", "code"),
    [
        (InvalidRequestError("limit must be 1-20"), grpc.StatusCode.INVALID_ARGUMENT),
        (DocumentUnavailableError("doc-a"), grpc.StatusCode.NOT_FOUND),
        (GatewayError("down", retryable=True), grpc.StatusCode.UNAVAILABLE),
    ],
)
def test_library_errors_map_to_status_codes(serve, error, code):
    stub = serve(library=FakeLibrary(error))
    call = (
        (lambda: stub.Search(search_request(), metadata=AUTH))
        if not isinstance(error, DocumentUnavailableError)
        else (
            lambda: stub.DocumentText(
                rag_pb2.DocumentTextRequest(
                    workspace_id="ws-1", document_id="doc-a", visibilities=["internal"], max_chars=9
                ),
                metadata=AUTH,
            )
        )
    )

    with pytest.raises(grpc.RpcError) as raised:
        call()
    assert raised.value.code() == code


@pytest.mark.parametrize("method", ["Search", "DocumentText"])
def test_tool_methods_require_the_service_token(serve, method):
    stub = serve(library=FakeLibrary())
    request = (
        search_request() if method == "Search" else rag_pb2.DocumentTextRequest(document_id="d")
    )

    with pytest.raises(grpc.RpcError) as raised:
        getattr(stub, method)(request, metadata=(("authorization", "Bearer wrong"),))
    assert raised.value.code() == grpc.StatusCode.UNAUTHENTICATED

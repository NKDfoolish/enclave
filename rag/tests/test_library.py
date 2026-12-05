import pytest

from rag.app.answering import Retriever
from rag.app.library import (
    DocumentUnavailableError,
    InvalidRequestError,
    Library,
    SearchRequest,
    TextRequest,
)
from rag.domain.chunks import Section
from rag.domain.documents import DocumentRecord, FileMissingError
from tests.test_answering import FakeAccess, FakeEmbedder, FakeSearch, passage

WORKSPACE = "ws-1"
CLIENT = ["client_common"]


def record(visibility="client_common", status="ready", workspace=WORKSPACE) -> DocumentRecord:
    return DocumentRecord(
        "doc-a", workspace, "Refund policy", "text/markdown", "key-a", visibility, status, b""
    )


class FakeDocuments:
    def __init__(self, row: DocumentRecord | None):
        self.row = row

    def get(self, document_id):
        return self.row if self.row and self.row.id == document_id else None


class FakeFiles:
    def __init__(self, missing=False):
        self.missing = missing

    def read(self, key):
        if self.missing:
            raise FileMissingError(key)
        return b"ignored by the fake parser"


def parse(content_type, data):
    return [Section("a" * 10, heading="One"), Section("b" * 10, heading="Two")]


def library(row=None, hits=(), titles=None, files=None):
    retriever = Retriever(FakeEmbedder(), FakeSearch(list(hits)), FakeAccess(titles or {}), 0.5)
    return Library(retriever, FakeDocuments(row), files or FakeFiles(), parse)


def test_search_keeps_only_relevant_and_still_readable_passages():
    hits = [passage("doc-a", 0.9), passage("doc-gone", 0.8), passage("doc-b", 0.2)]
    sut = library(hits=hits, titles={"doc-a": "Refund policy", "doc-b": "Low score"})

    found = sut.search(SearchRequest(WORKSPACE, CLIENT, "refunds", 5))

    assert [(f.passage.document_id, f.title) for f in found] == [("doc-a", "Refund policy")]


@pytest.mark.parametrize(
    "request_",
    [
        SearchRequest(WORKSPACE, CLIENT, "  ", 5),
        SearchRequest(WORKSPACE, CLIENT, "refunds", 0),
        SearchRequest(WORKSPACE, CLIENT, "refunds", 21),
        SearchRequest(WORKSPACE, [], "refunds", 5),
        SearchRequest(WORKSPACE, ["secret"], "refunds", 5),
    ],
)
def test_search_rejects_invalid_requests(request_):
    with pytest.raises(InvalidRequestError):
        library().search(request_)


def test_document_text_returns_sections():
    text = library(row=record()).document_text(TextRequest(WORKSPACE, "doc-a", CLIENT, 1000))

    assert text.title == "Refund policy"
    assert [s.heading for s in text.sections] == ["One", "Two"]
    assert not text.truncated


def test_document_text_cuts_at_max_chars():
    text = library(row=record()).document_text(TextRequest(WORKSPACE, "doc-a", CLIENT, 15))

    assert [s.text for s in text.sections] == ["a" * 10, "b" * 5]
    assert text.truncated


@pytest.mark.parametrize(
    ("row", "files"),
    [
        (None, None),  # deleted or never existed
        (record(workspace="ws-other"), None),  # another tenant's document
        (record(visibility="internal"), None),  # a client asking for an internal document
        (record(status="processing"), None),  # not checked yet
        (record(), FakeFiles(missing=True)),  # file deleted meanwhile
    ],
)
def test_document_text_hides_every_unavailable_document_the_same_way(row, files):
    with pytest.raises(DocumentUnavailableError):
        library(row=row, files=files).document_text(TextRequest(WORKSPACE, "doc-a", CLIENT, 1000))

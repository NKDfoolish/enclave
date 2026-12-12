import json

import httpx

from benchmark.client import ModelServer


def _sse(*events: dict) -> bytes:
    lines = [f"data: {json.dumps(e)}\n\n" for e in events] + ["data: [DONE]\n\n"]
    return "".join(lines).encode()


def _server(handler) -> ModelServer:
    server = ModelServer("http://model/v1", "secret")
    server._http = httpx.Client(base_url="http://model/v1", transport=httpx.MockTransport(handler))
    return server


def test_stream_chat_prefers_reported_usage():
    def handler(request: httpx.Request) -> httpx.Response:
        body = json.loads(request.content)
        assert body["stream"] is True and body["stream_options"] == {"include_usage": True}
        return httpx.Response(
            200,
            content=_sse(
                {"choices": [{"delta": {"role": "assistant"}}]},
                {"choices": [{"delta": {"content": "Hel"}}]},
                {"choices": [{"delta": {"content": "lo"}}]},
                {"choices": [], "usage": {"completion_tokens": 7}},
            ),
        )

    sample = _server(handler).stream_chat("enclave-chat", "hi", 16)
    assert sample.output_tokens == 7
    assert 0 < sample.first_token_s <= sample.total_s


def test_stream_chat_counts_chunks_without_usage():
    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200,
            content=_sse(
                {"choices": [{"delta": {"content": "a"}}]},
                {"choices": [{"delta": {"content": "b"}}]},
            ),
        )

    assert _server(handler).stream_chat("m", "hi", 16).output_tokens == 2


def test_embed_reports_dimensions():
    def handler(request: httpx.Request) -> httpx.Response:
        texts = json.loads(request.content)["input"]
        return httpx.Response(200, json={"data": [{"embedding": [0.1, 0.2, 0.3]} for _ in texts]})

    sample = _server(handler).embed("enclave-embed", ["x", "y"])
    assert (sample.texts, sample.dimensions) == (2, 3)

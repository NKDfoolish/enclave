"""Traces and metrics for the RAG processes (the gRPC server and the ingestion worker).

Traces go to the OpenTelemetry collector over OTLP when OTEL_EXPORTER_OTLP_ENDPOINT is set;
the W3C trace-context propagator is installed either way, so a trace that comes in over gRPC
continues in the calls to the gateway and Qdrant. Metrics are served by prometheus_client on
a listener of their own.

Nothing here records content: span and metric attributes are names, IDs, counts, durations
and outcomes, never questions, passages or answers.
"""

import logging
import os
from collections.abc import Callable

from opentelemetry import propagate, trace
from opentelemetry.exporter.otlp.proto.grpc.trace_exporter import OTLPSpanExporter
from opentelemetry.instrumentation.httpx import HTTPXClientInstrumentor
from opentelemetry.propagators.composite import CompositePropagator
from opentelemetry.sdk.resources import SERVICE_NAME, Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor
from opentelemetry.trace.propagation.tracecontext import TraceContextTextMapPropagator
from prometheus_client import start_http_server

LOG_FORMAT = "%(asctime)s %(levelname)s %(name)s trace_id=%(trace_id)s %(message)s"


def setup_tracing(service: str) -> Callable[[], None]:
    """Install the tracer provider and httpx instrumentation; return a flush-on-exit function.

    qdrant-client's httpx calls then get a client span each ("POST localhost:6333"). The
    gateway client adds the traceparent itself (infra/gateway.py): openai sends through
    httpx2, which this instrumentation does not patch. OpenTelemetry's provider is
    process-wide by design; this is the one place that sets it.
    """
    propagate.set_global_textmap(CompositePropagator([TraceContextTextMapPropagator()]))
    HTTPXClientInstrumentor().instrument(request_hook=_name_client_span)
    if not os.environ.get("OTEL_EXPORTER_OTLP_ENDPOINT"):
        return lambda: None
    provider = TracerProvider(resource=Resource.create({SERVICE_NAME: service}))
    # The exporter reads the endpoint from OTEL_EXPORTER_OTLP_ENDPOINT; batching keeps
    # exporting off the request path.
    provider.add_span_processor(BatchSpanProcessor(OTLPSpanExporter()))
    trace.set_tracer_provider(provider)
    return provider.shutdown


def _name_client_span(span, request) -> None:
    """Name an httpx client span "METHOD host:port" (never the path, which holds IDs)."""
    method = request.method
    if isinstance(method, bytes):
        method = method.decode()
    span.update_name(f"{method} {request.url.host}:{request.url.port}")


def setup_logging() -> None:
    """Log in the usual text format, with the current trace ID on every line ("-" if none)."""
    handler = logging.StreamHandler()
    handler.addFilter(_add_trace_id)
    handler.setFormatter(logging.Formatter(LOG_FORMAT))
    logging.basicConfig(level=logging.INFO, handlers=[handler])


def _add_trace_id(record: logging.LogRecord) -> bool:
    """Set record.trace_id from the span active where the record was logged."""
    span_context = trace.get_current_span().get_span_context()
    record.trace_id = format(span_context.trace_id, "032x") if span_context.is_valid else "-"
    return True


def serve_metrics(addr: str) -> None:
    """Serve Prometheus metrics at http://addr/metrics in a background thread."""
    host, _, port = addr.rpartition(":")
    start_http_server(int(port), addr=host or "127.0.0.1")

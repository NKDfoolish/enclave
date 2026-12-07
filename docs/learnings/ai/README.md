# AI engineering deep dives

One page per technique Enclave uses around its models (the models themselves are in Parts 3–7).
Each page has the same parts as the [infrastructure deep dives](../infrastructure/README.md):
what it is, how it works inside, how Enclave uses it, other features, alternatives, how to look
inside it, pitfalls, and questions to test yourself.

| Page | Technique | Used for |
|---|---|---|
| [hybrid-search.md](hybrid-search.md) | BM25 sparse vectors, IDF in Qdrant, reciprocal rank fusion, stop words, rerankers (measured, not adopted) | finding passages by meaning and by exact terms |
| [caching.md](caching.md) | Exact-match caches keyed by every input, content addressing, partial batch hits, semantic and prefix caching compared | embeddings in the gateway, first-question answers in the RAG service |
| [cost-control.md](cost-control.md) | Metering in integer micro-dollars, soft vs hard caps, degrading to free models, one error through four protocols | the monthly budget per workspace |
| [guardrails.md](guardrails.md) | Safety classifiers (Granite Guardian), logprob thresholds, prompt injection, groundedness, PII redaction | refusing attacks, flagging poisoned documents, warning on unsupported answers, keeping personal data inside |

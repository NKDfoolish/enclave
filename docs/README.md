# Enclave documentation

Where to find what. Organised by what the reader needs
([Diátaxis](https://diataxis.fr/): explanation, reference, how-to), with reading paths for the
most common readers.

## Reading paths

**10 minutes: understand the system** (a reviewer, an interviewer)

1. [architecture.md](architecture.md) §1 Goals, §3 System context, §4 Containers.
2. [architecture.md](architecture.md) §5 How the containers work together.
3. One end-to-end flow: [Ask a question](flows/chat.md#44-ask-a-question).

**1 hour: ready to change code** (a new developer)

1. All of [architecture.md](architecture.md), including cross-cutting concepts and failure modes.
2. [components.md](components.md): the layering rule and the service you will work on.
3. [conventions.md](conventions.md): how code here is written.
4. The [flows](flows/README.md) and [ADRs](adr/README.md) of that area, and its tables in
   [database.md](database.md).
5. [README](../README.md#getting-started): run everything locally.

## Map

| Document | Kind | Answers |
|---|---|---|
| [architecture.md](architecture.md) | explanation | What is Enclave, for whom, which processes and stores, how they interact, deployment, security, consistency, failure modes, measured quality, risks, glossary |
| [components.md](components.md) | explanation + reference | What is inside each service, which layer depends on which, the domain model, the contracts between services |
| [flows/](flows/README.md) | reference | Exactly what happens, step by step, for each runtime flow (sequence diagrams, numbered across files) |
| [database.md](database.md) | reference | Every Postgres table and column, Redis key, Qdrant payload field and storage object: meaning and owner |
| [adr/](adr/README.md) | explanation | Why each significant decision was taken, and what was rejected |
| [conventions.md](conventions.md) | reference | Naming (verb vs noun, interfaces), layout, doc comments, API, error, test and commit rules; enforced by `make lint` |
| [inference/README.md](../inference/README.md) | how-to | Run the self-hosted models: Ollama stand-in, renting a GPU, vLLM, tunnel, benchmark |
| [mcp/README.md](../mcp/README.md) | how-to | Run the MCP server, create a token, connect Claude Code, Claude Desktop or MCP Inspector |
| [agent/README.md](../agent/README.md) | how-to | Run the agent service, what each task status means, the guarantees, the evaluation |
| [README](../README.md) | how-to + reference | Prerequisites, running locally, `make` targets, endpoint list |
| [runbooks/](runbooks/README.md) | how-to | What to do when an alert fires (dead jobs), how to back up, test a restore and recover, how agent run state is cleaned up |
| [learnings/](learnings/) | journal | Per-part notes: what was built, concepts, bugs hit, measurements, interview questions |
| [learnings/ai/](learnings/ai/README.md) | explanation | Deep dive per AI technique around the models (guardrails: safety classifiers, logprobs, prompt injection, groundedness, PII redaction): how it works, how Enclave uses it, alternatives, pitfalls |
| [learnings/infrastructure/](learnings/infrastructure/README.md) | explanation | Deep dive per tool (Postgres, Redis, Qdrant, object storage, gRPC, Docker, sqlc and goose): how it works inside, how Enclave uses it, other features, alternatives, commands, pitfalls |
| [ENCLAVE_PLAN_EN.md](../ENCLAVE_PLAN_EN.md) | plan | The roadmap, part by part |

## Keeping the docs true

Docs change in the same commit as the code they describe ([CLAUDE.md](../CLAUDE.md)):

| When you change... | Update |
|---|---|
| a runtime flow (new route, job, step or error branch) | its file in [flows/](flows/README.md) and the index table |
| a migration, Redis key or Qdrant payload | [database.md](database.md) |
| a container, a dependency between services, or a cross-cutting rule | [architecture.md](architecture.md) |
| a package or a dependency between contexts | [components.md](components.md) |
| a significant decision | a new [ADR](adr/README.md) |

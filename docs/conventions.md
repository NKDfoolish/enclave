# Coding conventions

Code in this repo should be easy to read, review and change. The rules below are taken from the
references each language community treats as standard, and written down so every file follows
the same ones. When in doubt, choose the explicit, boring option.

Sources: [Effective Go](https://go.dev/doc/effective_go),
[Go Code Review Comments](https://go.dev/wiki/CodeReviewComments),
[Google Go Style Guide](https://google.github.io/styleguide/go/) (decisions and best practices),
[PEP 8](https://peps.python.org/pep-0008/), [PEP 257](https://peps.python.org/pep-0257/),
[Google Python Style Guide](https://google.github.io/styleguide/pyguide.html).

Checked by `make lint`: golangci-lint, `scripts/doccheck` (Go doc comments), ruff with the
`E F I UP B N D SIM RUF` rule sets, and `scripts/pydoccheck.py` (Python docstrings).

## 1. General

- **Explicit over clever.** A reader should understand a function top to bottom without jumping
  through layers of indirection.
- **No speculative abstraction.** Write concrete code first. Extract an interface, helper or
  generic only when a second real use appears (another implementation, a test fake, a repeated
  block). Three similar lines are better than a premature abstraction.
- **One job per function.** Handle errors and edge cases first, return early, and leave the
  happy path unindented. A function fits on one screen; nesting stays under about three levels.
- **Every function has a short doc comment** saying what it does, exported or not (section 4).
  Other comments explain *why*, never what the next line already says.
- **Names describe intent.** `pendingInvitations`, not `list2`; `expiresAt`, not `t`.

## 2. Naming

### 2.1 Verb or noun?

One rule for functions, methods and interface methods, in both languages:

| The function... | Name it with | Go examples | Python examples |
|---|---|---|---|
| returns a value and changes nothing (a query) | a **noun** for what it returns | `Members`, `UserByEmail`, `OpenInvitations`, `Policy` | `visible_titles`, `index_state`, `collection_name` |
| answers yes/no | `Is`/`Has`/`Can` + adjective or noun | `IsFamilyRevoked`, `CanManage`, `hasEmbedder` | `is_searchable`, `all_indexed` |
| changes state or has an effect (a command) | a **verb** (+ noun) | `CreateWorkspace`, `RevokeInvitation`, `MarkReady`, `Close` | `replace_document`, `publish`, `ack` |
| converts one type to another | `newX` / `toX` / `ParseX` | `newMessageResponse`, `toConversation`, `ParseRole` | `_to_proto`, `parse_document` |
| is a use case in an `app.Service` | verb + noun, the action the user takes | `ListDocuments`, `GetDocument`, `Invite`, `Ask` | `Answerer.answer`, `Indexer.sync` |

- **No `Get` prefix on queries and getters** (`Role()`, not `GetRole()`). The one exception is
  an `app.Service` use case, where `GetDocument` names the user's action next to
  `ListDocuments` and `DeleteDocument`, and the method checks permissions first.
- **Don't repeat what the reader already knows**: the package (`workspace.Service`, not
  `workspace.WorkspaceService`), the receiver (`s.Members`, not `s.WorkspaceMembers` on a
  workspace repository) or the parameter types.

### 2.2 Go identifiers

| Rule | Good | Avoid |
|---|---|---|
| MixedCaps everywhere, constants included | `maxPageSize`, `RoleAdmin` | `MAX_PAGE_SIZE`, `role_admin` |
| Initialisms keep one case | `userID`, `HTTPAddr`, `ParseURL` | `userId`, `HttpAddr` |
| Length follows scope | `i`, `err`, `ctx` in a few lines; `pendingInvitations` across a function | `theIndexOfLoop`; `x` as a struct field |
| Receivers are 1–2 letters, the same for every method of the type | `func (s *Service)` | `this`, `self`, `svc` mixed with `s` |
| Constructors are `New` / `NewX` | `workspace.NewService(repo)` | `CreateServiceInstance` |
| Booleans read as questions | `isOwner`, `hasExpired`, `canInvite` | `owner`, `flag` |
| Sentinel errors start with `Err`; error types end in `Error` | `ErrNotFound`, `*ProviderError` | `NotFound`, `ProviderErr` |
| Packages: short, lowercase, singular noun | `workspace`, `httpserver`, `outbox` | `utils`, `common`, `helpers`, `models`, `base` |
| Files: lowercase, by topic | `postgres.go`, `ratelimit.go` | `Postgres.go`, `misc.go` |

### 2.3 Go interfaces

- **Declared by the consumer**, next to the code that uses it, and small (one to three
  methods). Accept interfaces, return concrete structs. No interface on the implementing side
  "for mocking", no `IUserService` mirror of a struct, no generic `Repository[T]`.
- Introduce one only for a second implementation, a test fake, or the `app` → `infra` port of
  ADR 0001.
- **Naming the interface** (Effective Go):

  | Interface | Name | Examples here |
  |---|---|---|
  | one method that *does* something | method name + `-er` (an agent noun) | `Embedder`, `Answerer`, `RateLimiter`, `UsageRecorder` |
  | a port to stored data (several methods) | what it stores, as a noun | `Repository`, `ObjectStore`, `RevocationStore`, `Policies` |
  | a view of another context | that context's data, plural noun | `Memberships`, `Documents` |
  | a stream or sink the caller writes to | the role it plays | `ChatOutput`, `AskOutput`, `ChatStream` |

- **Method names follow 2.1**: `Memberships.MemberRole` (query, noun),
  `SearchIndex.RequestSync` (command, verb), `ChatStream.Next` / `Close`.

### 2.4 Python identifiers (PEP 8)

| Kind | Style | Examples |
|---|---|---|
| modules, packages | short `lower_snake` | `answering`, `vectors` |
| functions, methods, variables | `lower_snake` | `chunk_sections`, `top_k` |
| classes, dataclasses, Protocols | `CapWords` | `Answerer`, `SyncResult` |
| exceptions | `CapWords` ending in `Error` | `ParseError`, `InvalidQuestionError` |
| constants | `UPPER_SNAKE` at module level | `MAX_CHARS`, `STREAM` |
| internal to the module or class | leading `_` | `_validate`, `self._pool` |
| acronyms in `CapWords` | all capitals | `APIError`, not `ApiError` |

Protocols (Python's consumer-declared interfaces) are named like Go interfaces: the capability
(`Embedder`, `ChatModel`) or the data they give access to (`DocumentSource`, `ChunkIndex`).
Names fixed by generated code (gRPC `Ping`, `Answer`) keep their spelling with `# noqa: N802`.

## 3. Structure

### 3.1 Go layout and layering

- Layout follows [ADR 0001](adr/0001-go-code-structure.md): each service (`api/`, `gateway/`)
  has bounded contexts under `<service>/internal/<context>/` with `domain/`, `app/`, `infra/`,
  `transport/`. Plumbing shared by services lives in `internal/platform/`; a package moves there
  when a second service needs it.
- Dependencies point inward: `transport -> app -> domain <- infra`. `domain` imports no other
  layer. Contexts talk to each other through their `app` APIs, never through each other's tables.
- Each service's `cmd/` package is the only place that constructs concrete types and wires them.
- Order inside a file: package doc, imports, constants, types with their constructor and
  methods, then unexported helpers in the order they are first used.
- Use a provider's official SDK where one exists (the gateway's Anthropic adapter); write plain
  `net/http` for open wire formats shared by many providers (OpenAI's).

### 3.2 Python layout

- Same layering as Go (`rag/src/rag/`): `domain/` (pure logic and dataclasses), `app/` (use
  cases), `infra/` (Postgres, Redis, Qdrant, storage, gateway, file formats), `transport/`
  (gRPC). `app` declares what it needs as `typing.Protocol`s and never imports `infra`; the
  entry points (`main.py`, `worker.py`) wire concrete classes in, like `cmd/` in Go.
- Errors that cross layers (`ParseError`, `GatewayError` with `retryable`) live in `domain`.
- Type hints on every function signature; small functions; no metaprogramming.

## 4. Doc comments

Every function and method gets one, exported or not. Most need one line.

**Go** — a full sentence that starts with the name (`doccheck` enforces both):

```go
// RevokeInvitation marks an open invitation revoked, or returns domain.ErrNotFound.
func (r *Repository) RevokeInvitation(ctx context.Context, workspaceID, invitationID uuid.UUID, now time.Time) error {
```

- Queries say what they return (`Members lists ...`, `IsFamilyRevoked reports whether ...`);
  commands say what they change. Mention the error a caller must handle.
- HTTP handlers name their route: `// list handles GET .../documents with optional filters.`
- Interface methods are documented on the interface when the contract is not obvious.
- Every package has a `// Package x ...` comment in one file.

**Python** — a docstring in the imperative mood (PEP 257), summary line under 100 characters
ending with a period. Longer docstrings add a blank line, then the detail (Google style:
`Args:`, `Returns:`, `Raises:` only when the names are not enough):

```python
def chunk_sections(sections: list[Section], max_chars: int = MAX_CHARS) -> list[Chunk]:
    """Split sections into chunks of at most max_chars, overlapping by about overlap_chars."""
```

- Classes get a docstring that says what one instance is; `__init__` arguments go there.
- Every module and package starts with a docstring.
- Tests are exempt: the test name says what it checks.

## 5. Go errors, context and resources

- Errors are values: return them, never panic for expected failures.
- Wrap with context using `%w`; messages are lowercase, no trailing punctuation, no "failed
  to": `fmt.Errorf("accept invitation %s: %w", invitationID, err)`.
- Compare with `errors.Is` / `errors.As`, never `==` on wrapped errors.
- Domain failures are sentinel errors in `domain` (`ErrForbidden`, `ErrNotMember`); `transport`
  maps them to HTTP status codes in one place.
- Handle an error or return it; log it once at the boundary. Never log and return the same error.
- `ctx context.Context` is the first parameter of anything that does I/O or may block.
- Every `(ctx, cancel)` pair is followed by `defer cancel()` where it is created.
- Anything that owns goroutines, connections or files has a `Close`, and its creator calls it.
- Never start a goroutine without knowing how it stops.

## 6. Data access

- SQL written by hand in each context's `infra/queries.sql`; sqlc generates the typed pgx calls
  in `infra/db` (ADR 0006). No ORM, no query builders. Run `make sqlc` after changing a query
  or a migration.
- Every query in a tenant-owned table filters by `workspace_id`.
- Transactions are explicit and short; commit or roll back in the same function.
- Schema changes only through goose migrations; never edit a migration that has been pushed.

## 7. Things to avoid

- Global mutable state and `init()` side effects.
- Reflection, struct-tag magic and dependency-injection frameworks.
- Generics where a concrete type works.
- Boolean parameters that change behaviour (`Load(true)`); use two functions or an options struct.

## 8. HTTP API

- JSON field names are `snake_case`.
- Errors use one shape: `{"error": {"code": "...", "message": "...", "request_id": "..."}}`.
  `code` is stable for clients; `message` never contains internal details.
- Status codes: `400` invalid input, `401` not authenticated, `403` authenticated but not allowed
  inside a workspace the caller belongs to, `404` for resources in a workspace the caller cannot
  see (do not reveal that it exists), `409` conflicts, `429` rate limited (with `Retry-After`
  in seconds, and a message that says how long to wait), `502` downstream failure, `503` a
  dependency is temporarily unavailable.
- Never log request bodies, query strings, passwords, tokens or document text.

## 9. Tests

- Test behaviour, not implementation details. Table-driven tests for many similar cases.
- Test failure paths (forbidden, not found, timeout, invalid input) as carefully as the happy path.
- Fakes are small structs written by hand in the test file; no mocking frameworks.
- Integration tests talk to a real Postgres; unit tests do not touch the network.
- Go: `TestThing` with `t.Run` subtests named for the case; Python: `test_` + the behaviour
  as a sentence (`test_stale_or_failed_index_is_rebuilt`).

## 10. Commits

- Subject in the imperative, scoped by area: `api: add workspace invitations`, `ci: ...`, `docs: ...`.
- The body explains why the change is needed and how it was verified.

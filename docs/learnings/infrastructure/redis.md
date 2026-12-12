# Redis

## 1. What it is

An in-memory data-structure server: keys that hold strings, hashes, lists, sets, sorted sets,
streams and more, each with atomic commands and optional expiry. It answers in well under a
millisecond, which makes it the place for **short-lived, shared, hot** state. In Enclave nothing
in Redis is the only copy of anything that matters.

## 2. How it works inside

### 2.1 One thread executes commands

Redis executes commands **one at a time on a single thread** (an event loop over non-blocking
sockets; since 6.0, extra I/O threads may read and write sockets, but command execution stays
single-threaded). Two consequences:

- **Every single command is atomic.** `INCR`, `SET key value NX` and `XADD` can never interleave
  with another client's command. No locks are needed.
- **One slow command blocks everyone.** `KEYS *` on a million keys, or a long Lua script, stalls
  every other client. Use `SCAN` for iteration and keep scripts short.

### 2.2 Data lives in memory; persistence is optional

The whole dataset is in RAM, in compact encodings (small hashes become flat "listpacks", small
sets of integers become intsets). Durability comes from two mechanisms:

| Mechanism | How | Loses on crash |
|---|---|---|
| **RDB snapshot** | `fork()` the process; the child writes the dataset to a file while the parent keeps serving (copy-on-write memory) | everything since the last snapshot (minutes) |
| **AOF** (append-only file) | log every write command; with `appendfsync everysec` (the default), `fsync` once a second; rewritten in the background to stay compact | about one second of writes |

`compose.yaml` turns AOF on (`--appendonly yes`) so the ingestion stream survives a restart.

### 2.3 Expiry and eviction

- **TTL**: `SET key value EX 60` or `EXPIRE`. Keys expire **lazily** (checked on access) and
  **actively** (a background cycle samples keys with TTLs and deletes expired ones). So expired
  keys may use memory for a while.
- **When memory is full**: the `maxmemory-policy` decides. The default, `noeviction`, rejects
  writes. `allkeys-lru` and `allkeys-lfu` turn Redis into a cache; `volatile-*` policies evict
  only keys that have a TTL. Approximated LRU samples a few keys instead of keeping a perfect
  list.

### 2.4 Doing several things atomically

| Tool | Guarantee | Used here |
|---|---|---|
| A single command with options | atomic | `SET auth:used-refresh:{jti} <ms> NX GET EX <ttl>`: "mark used, and tell me if it already was" in one step |
| `MULTI` / `EXEC` | the queued commands run together, no other client in between; no rollback, and no reads in the middle | — |
| `WATCH` + `MULTI` | optimistic: `EXEC` fails if a watched key changed | — |
| **Lua script** (`EVAL`) or **function** (7.0+) | the whole script runs atomically, with reads and logic in between | the gateway's token bucket: read tokens, refill by elapsed time, take one, write back (`gateway/internal/llm/infra/ratelimit.go`) |

### 2.5 Streams and consumer groups: a durable queue

A **stream** is an append-only log of entries with IDs `<ms>-<seq>`. **Consumer groups** turn it
into a work queue with acknowledgements:

1. `XADD rag:ingest * document_id <id>` appends (the Core API outbox worker, flow 38).
2. `XREADGROUP GROUP indexers worker-1 COUNT 10 BLOCK 5000 STREAMS rag:ingest >` hands new
   entries to one consumer and records them in the group's **PEL** (pending entries list).
3. `XACK` removes an entry from the PEL once handled. Enclave then `XDEL`s it.
4. A consumer that crashed leaves entries pending. `XAUTOCLAIM` lets another consumer take
   entries idle for longer than a threshold. This is the same idea as an expired outbox lease.
5. After 5 deliveries the RAG worker gives up and writes the entry to `rag:ingest:dead` for a
   human (flow 40).

This is **at-least-once** delivery, so the handler must be idempotent. The RAG worker
*reconciles* (it reads the document's current state) instead of applying the message blindly
([Part 4](../part-4-rag.md)).

Pub/Sub (`PUBLISH`/`SUBSCRIBE`) is different: fire-and-forget, nothing stored, and a subscriber
that is offline misses the message. It is fine for "refresh your cache", not for jobs.

### 2.6 Scaling and high availability

- **Replication**: replicas copy the primary asynchronously; a failover can lose the last writes.
- **Sentinel**: monitors a primary and promotes a replica.
- **Cluster**: shards keys over 16,384 *hash slots*. A multi-key command or script must touch
  keys of one slot; `{hash tags}` in key names force related keys together.
- **Managed**: AWS ElastiCache / MemoryDB (MemoryDB adds a durable multi-AZ log).

### 2.7 Licence

Redis 7.4 moved from BSD to dual RSAL/SSPL source-available licences (2024), which led to the
Linux Foundation fork **Valkey** (BSD, protocol-compatible; ElastiCache offers it). Redis 8 added
AGPLv3 as an option. Enclave uses only standard commands, so Redis and Valkey are
interchangeable.

## 3. How Enclave uses it

| Key | Pattern | Why Redis |
|---|---|---|
| `auth:revoked-family:{fid}` | deny-list with TTL = refresh lifetime | checked on **every** authenticated request; must be fast and shared by all API replicas |
| `auth:used-refresh:{jti}` | `SET NX GET` once-only marker | atomic "first use wins" for refresh-token rotation and reuse detection |
| `auth:login-failures:*` | fixed-window counter: `INCR` + `EXPIRE NX` in a `MULTI` | a shared count of failed logins; the window starts at the first failure and `PTTL` gives `Retry-After` |
| `gateway:ratelimit:{ws}` | token bucket in a Lua script | atomic read-modify-write shared by every gateway replica |
| `rag:ingest` (+ `:dead`) | stream + consumer group | durable, acknowledged queue between the Core API and the RAG worker |

Details per key: [database.md › Redis](../../database.md#redis). Policy on failure: the API **fails
closed** (500) if it cannot check revocations; losing Redis data logs nobody in and loses no job,
because the outbox in Postgres re-sends.

### Two ways to count: fixed window and token bucket

Enclave limits two things with Redis and uses a different algorithm for each, on purpose.

- **Failed logins: fixed window** (`identity/infra/throttle.go`). The first failure runs
  `INCR key` (the key appears with value 1) and `EXPIRE key 900 NX` (`NX`: only if it has no
  expiry yet, Redis 7+). Later failures only `INCR`. The question asked is "more than 5 failures
  since the first one, within 15 minutes?" and `PTTL` answers "how long until the slate is
  clean", which becomes `Retry-After`. Both commands go in one `MULTI`/`EXEC`, so a crash cannot
  leave a counter without its expiry (it would then never reset). The known weakness of fixed
  windows, a burst at the edge of two windows, does not matter here: five more guesses are
  still five guesses.
- **Model calls: token bucket** (`gateway:ratelimit:{ws}`, a Lua script). Calls are not
  failures to punish but traffic to smooth: a workspace may burst 20 calls, then 1 per second.
  The bucket needs read-compute-write with the current time, which only a script makes atomic.

Rule of thumb: count **events to cap** with `INCR` + `EXPIRE`; meter **a rate to smooth** with a
bucket (or a sliding window built on a sorted set, `ZADD` + `ZREMRANGEBYSCORE`, which is exact
but stores one member per event).

## 4. Other features

| Feature | When you would use it |
|---|---|
| Sorted sets (`ZADD`, `ZRANGEBYSCORE`) | leaderboards, sliding-window rate limits, delayed jobs by timestamp |
| HyperLogLog, Bloom filters (Redis Stack / 8) | approximate distinct counts, "have we seen this?" |
| Client-side caching (`CLIENT TRACKING`) | cache hot keys in the app, with invalidation pushed by Redis |
| Redis Query Engine / vector sets (Redis 8) | secondary indexes and vector search inside Redis |
| Keyspace notifications | react to expiry, e.g. session timeouts |
| Distributed locks (`SET NX PX` + token) | short mutual exclusion; for correctness-critical locks prefer the database |

## 5. Alternatives

| Option | Trade-off |
|---|---|
| Memcached | a pure cache: no persistence, no data structures, no streams |
| Valkey / KeyDB / Dragonfly | protocol-compatible; Dragonfly is multi-threaded |
| Postgres only (`SKIP LOCKED` queue, `UNLOGGED` tables) | one system fewer, but a revocation check on every request would add a database round-trip and load |
| Kafka / Redpanda / NATS JetStream | for high-volume event streams with long retention and replay; far more than one ingestion queue needs |

## 6. Operating it

```bash
docker-compose exec redis redis-cli
```

```text
SCAN 0 MATCH auth:* COUNT 100       # never KEYS * in production
TTL auth:revoked-family:<fid>
HGETALL gateway:ratelimit:<workspace_id>
XINFO GROUPS rag:ingest              # pending count, last delivered ID
XPENDING rag:ingest indexers         # what is stuck, and with whom
XRANGE rag:ingest:dead - + COUNT 10
INFO persistence                     # AOF status
SLOWLOG GET 10
```

## 7. Pitfalls

- **Treating Redis as the source of truth.** If losing it would lose data, the data belongs in
  Postgres.
- **Read-modify-write in application code** (`GET`, compute, `SET`): races between clients. Use
  one command, a script or `WATCH`.
- **Unbounded growth**: keys without TTL, or streams without `XDEL`/`MAXLEN`.
- **Blocking commands on a shared connection**: `XREADGROUP BLOCK` holds its connection. Use a
  dedicated one.
- **Clock assumptions in scripts**: the token bucket uses Redis's own time (`TIME`), not each
  replica's clock.

## 8. Questions to test yourself

1. Why is the token bucket a Lua script and not `HGET`, compute, then `HSET` in Go?
2. A RAG worker crashes after `XREADGROUP` but before `XACK`. Who processes the entry, when, and
   why is processing it twice harmless?
3. With `appendfsync everysec`, what can be lost in a crash, and why is that acceptable here?
4. What happens to authenticated requests when Redis is down, and why that choice?
5. Why would `KEYS auth:*` be dangerous on a busy server?

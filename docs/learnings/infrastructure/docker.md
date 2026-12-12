# Docker and Docker Compose

## 1. What it is

**Docker** packages a program with its filesystem (libraries, runtime, configuration) into an
**image**, and runs images as isolated processes called **containers**. **Compose** describes a
set of containers, with their ports, volumes, environment and dependencies, in one YAML file.
Enclave uses Compose to run its data stores locally (`make up`), and Docker on the GPU host to
run vLLM (Part 5).

## 2. How it works inside

### 2.1 A container is a process with a restricted view

There is no virtual machine on Linux. A container is an ordinary process that the kernel gives:

- **Namespaces**: its own view of process IDs (`pid`; it is PID 1 inside), network interfaces
  and ports (`net`), mount points (`mnt`), hostname (`uts`), IPC, and optionally user IDs
  (`user`).
- **cgroups** (control groups): limits and accounting for CPU, memory, I/O and number of
  processes. When the memory limit is exceeded, the kernel OOM-kills the container.
- **Capabilities and seccomp**: root inside a container has a reduced set of privileges, and
  some system calls are blocked.

The runtime stack: `docker` CLI → `dockerd` → `containerd` → `runc`. `runc` sets up the
namespaces and cgroups and starts the process; all of this follows the OCI runtime spec.

**On macOS** there is no Linux kernel, so Docker Desktop (or colima, OrbStack) runs a small Linux
VM and the containers live inside it. Ports are forwarded from the VM to the Mac, and bind-mounted
files cross a VM boundary, which is why they are slower than on Linux.

### 2.2 An image is a stack of read-only layers

- Each `Dockerfile` instruction that changes files creates a **layer**: a tarball of the
  differences. Layers are **content-addressed** (SHA-256), so identical layers are stored and
  downloaded once and shared between images.
- At run time, **overlayfs** stacks the read-only layers and adds a thin writable layer on top
  for the container. Writing to an existing file copies it up first (copy-on-write). Deleting the
  container deletes that layer.
- A **tag** (`postgres:17.6-alpine`) is a movable name. A **digest** (`postgres@sha256:...`) is
  immutable. Enclave pins exact versions; pinning digests is stricter still.
- **Build cache**: a layer is rebuilt only if its instruction or inputs changed. So copy
  `go.mod`/`go.sum` and download modules before copying the source, and the dependency layer is
  reused across code changes.
- **Multi-stage builds**: compile in a large SDK image, then copy only the binary into a minimal
  runtime image (`distroless`, `scratch`). Part 8 will do this for the Go services.

### 2.3 Data: volumes versus bind mounts

| Kind | What | Enclave |
|---|---|---|
| Named volume | storage managed by Docker, outside the container's layers; survives `docker compose down` (not `down -v`) | `postgres-data`, `redis-data`, `qdrant-data`, `objectstore-data` |
| Bind mount | a host directory mounted inside | (none for data; handy for config files) |
| tmpfs | in memory only | (secrets, scratch) |

Never keep a database's data in the container's writable layer: it disappears with the
container.

### 2.4 Networking

Compose creates a **bridge network** per project. On it, containers reach each other **by
service name** through Docker's embedded DNS (`objectstore:9000` from `objectstore-init`).
Publishing a port (`"6380:6379"`) maps a host port to a container port. Enclave publishes Redis
on 6380 to avoid clashing with a Redis already on the host.

This creates two names for one service: **inside** the network it is `objectstore:9000`, from
the host and the browser it is `localhost:9000`. Any URL handed to a browser must use the
outside name; presigned URLs are signed for it ([object-storage.md](object-storage.md#24-presigned-urls)).

### 2.5 Compose features used

- **Healthchecks** (`pg_isready`, `redis-cli ping`, a TCP probe for Qdrant, an HTTP probe for
  RustFS) and `depends_on: condition: service_healthy`, so `objectstore-init` runs only once
  storage answers. `make up` waits for health too.
- **One-shot jobs**: `objectstore-init` creates the bucket and CORS rules and exits.
- **Variable defaults**: `${REDIS_PORT:-6380}` reads `.env` or the shell, with a fallback.
- **Project name** `enclave`: containers, networks and volumes are prefixed with it.

## 3. How Enclave uses it

- `compose.yaml`: Postgres 17.6, Redis 7.4 (AOF on), Qdrant 1.15.4, RustFS 1.0.3 plus the bucket
  init job. Application services run on the host (`make run-*`) for fast iteration and debugging.
- `inference/compose.gpu.yaml`: vLLM containers with the NVIDIA runtime on a rented GPU host
  (Part 5).
- The Makefile picks `docker compose` (v2 plugin) or `docker-compose` (standalone), whichever
  exists.

## 4. Other features

| Feature | When |
|---|---|
| Resource limits (`deploy.resources.limits`, `mem_limit`) | reproduce memory pressure, keep a runaway container from freezing the laptop |
| Profiles (`profiles: [gpu]`) | optional services in one file |
| `docker compose watch` | rebuild or sync on file changes for containerized app development |
| Secrets (`secrets:`) | mount credentials as files instead of environment variables |
| BuildKit cache mounts (`RUN --mount=type=cache`) | keep Go or uv caches between builds |
| Rootless Docker / Podman | containers without a root daemon |
| SBOM and provenance attestations, image signing (cosign) | supply-chain checks in CI (Part 8) |

## 5. Alternatives

| Option | Trade-off |
|---|---|
| Podman | daemonless and rootless by default, Docker-compatible CLI |
| Native installs (Homebrew Postgres, Redis) | faster on macOS; versions drift between machines |
| Kubernetes (kind, k3d) locally | closer to some productions; much heavier for four stores |
| Nix / devcontainers | reproducible toolchains; a different learning curve |
| OrbStack / colima | lighter VMs for Docker on macOS |

## 6. Operating it

```bash
make up
```

```bash
docker-compose ps
```

```bash
docker-compose logs -f postgres
```

```bash
docker stats --no-stream
```

```bash
docker-compose exec redis sh
```

```bash
docker volume ls --filter name=enclave
```

`make down` stops the containers and keeps the volumes. Removing the volumes as well
(`docker-compose down -v`) **deletes all local data**.

## 7. Pitfalls

- **`latest` tags**: a rebuild silently changes versions. Pin them.
- **Data in the writable layer** instead of a volume.
- **`depends_on` without a healthcheck** only waits for the container to *start*, not to be
  *ready*.
- **Internal versus external host names** in URLs given to browsers or to other hosts.
- **Secrets in environment variables** appear in `docker inspect` and in crash dumps. Prefer
  files or a secret manager in production.
- **PID 1 signal handling**: a process that ignores `SIGTERM` is killed after the grace period.
  Use a proper init (`--init`), or handle signals, as the Go services do with graceful shutdown.

## 8. Questions to test yourself

1. What makes a container different from a virtual machine, and why does Docker on a Mac still
   use a VM?
2. Why does copying `go.mod` before the source code speed up image builds?
3. Postgres runs in a container. Where are its data files, and what survives `docker compose
   down`?
4. Why does the bucket-init job use `objectstore:9000` while the browser uses `localhost:9000`?
5. What does `depends_on: condition: service_healthy` add over a plain `depends_on`?

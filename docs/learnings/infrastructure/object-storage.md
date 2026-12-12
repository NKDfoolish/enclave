# Object storage (S3 API: RustFS locally, Amazon S3 in AWS)

## 1. What it is

A store for files ("objects") of any size, addressed by a **bucket** and a **key**, behind an
HTTP API. It is cheap per gigabyte, practically unlimited, and very durable (S3: eleven nines).
It does not do partial updates, queries or transactions. Amazon's S3 API is the de-facto
standard, so the same code talks to S3, RustFS, MinIO, Cloudflare R2 or Google Cloud Storage
(through its interoperability API).

## 2. How it works inside

### 2.1 The data model

- **Flat namespace.** A key such as `workspaces/{ws}/documents/{doc}` is one string; the `/` is
  just a character. "Folders" are an illusion created by listing with a `prefix` and a
  `delimiter`.
- **Objects are immutable.** A `PUT` replaces the whole object; there is no append or
  overwrite-in-place. "Editing" means uploading a new object, or a new *version* if versioning is
  on.
- **Metadata**: `Content-Type`, `Content-Length`, an **ETag** (the MD5 of the content for simple
  uploads, not for multipart), and user metadata (`x-amz-meta-*`).
- **Consistency**: since December 2020, S3 gives **strong read-after-write consistency** for
  every operation, including listing. A `GET` after a successful `PUT` returns the new object.

### 2.2 Durability

S3 stores each object redundantly across several devices in at least three availability zones,
using **erasure coding**. The object is split into data shards plus parity shards, so any *k* of
*n* shards rebuild it. This is cheaper than keeping three full copies, and it survives losing
disks or a whole zone. RustFS and MinIO use the same technique across their own disks and nodes.
A single local container has one disk, so locally there is no redundancy.

### 2.3 Authentication: Signature V4

Every request is signed with **SigV4**. The client builds a canonical request (method, path,
sorted query, signed headers, payload hash) and derives a signing key from the secret key, date,
region and service with a chain of HMAC-SHA256. It then sends the access key, the signed header
list and the signature. The server recomputes the signature. The secret never travels.

### 2.4 Presigned URLs

A **presigned URL** is a SigV4 signature placed in the **query string** instead of headers,
with an expiry (up to 7 days). Anyone holding the URL can perform exactly the signed operation
on exactly that key until it expires, without credentials. Enclave signs:

- **Upload**: `PUT` for one key, with `Content-Type` and `Content-Length` signed in, for 15
  minutes. The browser cannot upload a different size or type, or to another key.
- **Download**: `GET` for 60 seconds, after the Core API has checked the caller may read the
  document.

The file bytes go **browser ↔ storage directly**, never through the API. The API only decides
who may do what ([ADR 0003](../../adr/0003-document-storage.md), flows 19, 23).

The URL is signed for the host the browser will use (`OBJECTSTORE_PUBLIC_ENDPOINT`). A signature
for `objectstore:9000`, the Docker-internal name, would not verify at `localhost:9000`, because
the host is part of what is signed.

### 2.5 CORS

A browser page on `localhost:8080` making a `PUT` to `localhost:9000` is a cross-origin request.
The browser first sends a **preflight** `OPTIONS`, and the bucket must answer with a CORS rule
allowing that origin and method. `compose.yaml`'s `objectstore-init` job sets it (`PUT` and
`GET`, the app's origins only).

### 2.6 Large files: multipart upload

Above about 100 MB, upload in **parts**:

1. `CreateMultipartUpload` returns an upload ID.
2. Upload parts in parallel; each is at least 5 MiB except the last, at most 10,000 parts, and a
   failed part is retried alone.
3. `CompleteMultipartUpload` with the part list assembles the object atomically.

The maximum object size is 5 TB. Abandoned uploads keep costing until a lifecycle rule aborts
them.

## 3. How Enclave uses it

- **One private bucket**, `enclave-documents`; keys are built from IDs only
  (`document/domain.StorageKey`), never from file names.
- **Two-step upload** (flow 19): the API creates the document row (`uploading`) and a presigned
  `PUT`; the browser uploads; `.../complete` checks with `HEAD` that the object exists with the
  expected size, then queues the content check (outbox job `document.validate_upload`).
- **Agent drafts** (Part 7, flow 59): the Core API itself `PUT`s the markdown (`objectstore.Put`),
  because the bytes are already on the server.
- **Deletion through the outbox** (`document.delete_object`), so a crash between "row deleted"
  and "object deleted" is retried. **Abandoned uploads** are swept every 10 minutes (flow 26).
- **RAG worker** reads objects to parse them (flow 39).
- Code: `internal/platform/objectstore` (AWS SDK for Go v2), `rag/src/rag/infra/storage.py`
  (boto3).

## 4. Other features

| Feature | When you would use it |
|---|---|
| **Versioning** | keep every version of an object; protects against overwrite and delete mistakes |
| **Lifecycle rules** | move to cheaper storage classes after N days, expire objects, abort stale multipart uploads |
| **Storage classes** (Standard, Infrequent Access, Glacier...) | cheaper storage for rarely read files, at a retrieval cost |
| **Server-side encryption** (SSE-S3, SSE-KMS with your key, SSE-C) | encryption at rest; SSE-KMS adds an audited key per tenant |
| **Object Lock** (WORM) | legal hold and compliance retention: nobody can delete, not even the root user |
| **Conditional writes** (`If-None-Match: *`, `If-Match`) | "create only if absent" and optimistic concurrency, without a database |
| **Event notifications** (to SQS, Lambda, EventBridge) | react to uploads without the `complete` call |
| **Checksums** (CRC32C, SHA-256) | end-to-end integrity verified by the server |
| **Replication** (cross-region) | disaster recovery |
| **Presigned POST** (an HTML form policy) | uploads with size *ranges* and key prefixes instead of an exact size |

## 5. Alternatives

| Option | Trade-off |
|---|---|
| Files in Postgres (`bytea`, large objects) | transactional, but bloats backups and WAL, and every byte passes through the API |
| A shared filesystem (EFS, NFS) | POSIX semantics, but costly and harder to secure per tenant; no presigned access |
| MinIO | the long-time local S3 stand-in; stopped publishing community images in 2025, hence RustFS (Apache-2.0, written in Rust) |
| Cloudflare R2 / Backblaze B2 | S3-compatible; R2 has no egress fees |

## 6. Operating it

```bash
docker-compose run --rm --entrypoint sh objectstore-init -c 'aws --endpoint-url http://objectstore:9000 s3 ls s3://enclave-documents --recursive | head'
```

```bash
docker-compose run --rm --entrypoint sh objectstore-init -c 'aws --endpoint-url http://objectstore:9000 s3api get-bucket-cors --bucket enclave-documents'
```

The `objectstore-init` image already has the AWS CLI and the development credentials.

## 7. Pitfalls

- **Signing for the wrong host** (internal versus public name): the signature fails with
  `SignatureDoesNotMatch`.
- **Trusting the client's size and type**: sign them into the URL, and check with `HEAD` after
  upload. Then check the *content* too (the content check reads the magic bytes).
- **Long-lived presigned URLs** are bearer credentials. Keep downloads short and issue them only
  after an access check.
- **Using the file name in the key**: path tricks and collisions. Use IDs.
- **Forgetting that delete-then-recreate races**: deletions go through the outbox, so a retry
  never deletes a newer object with the same key (keys contain the document ID, never reused).

## 8. Questions to test yourself

1. Why do uploads go straight from the browser to storage, and what stops a user from uploading
   a 5 GB file with a URL signed for 2 MB?
2. What happens if the API crashes after deleting the document row but before deleting the
   object?
3. Why is a presigned URL signed for `objectstore:9000` useless to a browser?
4. What does strong read-after-write consistency guarantee for the `complete` step's `HEAD`?
5. When would you switch to multipart uploads, and what cleans up abandoned ones?

# Các luồng self-hosted inference (vLLM)

Phần 5 triển khai một chat model và một embedding model trên chính GPU của Enclave bằng vLLM, nằm sau
cùng một LLM Gateway như mọi provider khác. Không có thành phần nào bên ngoài gateway biết model đang
chạy ở đâu: RAG service chỉ cần yêu cầu một alias (`chat-selfhosted`, `embed-selfhosted`), và catalog
sẽ ánh xạ alias đó sang provider `vllm-chat` / `vllm-embed`. Runbook: [inference/README.md](../../../inference/README.md).
Các quyết định kiến trúc: [ADR 0007](../adr/0007-self-hosted-inference.md). Khái niệm và số liệu đo đạc:
[Ghi chú Phần 5](../../learnings/part-5-inference.md). Mục lục toàn bộ các flow: [README.md](README.md).

- [48. Gọi model self-hosted](#48-gọi-model-self-hosted)
- [49. Chuyển RAG service sang dùng các model self-hosted](#49-chuyển-rag-service-sang-dùng-các-model-self-hosted)
- [50. Benchmark một model server](#50-benchmark-một-model-server)

---

### 48. Gọi model self-hosted

`gateway/catalog.json` (các provider `vllm-chat`, `vllm-embed`), `inference/compose.gpu.yaml`.
Ở phía gateway, luồng đi giống hệt flow 29 (hoặc flow 34 với embeddings) nhưng dùng internal provider:
không cần sự chấp thuận trong cài đặt workspace vì dữ liệu không bao giờ rời khỏi Enclave. Phần trọng
tâm của Phần 5 nằm ở phía vLLM: một vòng lặp engine duy nhất phục vụ đồng thời nhiều request.

```mermaid
sequenceDiagram
    autonumber
    participant RAG as RAG service
    participant GW as LLM Gateway
    participant T as SSH tunnel (laptop:8000 → GPU host)
    participant API as vLLM OpenAI server
    participant S as vLLM scheduler + engine
    participant GPU as GPU (weights + KV cache)

    RAG->>GW: POST /v1/chat/completions {model: chat-selfhosted, stream: true}
    GW->>GW: alias → route vllm-chat / enclave-chat (internal: không cần phê duyệt trong AI settings)
    GW->>T: POST {base_url}/chat/completions, Authorization: Bearer VLLM_API_KEY
    T->>API: cùng request đó trên 127.0.0.1:8000
    API->>API: kiểm tra --api-key, áp dụng chat template, tokenize
    API->>S: đưa request vào hàng đợi waiting queue
    loop mỗi engine step (vài ms)
        S->>S: continuous batching: nạp thêm request đang chờ khi còn KV-cache block trống
        S->>GPU: prefill các prompt mới (tái sử dụng các block đã cache của phần tiền tố system-prompt dùng chung)
        S->>GPU: decode một token cho mọi request đang chạy trong cùng một batched forward pass
        GPU-->>S: các token tiếp theo
        S-->>API: đoạn text mới cho từng request
        API-->>T: SSE data: {choices: [{delta: {content}}]}
        T-->>GW: chunk
        GW-->>RAG: chunk (first-token timeout và hạch toán usage như ở flow 29)
    end
    alt request hoàn tất (gặp stop token hoặc max_tokens)
        S->>S: giải phóng các KV-cache block của request đó, request chờ tiếp theo có thể bắt đầu
    else KV cache đầy
        S->>S: preempt request mới nhất (tính lại sau), giữ các request khác tiếp tục chạy
    end
    Note over GW,API: GPU host sập hoặc tunnel bị đóng: connection refused trước khi có output. chat-selfhosted không có fallback route nên caller nhận 502 (flow 31). Đây là chủ đích: benchmark không được phép âm thầm đo sang model khác.
```

### 49. Chuyển RAG service sang dùng các model self-hosted

Các biến môi trường `RAG_EMBEDDING_MODEL`, `RAG_CHAT_MODEL`, `VLLM_*` (xem `.env.example`),
`rag/src/rag/infra/vectors.py` (`collection_name`), `make rag-reindex` (flow 41). Mỗi embedding model
có một Qdrant collection riêng nên việc chuyển đổi không bao giờ làm trộn lẫn vector của hai model.

```mermaid
sequenceDiagram
    autonumber
    actor Op as Operator
    participant GW as LLM Gateway
    participant W as RAG worker
    participant Q as Qdrant
    participant R as RAG server

    Op->>Op: khởi động GPU host và SSH tunnel (inference/README.md)
    Op->>GW: restart với biến VLLM_API_KEY đã thiết lập → kích hoạt vllm-chat, vllm-embed (flow 28)
    Op->>W: restart với RAG_EMBEDDING_MODEL=embed-selfhosted
    W->>Q: đảm bảo tồn tại collection chunks_embed-selfhosted (1024 chiều cho bge-m3)
    Op->>W: make rag-reindex — mọi tài liệu ở trạng thái ready được xếp hàng lại (flow 41)
    loop từng tài liệu
        W->>GW: embed các passage bằng embed-selfhosted
        W->>Q: upsert vào chunks_embed-selfhosted
    end
    Op->>R: restart với RAG_EMBEDDING_MODEL=embed-selfhosted, RAG_CHAT_MODEL=chat-selfhosted, RAG_MIN_SCORE đã đo cho bge-m3
    Op->>Op: make rag-eval — kiểm tra chất lượng, citation, từ chối trả lời, thăm dò phân quyền (flow 47)
    Note over Q: chunks_embed-local vẫn được giữ nguyên, nên quay lại model cũ chỉ cần restart, không cần re-index.
```

### 50. Benchmark một model server

`inference/benchmark/` (`make inference-bench`). Công cụ benchmark gọi trực tiếp tới model server chứ
không đi qua gateway, nhờ vậy per-workspace rate limit của gateway (flow 36) không làm giới hạn
throughput đo được.

```mermaid
sequenceDiagram
    autonumber
    participant B as benchmark (python -m benchmark)
    participant M as Model server (vLLM, hoặc Ollama thay thế)

    B->>B: đọc key từ biến môi trường truyền qua --api-key-env (không bao giờ truyền trực tiếp trên command line)
    B->>M: gửi chat request warm-up (không tính vào kết quả đo)
    loop từng mức concurrency (ví dụ: 1, 4, 16)
        par tối đa N request đang in-flight
            B->>M: POST /chat/completions, stream, temperature 0, include_usage
            M-->>B: chunk đầu tiên: ghi nhận time to first token
            M-->>B: các chunk còn lại và usage: ghi nhận tổng thời gian và số output tokens
        end
        B->>B: tính p50/p95 TTFT và latency, decode tok/s mỗi request, tổng tok/s, requests/s
    end
    opt có truyền --embed-model
        B->>M: POST /embeddings, theo batch 32 passage
        B->>B: tính passages/s
    end
    B->>B: $/M output tokens = GPU $/giờ ÷ (tok/s × 3600) × 10⁶, điểm hòa vốn so với giá API
    B-->>B: in báo cáo Markdown ra stdout, ghi mẫu thô vào file JSON chỉ định bởi --out
```

# ADR 0009: Agent có bước duyệt (approval-gated): LangGraph bằng Python, task và approval trong Core API

- Trạng thái: accepted
- Ngày: 2026-12-05

## Bối cảnh

Phần 7 bổ sung một agent: khi nhận một mục tiêu như "tìm các chính sách liên quan, tóm tắt điểm khác biệt và soạn sẵn bản phản hồi để duyệt", nó sẽ tìm kiếm tài liệu của workspace, so sánh chúng và viết bản nháp phản hồi, sử dụng các MCP tool của Phần 6 cùng các model qua gateway. Kế hoạch yêu cầu:

- lưu checkpoint trong Postgres để một lượt chạy (run) sống sót qua lần khởi động lại và tiếp tục đúng tại điểm đã dừng;
- có giới hạn số bước (step) và chi phí;
- có chính sách bằng code để quyết định hành động nào cần con người phê duyệt, với phê duyệt được ràng buộc chặt vào đúng hành động và dữ liệu đầu vào (đổi đầu vào phải xin duyệt lại);
- một hành động đã ghi nhận (persisted) không bao giờ chạy hai lần;
- kiểm tra lại quyền truy cập sau mỗi lần tạm dừng;
- có giao diện duyệt (UI for approvals) và một bộ đánh giá cố định kèm kết quả mốc (baseline).

Phần khó nhất không nằm ở model. Một agent là một chương trình chạy dài ngày, có thể tạm dừng suốt nhiều ngày, crash giữa chừng một bước và hành động thay mặt cho một con người. Mọi lựa chọn dưới đây đều xoay quanh hai câu hỏi: ai được phép hành động, và điều gì xảy ra khi hệ thống dừng giữa chừng.

Các luồng liên quan: [agent](../flows/agent.md) (56–61). Khái niệm: [Part 7 learnings](../../learnings/part-7-agent.md). Cách chạy: [agent/README.md](../../../agent/README.md).

## Quyết định

### 1. Hai bên sở hữu: Core API quản lý task và approval, agent service quản lý run

| Nằm ở | Quản lý gì | Lý do đặt ở đó |
|---|---|---|
| Core API (`api/internal/agent`), các bảng `agent_tasks`, `agent_approvals` | ai tạo task, ai được xem task, mọi lượt phê duyệt hoặc từ chối, hành động được duyệt đã tạo ra gì | Các quyết định phân quyền vẫn nằm tại dịch vụ duy nhất biết về thành viên và role (ADR 0001). Lịch sử phê duyệt (audit trail) là dữ liệu nghiệp vụ và cần tồn tại độc lập, lâu dài hơn bất kỳ cách cài đặt agent nào. |
| Agent service (`agent/`, Python), schema `agent_checkpoints` | lượt chạy (run): trạng thái đồ thị (graph state) sau mỗi bước, hành động đang chờ xử lý | Graph runtime tự quản lý định dạng checkpoint riêng của nó; không thành phần nào khác đọc vào đó. |

Trình duyệt không bao giờ gọi trực tiếp tới agent service. Core API kiểm tra session và quyền sở hữu, sau đó gọi agent qua một internal HTTP API kèm shared service token (`AGENT_SERVICE_TOKEN`).

| Phương án | Lý do không chọn |
|---|---|
| **Đặt mọi thứ trong agent service** (tự lưu task, approval và tự kiểm tra người dùng) | Nó sẽ phải giữ khoá JWT hoặc một bản sao kho người dùng thứ hai, cùng một bản cài đặt logic role thứ hai. Một lỗi ở đó có thể vô tình duyệt hoặc làm lộ task của thành viên khác. |
| **Đặt agent ngay trong process Core API (Go)** | LangGraph — thư viện tham chiếu cho các đồ thị agent bền bỉ (durable agent graphs với checkpoint và `interrupt()`) — viết bằng Python; Go chưa có thư viện tương đương với cùng cơ chế durability. Ngoài ra, một vòng lặp do model điều khiển không nên nằm chung trong process đang giữ database credential. |
| **Dùng job queue (outbox) thay vì gọi HTTP** | Các thao tác start/resume/cancel cần câu trả lời tức thì (phải hiện được lên UI rằng "agent đang sập"), và bản thân lượt chạy đã có trạng thái bền bỉ nằm trong các checkpoint của nó. Outbox (ADR 0003) vẫn dành riêng cho các tác vụ fire-and-forget. |

### 2. LangGraph với đồ thị cố định, không dùng vòng lặp tool tự do

```text
plan → search → read → compare → write → propose → approval → execute → finish
```

Model chỉ sinh văn bản ở bốn điểm (tạo câu truy vấn, so sánh, viết bản nháp — mỗi chỗ một lời gọi — cộng thêm bước lập kế hoạch). Phần code quyết định thứ tự các bước, cần đọc tài liệu nào và sẽ đề xuất hành động nào.

| Phương án | Lý do không chọn |
|---|---|
| **Vòng lặp ReAct** (model tự chọn tool kế tiếp ở mỗi lượt) | Linh hoạt hơn, nhưng số lượng lời gọi model, các hành động được thực hiện và thứ tự của chúng đều không có giới hạn rõ ràng và rất khó kiểm thử. Với một quy trình đã biết rõ hình dạng, đồ thị cố định rẻ hơn, nhanh hơn trên các local model nhỏ và dễ viết unit test với fake. Phiên bản sau có thể thêm một vòng lặp có giới hạn ngay bên trong bước `search`. |
| **Tự viết state machine + bảng checkpoint riêng** | Khả thi, và outbox đã minh chứng cách làm. Nhưng khả năng tiếp tục chạy giữa đồ thị, cơ chế `interrupt()`/resume có truyền giá trị và lưu trữ checkpoint chính là thế mạnh nổi tiếng của LangGraph; tự viết lại toàn bộ sẽ chiếm phần lớn công sức. |
| **Temporal / một workflow engine** | Mô hình durability mạnh nhất (deterministic replay), nhưng phải vận hành thêm cả một cụm mới chỉ cho một tính năng, và mô hình replay của nó nặng nề hơn nhiều để học so với cơ chế "checkpoint sau mỗi bước". |

Các checkpoint được lưu vào Postgres (`AsyncPostgresSaver`) trong một schema riêng do migration 00008 tạo ra và được hàm `setup()` của thư viện khởi tạo bảng. Các lượt chạy dùng `durability="sync"`: mỗi checkpoint đều được ghi xong trước khi bước tiếp theo bắt đầu.

### 3. Đọc qua MCP bằng task-scoped token; duy nhất một thao tác ghi đứng sau bước duyệt

Agent không có quyền truy cập database và không có credential đọc tài liệu. Ở mỗi thao tác start, resume và ra quyết định (decision), Core API cấp một MCP token mới (`mcp_tokens.kind = 'agent'`, gắn với task, thời hạn 30 phút) cho chủ sở hữu task rồi giao cho agent. Khi đi qua MCP server của Phần 6, agent chỉ nhìn thấy đúng những gì chủ sở hữu được phép xem *tại thời điểm đó*.

- Agent token không phải là personal token: chúng bị ẩn khỏi danh sách token cá nhân, không tính vào giới hạn 5 token, và vẫn hoạt động ngay cả khi workspace không bật cho phép external MCP client (agent là dịch vụ nội bộ của Enclave; mọi lời gọi model của nó đều đi qua gateway và tuân thủ chính sách provider).
- Token đi qua runtime `context` của LangGraph, tuyệt đối không nằm trong state hay config: các giá trị chuỗi trong `config["configurable"]` bị sao chép vào metadata của checkpoint. Có test riêng kiểm tra token không bao giờ lọt vào checkpoint.
- Huỷ (cancel) một task sẽ thu hồi toàn bộ token của task đó, nên ngay cả một bước đang chạy dở cũng không thể đọc hay ghi thêm được nữa.

Hành động duy nhất có tác dụng phụ (side effect) là `save_draft` (lưu bản nháp thành một tài liệu `internal`). Đây là một MCP tool chỉ được liệt kê cho agent token, và nó gọi vào `POST /v1/mcp/drafts`.

### 4. Phê duyệt gắn chặt với `sha256(action ‖ 0 ‖ title ‖ 0 ‖ content)`

Khi chủ sở hữu phê duyệt (có thể sau khi đã chỉnh sửa bản nháp), Core API lưu dòng `agent_approvals(task_id, action_id, args_hash, decision)`. `save_draft` chỉ chạy nếu tồn tại một dòng đã lưu ở trạng thái **approved** có giá trị hash khớp chính xác với dữ liệu đầu vào nó nhận được. Cả Go và Python đều tính cùng một hàm hash và bộ test ở cả hai phía đều chốt chung một giá trị kiểm chứng.

- Dữ liệu đầu vào bị thay đổi (sửa sau khi duyệt, hoặc một bản nháp khác) sẽ cho ra hash khác → `403 approval_required`, buộc phải xin quyết định duyệt mới.
- Chính sách được viết bằng code (`requires_approval` trong `agent/src/agent/domain/actions.py`); mọi hành động lạ (unknown action) đều bắt buộc phải duyệt. Đây là lớp cổng đầu tiên; bước kiểm tra hash tại Core API mới là lớp không thể bị qua mặt, vì agent không còn con đường nào khác để ghi dữ liệu.

| Phương án | Lý do không chọn |
|---|---|
| **Duyệt "cả task" hoặc "hành động kế tiếp"** | Agent khi đó có thể lưu một nội dung khác với những gì người dùng vừa đọc. |
| **Lưu toàn bộ inputs đã duyệt rồi so sánh trực tiếp** | Đảm bảo tương đương nhưng tốn dung lượng lưu trữ hơn; dùng hash còn khớp đẹp với khoá duy nhất (unique key) `(task_id, action_id, args_hash)`. |

### 5. Idempotency nhờ document ID xác định (deterministic)

ID của tài liệu được lưu là `UUIDv5(task, action_id)`. Hàm `document.SaveText` sẽ tạo dòng nếu chưa có, chỉ upload khi tài liệu vẫn đang ở trạng thái `uploading`, còn lại thì trả về bản ghi đã tồn tại. Dòng approval ghi lại `executed_at` và `document_id`, và một lời gọi lặp lại lần hai sẽ trả về `replayed: true`. Nhờ vậy nếu hệ thống crash sau khi đã lưu tài liệu nhưng trước khi kịp ghi checkpoint, khi bước `execute` chạy lại lúc resume, nó sẽ tìm thấy đúng tài liệu cũ thay vì tạo ra một bản thứ hai.

### 6. Quyền truy cập được kiểm tra lại ở ba điểm

1. **Khi cấp token** (start, resume, decision): chủ sở hữu vẫn phải còn là thành viên của workspace.
2. **Ở mọi lời gọi MCP**: Core API tra cứu lại thành viên và role hiện tại của token (Phần 6).
3. **Khi thực thi hành động**: `SaveText` đòi hỏi một role có quyền thêm tài liệu *ngay tại thời điểm đó*. Một thành viên bị hạ xuống `client` sau khi đã bấm duyệt sẽ nhận về `403 forbidden`, và lượt chạy chuyển sang thất bại.

### 7. Các giới hạn và kịch bản lỗi (failure modes)

Trên mỗi task (có thể cấu hình): 12 bước (steps), 6 lời gọi model, $0.20 (tính bằng micro-dollars, đọc từ header mới `X-Enclave-Cost-Microusd` của gateway). Chạm bất kỳ giới hạn nào sẽ kết thúc lượt chạy với trạng thái `failed` kèm lý do.

| Sự cố | Trạng thái run | Chủ sở hữu có thể làm gì |
|---|---|---|
| Bị thu hồi quyền, chạm giới hạn, không tìm thấy tài liệu liên quan, hành động bị từ chối | `failed` | tạo một task mới |
| Không kết nối được MCP server, gateway hoặc Core API; agent process vừa khởi động lại | `interrupted` | bấm Resume (một token mới sẽ được cấp) |
| Agent service bị sập | `unavailable` (task vẫn hiển thị trong danh sách) | bấm Resume sau |
| Bị huỷ (Cancelled) | `cancelled` (ghi nhận tại `agent_tasks.cancelled_at`) | không làm gì thêm |

## Hệ quả

- Một task có thể chờ duyệt vô thời hạn mà không tốn chi phí: không có gì chạy trong lúc chờ, và toàn bộ trạng thái của nó chỉ là một checkpoint.
- Agent service hoàn toàn stateless ngoại trừ Postgres; có thể khởi động lại bất cứ lúc nào.
- Hai kho lưu trữ cùng mô tả một task (các dòng dữ liệu của Core API và các checkpoint của agent). Khi có sai lệch, dữ liệu của Core API luôn là nguồn quyết định cuối cùng (một task đã bị huỷ sẽ luôn hiển thị `cancelled` bất kể checkpoint ghi gì).
- Schema `agent_checkpoints` phình to dần theo từng bước chạy. Việc dọn dẹp các thread đã kết thúc được để lại cho giai đoạn sau.
- Để thêm một hành động ghi thứ hai, cần: một mục trong policy, một MCP tool chỉ mở cho agent token, một endpoint Core API kiểm tra hash, và một idempotency key cho tác dụng phụ của nó.

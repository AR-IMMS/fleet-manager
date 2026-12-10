# AR-IMMS Control Plane `k6` Load Test Suite

Bộ kịch bản kiểm thử tải cho `core-backend` (`/api/v1/fleet/*`), phối hợp trực tiếp với `cmd/fleet-sim` và 2 máy thật (Windows Host + Ubuntu Server VM).

## Yêu cầu
- `k6` đã cài đặt trên máy chạy test (`k6 version`).
- `core-backend`, `fleet-manager`, `restate`, `mongodb`, và OTLP Gateway đang chạy.
- `CORE_TOKEN`: JWT Bearer token của tài khoản có quyền `fleet:read`, `fleet:config:write`, `fleet:rollout:execute`.

## Biến môi trường dùng chung

| Biến | Mặc định | Mô tả |
| :--- | :--- | :--- |
| `CORE_API_URL` | `http://127.0.0.1:3000` | Base URL của `core-backend` |
| `CORE_TOKEN` | *(bắt buộc)* | HumanAccessToken Bearer |
| `VUS` | `25` (`inventory`) / `15` (`composer`) | Số virtual users |
| `DURATION` | `60s` | Thời lượng chạy bài load |
| `TRUST_STATUS` | `ACTIVE` | Bộ lọc trạng thái agent cho `inventory_browse.js` |
| `REVISION_ID` | *(bắt buộc cho `bulk_deploy_storm.js`)* | UUID của Config Revision cần deploy |
| `TARGET_AGENT_IDS` | *(tùy chọn)* | Danh sách UUID agent cách nhau dấu `,` (bỏ trống sẽ tự quét `ACTIVE` agents) |
| `CONVERGENCE_TIMEOUT_SEC` | `30` | Ngưỡng thời gian hội tụ tối đa (giây) |

## Chạy từng kịch bản

### 1. `inventory_browse.js` — Duyệt & phân trang 100+ Agents (`p(95) < 300ms`)
```bash
CORE_API_URL=http://127.0.0.1:3000 CORE_TOKEN="<jwt>" \
  k6 run tests/load/k6/inventory_browse.js
```

### 2. `composer_compile_burst.js` — Stress `OtelcolValidator` (`p(95) < 1500ms`)
```bash
CORE_API_URL=http://127.0.0.1:3000 CORE_TOKEN="<jwt>" \
  k6 run tests/load/k6/composer_compile_burst.js
```

### 3. `bulk_deploy_storm.js` — Triển khai đồng loạt & đo thời gian hội tụ (`< 30s`)
1. Khởi chạy `fleet-sim` cùng 2 máy thật:
```bash
go run ./cmd/fleet-sim --count 50 --bootstrap-mode core --core-url http://127.0.0.1:3000 --core-token "<jwt>" --cleanup-on-exit
```
2. Chạy `bulk_deploy_storm.js`:
```bash
CORE_API_URL=http://127.0.0.1:3000 CORE_TOKEN="<jwt>" REVISION_ID="<revision-uuid>" \
  k6 run tests/load/k6/bulk_deploy_storm.js
```

## Xuất metric trực tiếp sang Grafana qua `--out opentelemetry`
```bash
K6_OTEL_GRPC_EXPORTER_ENDPOINT="127.0.0.1:4317" \
K6_OTEL_GRPC_EXPORTER_INSECURE="true" \
CORE_API_URL=http://127.0.0.1:3000 \
CORE_TOKEN="<jwt>" \
  k6 run --out opentelemetry tests/load/k6/inventory_browse.js
```
*(Nếu dùng OTLP/HTTP `:4318`, đặt `K6_OTEL_HTTP_EXPORTER_ENDPOINT="http://127.0.0.1:4318/v1/metrics"` thay cho gRPC.)*

# AR-IMMS Fleet Cross-Platform E2E Test Runner & Cleanup (`Python 3 Stdlib`)

Bộ script kiểm thử E2E không phụ thuộc thư viện ngoài (chỉ dùng Python 3 Standard Library), chạy giống nhau trên **Windows** và **Linux**, tuân thủ nguyên tắc **Zero-Backdoor**.

## Tóm tắt môi trường `ar-imms-durability` (`../ar-imms-infra/deploy/compose.durability.yaml`)
Môi trường durability nhân bản stack AR-IMMS trên Docker Compose (`project: ar-imms-durability`) với bộ port tách biệt trên `127.0.0.1`:
- `core-backend`: `http://127.0.0.1:38080` (MongoDB `ar_imms_core_durability_test`, Restate host `:9080`)
- `fleet-manager` HTTP Enrollment: `https://127.0.0.1:38081` | OpAMP WSS: `wss://127.0.0.1:38082/v1/opamp` | Host gRPC: `127.0.0.1:38083`
- `otlp-ingress` (Data Plane): `127.0.0.1:34319` | `grafana`: `http://127.0.0.1:33000` | `restate`: `http://127.0.0.1:38000`

## 1. Chạy E2E Test Suite (`run_e2e.py`)

Bao phủ 15 case: Pre-flight, Catalog/Templates/Instantiate, Composer Compile, **SecretGuard Reject**, **SHA-256 Deduplication**, `fleet-sim` Enrollment + Runtime + Compatibility, Single Assign + Manual Lock, **Bulk Deploy tôn trọng Manual Lock**, Release Lock, **Policy Conflict**, **Rollback**, Day-2 Restart (`VERIFIED_HEALTHY`), **Unlink & Monitoring**, Audit Events, và tùy chọn `--run-k6`.

### Windows (PowerShell)
```powershell
python tests/e2e/run_e2e.py `
  --core-url http://127.0.0.1:38080 `
  --core-email admin@ar-imms.local `
  --core-password "<password>" `
  --fleet-http-url https://127.0.0.1:38081 `
  --otlp-endpoint https://127.0.0.1:34319/v1/metrics `
  --count 5 `
  --insecure-tls `
  --keep-running
```

### Linux (`bash`)
```bash
python3 tests/e2e/run_e2e.py \
  --core-url http://127.0.0.1:38080 \
  --core-token "<jwt-token>" \
  --fleet-http-url https://127.0.0.1:38081 \
  --fleet-ca-file ../ar-imms-infra/deploy/generated/pki/ca.pem \
  --otlp-endpoint https://127.0.0.1:34319/v1/metrics \
  --count 5 \
  --run-k6 \
  --keep-running
```

Mỗi lần chạy tự tạo `tests/e2e/logs/<YYYYMMDD_HHMMSS>/` gồm:
- `01_*.json` .. `15_*.json`: chi tiết HTTP request (đã che `Authorization`), response, latency và assertion.
- `fleet-sim.log`, `state.json` (và pointer `tests/e2e/logs/latest_state.json`), `summary.md`, `summary.json`.

## 2. Dọn sạch tài nguyên sau test (`cleanup_e2e.py`)

Đọc mặc định từ `tests/e2e/logs/latest_state.json`, dừng tiến trình `fleet-sim`, xóa Policy còn lại, Unlink các association còn lại và ghi log ra `cleanup.log`:

### Windows (PowerShell)
```powershell
python tests/e2e/cleanup_e2e.py --core-token "<jwt-token>" --insecure-tls --purge-assets
```

### Linux (`bash`)
```bash
python3 tests/e2e/cleanup_e2e.py --core-email admin@ar-imms.local --core-password "<password>" --purge-assets
```

#!/usr/bin/env python3
"""E2E test and live telemetry capture suite for AR-IMMS MongoDB receiver.

Runs against a live MongoDB Docker container (read-only) using the pinned
`ar-imms-otelcol` binary, captures both `mongodb` metrics and `file_log`
container logs over HTTPS OTLP + Bearer token + TLS CA, validates the exact
`mongodb-metrics-otlp` protobuf/gzip wire format, and checks `otel-gateway`.

Usage:
    python fleet-manager/tests/e2e/run_mongodb_receiver_e2e.py --duration 75
"""

from __future__ import annotations

import argparse
from collections import Counter
import datetime
import gzip
import http.server
import ipaddress
import json
import os
from pathlib import Path
import re
import shutil
import ssl
import subprocess
import sys
import threading
import time
from typing import Any
import urllib.error
import urllib.request

REPO_ROOT = Path(__file__).resolve().parents[2]
WORKSPACE_ROOT = REPO_ROOT.parent
DEFAULT_CONTAINER = "ar-imms-mongodb-1"

OTELCOL_CANDIDATES = [
    Path(r"C:\Program Files\AR-IMMS\Telemetry Agent\collector\versions\ar-imms-otelcol-0.2.2-windows-amd64\ar-imms-otelcol.exe"),
    Path("/usr/local/bin/ar-imms-otelcol"),
]


def find_otelcol_binary(override: str) -> Path:
    if override:
        p = Path(override).expanduser().resolve()
        if not p.is_file():
            raise FileNotFoundError(f"ar-imms-otelcol binary not found: {p}")
        return p
    env_bin = os.environ.get("FLEET_TEST_OTELCOL_BIN", "").strip()
    if env_bin:
        p = Path(env_bin).expanduser().resolve()
        if not p.is_file():
            raise FileNotFoundError(f"ar-imms-otelcol binary not found in FLEET_TEST_OTELCOL_BIN: {p}")
        return p
    for cand in OTELCOL_CANDIDATES:
        if cand.is_file():
            return cand
    found = shutil.which("ar-imms-otelcol") or shutil.which("ar-imms-otelcol.exe")
    if found:
        return Path(found).resolve()
    raise FileNotFoundError("Unable to locate ar-imms-otelcol binary; pass --otelcol-bin or set FLEET_TEST_OTELCOL_BIN")


def run_cmd(cmd: list[str], timeout: int = 30, env: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        cmd,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        errors="replace",
        timeout=timeout,
        env=env,
    )


def generate_tls_certs(certs_dir: Path) -> tuple[Path, Path, Path]:
    certs_dir.mkdir(parents=True, exist_ok=True)
    ca_pem = certs_dir / "ca.pem"
    srv_pem = certs_dir / "server.pem"
    srv_key_pem = certs_dir / "server-key.pem"

    try:
        from cryptography import x509
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import rsa
        from cryptography.x509.oid import NameOID

        ca_key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
        ca_name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "AR-IMMS MongoDB E2E CA")])
        now = datetime.datetime.now(datetime.timezone.utc)
        ca_cert = (
            x509.CertificateBuilder()
            .subject_name(ca_name)
            .issuer_name(ca_name)
            .public_key(ca_key.public_key())
            .serial_number(x509.random_serial_number())
            .not_valid_before(now - datetime.timedelta(minutes=5))
            .not_valid_after(now + datetime.timedelta(days=2))
            .add_extension(x509.BasicConstraints(ca=True, path_length=None), critical=True)
            .sign(ca_key, hashes.SHA256())
        )

        srv_key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
        srv_name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "127.0.0.1")])
        srv_cert = (
            x509.CertificateBuilder()
            .subject_name(srv_name)
            .issuer_name(ca_name)
            .public_key(srv_key.public_key())
            .serial_number(x509.random_serial_number())
            .not_valid_before(now - datetime.timedelta(minutes=5))
            .not_valid_after(now + datetime.timedelta(days=2))
            .add_extension(
                x509.SubjectAlternativeName(
                    [x509.IPAddress(ipaddress.IPv4Address("127.0.0.1")), x509.DNSName("localhost")]
                ),
                critical=False,
            )
            .sign(ca_key, hashes.SHA256())
        )

        ca_pem.write_bytes(ca_cert.public_bytes(serialization.Encoding.PEM))
        srv_pem.write_bytes(srv_cert.public_bytes(serialization.Encoding.PEM))
        srv_key_pem.write_bytes(
            srv_key.private_bytes(
                serialization.Encoding.PEM,
                serialization.PrivateFormat.TraditionalOpenSSL,
                serialization.NoEncryption(),
            )
        )
        return ca_pem, srv_pem, srv_key_pem
    except ImportError:
        # Fallback to openssl CLI if cryptography is unavailable.
        ca_key_pem = certs_dir / "ca-key.pem"
        ext_file = certs_dir / "san.cnf"
        ext_file.write_text("subjectAltName=IP:127.0.0.1,DNS:localhost\n", encoding="utf-8")
        subprocess.run(
            ["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2",
             "-subj", "/CN=AR-IMMS MongoDB E2E CA", "-keyout", str(ca_key_pem), "-out", str(ca_pem)],
            check=True,
        )
        csr = certs_dir / "server.csr"
        subprocess.run(
            ["openssl", "req", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=127.0.0.1",
             "-keyout", str(srv_key_pem), "-out", str(csr)],
            check=True,
        )
        subprocess.run(
            ["openssl", "x509", "-req", "-in", str(csr), "-CA", str(ca_pem), "-CAkey", str(ca_key_pem),
             "-CAcreateserial", "-out", str(srv_pem), "-days", "2", "-extfile", str(ext_file)],
            check=True,
        )
        return ca_pem, srv_pem, srv_key_pem


class OTLPCaptureStore:
    def __init__(self, expected_token: str):
        self.expected_token = expected_token
        self.lock = threading.Lock()
        self.metric_batches: list[dict[str, Any]] = []
        self.log_batches: list[dict[str, Any]] = []
        self.proto_metric_requests: list[dict[str, Any]] = []
        self.auth_failures = 0


def start_otlp_https_server(srv_pem: Path, srv_key_pem: Path, store: OTLPCaptureStore):
    class Handler(http.server.BaseHTTPRequestHandler):
        def do_POST(self):
            length = int(self.headers.get("Content-Length", "0"))
            raw = self.rfile.read(length)
            enc = self.headers.get("Content-Encoding", "")
            ct = self.headers.get("Content-Type", "")
            auth = self.headers.get("Authorization", "")
            auth_ok = auth == f"Bearer {store.expected_token}"

            if not auth_ok:
                with store.lock:
                    store.auth_failures += 1
                self.send_response(401)
                self.end_headers()
                self.wfile.write(b'{"error":"unauthorized"}')
                return

            body = gzip.decompress(raw) if "gzip" in enc.lower() else raw

            if "application/json" in ct.lower():
                payload = json.loads(body.decode("utf-8", errors="replace"))
                with store.lock:
                    if self.path.endswith("/v1/metrics"):
                        store.metric_batches.append(payload)
                    elif self.path.endswith("/v1/logs"):
                        store.log_batches.append(payload)
            else:
                metrics = sorted(set(m.decode("ascii", "replace") for m in re.findall(rb"mongodb\.[a-zA-Z0-9_.]+", body)))
                with store.lock:
                    if self.path.endswith("/v1/metrics"):
                        store.proto_metric_requests.append(
                            {
                                "path": self.path,
                                "encoding": enc,
                                "content_type": ct,
                                "raw_bytes": len(raw),
                                "decompressed_bytes": len(body),
                                "mongodb_metrics": metrics,
                            }
                        )

            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(b"{}")

        def log_message(self, fmt: str, *args: Any) -> None:
            pass

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.load_cert_chain(certfile=str(srv_pem), keyfile=str(srv_key_pem))
    server.socket = ctx.wrap_socket(server.socket, server_side=True)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server, server.server_address[1]


def build_json_bundle_config(
    mongo_endpoint: str,
    collection_interval: str,
    log_file: Path,
    checkpoint_dir: Path,
    username: str,
    has_password: bool,
) -> str:
    log_glob = log_file.as_posix()
    checkpoint_posix = checkpoint_dir.as_posix()
    auth_lines = ""
    if username:
        auth_lines += f"    username: {username}\n"
    if has_password:
        auth_lines += "    password: ${env:MONGODB_PASSWORD}\n"

    return f"""extensions:
  bearertokenauth/otlp:
    filename: ${{env:AR_IMMS_OTLP_TOKEN_FILE}}
  file_storage/checkpoints:
    directory: {checkpoint_posix}
    create_directory: true

receivers:
  mongodb:
    hosts:
      - endpoint: {mongo_endpoint}
{auth_lines}    collection_interval: {collection_interval}
    direct_connection: true
    tls:
      insecure: true
  file_log:
    include:
      - {log_glob}
    start_at: beginning
    include_file_path: true
    storage: file_storage/checkpoints

processors:
  memory_limiter:
    check_interval: 5s
    limit_mib: 256
    spike_limit_mib: 64
  resourcedetection:
    detectors: [system]
  batch:
    send_batch_size: 512
    timeout: 5s

exporters:
  otlp_http:
    endpoint: https://${{env:OTEL_GATEWAY_ENDPOINT}}
    encoding: json
    compression: gzip
    auth:
      authenticator: bearertokenauth/otlp
    tls:
      ca_file: ${{env:AR_IMMS_OTLP_CA_FILE}}
      insecure: false

service:
  extensions: [bearertokenauth/otlp, file_storage/checkpoints]
  pipelines:
    metrics/mongodb:
      receivers: [mongodb]
      processors: [memory_limiter, resourcedetection, batch]
      exporters: [otlp_http]
    logs/mongodb:
      receivers: [file_log]
      processors: [memory_limiter, resourcedetection, batch]
      exporters: [otlp_http]
"""


def build_proto_metrics_config(
    mongo_endpoint: str,
    collection_interval: str,
    username: str,
    has_password: bool,
) -> str:
    auth_lines = ""
    if username:
        auth_lines += f"    username: {username}\n"
    if has_password:
        auth_lines += "    password: ${env:MONGODB_PASSWORD}\n"

    return f"""extensions:
  bearertokenauth/otlp:
    filename: ${{env:AR_IMMS_OTLP_TOKEN_FILE}}

receivers:
  mongodb:
    hosts:
      - endpoint: {mongo_endpoint}
{auth_lines}    collection_interval: {collection_interval}
    direct_connection: true
    tls:
      insecure: true

processors:
  memory_limiter:
    check_interval: 5s
    limit_mib: 256
    spike_limit_mib: 64
  batch:
    send_batch_size: 512
    timeout: 5s

exporters:
  otlp_http:
    endpoint: https://${{env:OTEL_GATEWAY_ENDPOINT}}
    encoding: proto
    compression: gzip
    auth:
      authenticator: bearertokenauth/otlp
    tls:
      ca_file: ${{env:AR_IMMS_OTLP_CA_FILE}}
      insecure: false

service:
  extensions: [bearertokenauth/otlp]
  pipelines:
    metrics:
      receivers: [mongodb]
      processors: [memory_limiter, batch]
      exporters: [otlp_http]
"""


def extract_otlp_attr_value(val: dict[str, Any]) -> Any:
    for key in ("stringValue", "intValue", "doubleValue", "boolValue"):
        if key in val:
            return val[key]
    if "arrayValue" in val:
        return [extract_otlp_attr_value(v) for v in val["arrayValue"].get("values", [])]
    if "kvlistValue" in val:
        return {kv["key"]: extract_otlp_attr_value(kv["value"]) for kv in val["kvlistValue"].get("values", [])}
    return val


def attrs_to_dict(attrs: list[dict[str, Any]] | None) -> dict[str, Any]:
    out: dict[str, Any] = {}
    for item in attrs or []:
        k = item.get("key")
        v = item.get("value")
        if k is not None and isinstance(v, dict):
            out[k] = extract_otlp_attr_value(v)
    return out


def extract_dp_numeric(dp: dict[str, Any]) -> float | int | None:
    if "asInt" in dp:
        try:
            return int(dp["asInt"])
        except (TypeError, ValueError):
            return None
    if "asDouble" in dp:
        try:
            return float(dp["asDouble"])
        except (TypeError, ValueError):
            return None
    if "sum" in dp:
        try:
            return float(dp["sum"])
        except (TypeError, ValueError):
            return None
    return None


def summarize_telemetry(metric_batches: list[dict[str, Any]], log_batches: list[dict[str, Any]]) -> dict[str, Any]:
    resource_attrs: list[dict[str, Any]] = []
    seen_res: set[str] = set()
    metrics_map: dict[str, dict[str, Any]] = {}

    for batch in metric_batches:
        for rm in batch.get("resourceMetrics", []):
            rattrs = attrs_to_dict(rm.get("resource", {}).get("attributes"))
            rkey = json.dumps(rattrs, sort_keys=True)
            if rkey not in seen_res:
                seen_res.add(rkey)
                resource_attrs.append(rattrs)
            for sm in rm.get("scopeMetrics", []):
                for m in sm.get("metrics", []):
                    name = m.get("name", "")
                    mtype = next((k for k in ("gauge", "sum", "histogram", "summary") if k in m), "unknown")
                    dps = m.get(mtype, {}).get("dataPoints", [])
                    entry = metrics_map.setdefault(
                        name,
                        {
                            "name": name,
                            "unit": m.get("unit", ""),
                            "type": mtype,
                            "description": m.get("description", ""),
                            "datapoint_count": 0,
                            "series": {},
                        },
                    )
                    for dp in dps:
                        entry["datapoint_count"] += 1
                        dattrs = attrs_to_dict(dp.get("attributes"))
                        skey = json.dumps(dattrs, sort_keys=True)
                        val = extract_dp_numeric(dp)
                        srec = entry["series"].setdefault(
                            skey,
                            {"attributes": dattrs, "count": 0, "first": val, "latest": val, "min": val, "max": val},
                        )
                        srec["count"] += 1
                        srec["latest"] = val
                        if val is not None:
                            if srec["min"] is None or val < srec["min"]:
                                srec["min"] = val
                            if srec["max"] is None or val > srec["max"]:
                                srec["max"] = val

    metrics_summary = []
    for name in sorted(metrics_map):
        rec = metrics_map[name]
        series_list = list(rec["series"].values())
        metrics_summary.append(
            {
                "name": rec["name"],
                "unit": rec["unit"],
                "type": rec["type"],
                "description": rec["description"],
                "datapoint_count": rec["datapoint_count"],
                "series_count": len(series_list),
                "series_samples": series_list[:12],
            }
        )

    log_total = 0
    sev_counts: Counter[str] = Counter()
    comp_counts: Counter[str] = Counter()
    sample_logs: list[dict[str, Any]] = []
    log_resource_attrs: list[dict[str, Any]] = []
    seen_lres: set[str] = set()

    for batch in log_batches:
        for rl in batch.get("resourceLogs", []):
            rattrs = attrs_to_dict(rl.get("resource", {}).get("attributes"))
            rkey = json.dumps(rattrs, sort_keys=True)
            if rkey not in seen_lres:
                seen_lres.add(rkey)
                log_resource_attrs.append(rattrs)
            for sl in rl.get("scopeLogs", []):
                for lr in sl.get("logRecords", []):
                    log_total += 1
                    body_val = extract_otlp_attr_value(lr.get("body", {})) if isinstance(lr.get("body"), dict) else lr.get("body")
                    lattrs = attrs_to_dict(lr.get("attributes"))
                    parsed_mongo: dict[str, Any] = {}
                    if isinstance(body_val, str):
                        try:
                            parsed = json.loads(body_val)
                            if isinstance(parsed, dict):
                                parsed_mongo = parsed
                        except json.JSONDecodeError:
                            pass
                    sev = str(parsed_mongo.get("s") or lr.get("severityText") or "UNKNOWN")
                    comp = str(parsed_mongo.get("c") or "RAW")
                    sev_counts[sev] += 1
                    comp_counts[comp] += 1
                    if len(sample_logs) < 20:
                        sample_logs.append(
                            {
                                "severity": sev,
                                "component": comp,
                                "msg": parsed_mongo.get("msg", ""),
                                "attr": parsed_mongo.get("attr", {}),
                                "log_file_path": lattrs.get("log.file.path", ""),
                                "raw_body": body_val if not parsed_mongo else None,
                            }
                        )

    return {
        "metrics_batch_count": len(metric_batches),
        "unique_metric_count": len(metrics_summary),
        "total_metric_datapoints": sum(m["datapoint_count"] for m in metrics_summary),
        "metric_resource_attributes": resource_attrs,
        "metrics": metrics_summary,
        "logs_batch_count": len(log_batches),
        "total_log_records": log_total,
        "log_severity_counts": dict(sev_counts),
        "log_component_counts": dict(comp_counts),
        "log_resource_attributes": log_resource_attrs,
        "sample_logs": sample_logs,
    }


def render_markdown_report(
    container_info: dict[str, Any],
    checks: dict[str, Any],
    summary: dict[str, Any],
    duration_s: int,
) -> str:
    lines = [
        "# MongoDB Receiver Live E2E Telemetry Report",
        "",
        f"- **Container**: `{container_info.get('name')}` (`{container_info.get('id', '')[:12]}`)",
        f"- **Image**: `{container_info.get('image')}`",
        f"- **Endpoint**: `{container_info.get('endpoint')}`",
        f"- **Capture Duration**: `{duration_s}s`",
        f"- **Databases**: `{', '.join(container_info.get('databases', []))}`",
        "",
        "## E2E Checks",
        "",
        "| Check | Status | Details |",
        "| :--- | :--- | :--- |",
    ]
    for name, info in checks.items():
        status = "PASS" if info.get("ok") else "FAIL"
        lines.append(f"| `{name}` | **{status}** | {info.get('detail', '')} |")

    lines.extend(
        [
            "",
            "## Metrics Summary",
            "",
            f"- **OTLP Metric Batches**: `{summary['metrics_batch_count']}`",
            f"- **Unique Metrics**: `{summary['unique_metric_count']}`",
            f"- **Total Data Points**: `{summary['total_metric_datapoints']}`",
            "",
            "| Metric | Type | Unit | Data Points | Series | Sample Latest Values |",
            "| :--- | :--- | :--- | ---: | ---: | :--- |",
        ]
    )
    for m in summary["metrics"]:
        samples = []
        for s in m["series_samples"][:4]:
            attr_str = ", ".join(f"{k}={v}" for k, v in sorted(s["attributes"].items()))
            label = f"({attr_str})=" if attr_str else ""
            samples.append(f"`{label}{s['latest']}`")
        lines.append(
            f"| `{m['name']}` | `{m['type']}` | `{m['unit'] or '-'}` | {m['datapoint_count']} | {m['series_count']} | {' '.join(samples)} |"
        )

    lines.extend(
        [
            "",
            "## Logs Summary",
            "",
            f"- **OTLP Log Batches**: `{summary['logs_batch_count']}`",
            f"- **Total Log Records**: `{summary['total_log_records']}`",
            f"- **By Severity**: `{json.dumps(summary['log_severity_counts'])}`",
            f"- **By Component**: `{json.dumps(summary['log_component_counts'])}`",
            "",
            "### Sample Captured MongoDB Logs",
            "",
        ]
    )
    for idx, entry in enumerate(summary["sample_logs"][:12], start=1):
        attr_preview = json.dumps(entry.get("attr") or {}, ensure_ascii=False)
        if len(attr_preview) > 180:
            attr_preview = attr_preview[:177] + "..."
        lines.append(
            f"{idx}. `[{entry['severity']}/{entry['component']}]` **{entry['msg']}** — `{attr_preview}`"
        )
    lines.append("")
    return "\n".join(lines)


def terminate_process(proc: subprocess.Popen[Any] | None) -> None:
    if proc is None or proc.poll() is not None:
        return
    proc.terminate()
    try:
        proc.wait(timeout=5)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait(timeout=5)


def main() -> int:
    parser = argparse.ArgumentParser(description="AR-IMMS MongoDB Receiver E2E + Telemetry Capture")
    parser.add_argument("--container", default=DEFAULT_CONTAINER, help="Target MongoDB Docker container ID or name")
    parser.add_argument("--mongo-endpoint", default="127.0.0.1:27017", help="MongoDB host:port reachable from collector")
    parser.add_argument("--mongo-username", default="", help="Optional MongoDB username")
    parser.add_argument("--mongo-password", default="", help="Optional MongoDB password")
    parser.add_argument("--duration", type=int, default=75, help="Live capture duration in seconds (default: 75)")
    parser.add_argument("--collection-interval", default="10s", help="MongoDB scrape interval (default: 10s)")
    parser.add_argument("--otelcol-bin", default="", help="Path to ar-imms-otelcol binary")
    parser.add_argument("--gateway-health-url", default="http://127.0.0.1:14133", help="OTel Gateway healthcheck URL")
    parser.add_argument("--output-dir", default="", help="Output directory for raw telemetry and reports")
    args = parser.parse_args()

    ts = datetime.datetime.now().strftime("%Y%m%d_%H%M%S")
    output_dir = Path(args.output_dir).resolve() if args.output_dir else (REPO_ROOT / "tests" / "e2e" / "logs" / f"mongodb_e2e_{ts}")
    output_dir.mkdir(parents=True, exist_ok=True)
    checks: dict[str, Any] = {}

    # 1. Pre-flight: binary & container
    otelcol_bin = find_otelcol_binary(args.otelcol_bin)
    ver_res = run_cmd([str(otelcol_bin), "--version"])
    comp_res = run_cmd([str(otelcol_bin), "components"])
    has_components = ("name: mongodb" in comp_res.stdout) and ("name: filelog" in comp_res.stdout or "filelogreceiver" in comp_res.stdout)
    checks["collector_binary"] = {
        "ok": ver_res.returncode == 0 and has_components,
        "detail": f"{ver_res.stdout.strip()} (mongodb+filelog present={has_components})",
    }

    insp = run_cmd(["docker", "inspect", args.container, "--format", "{{.Id}}|{{.Name}}|{{.Config.Image}}|{{.State.Status}}"])
    if insp.returncode != 0:
        raise RuntimeError(f"docker inspect failed: {insp.stderr.strip()}")
    cid, cname, cimage, cstatus = insp.stdout.strip().split("|", 3)

    mongosh_auth = ["-u", args.mongo_username, "-p", args.mongo_password, "--authenticationDatabase", "admin"] if args.mongo_username else []
    eval_js = "JSON.stringify({ping: db.runCommand({ping:1}).ok, dbs: db.adminCommand({listDatabases:1}).databases.map(d => d.name)})"
    mongo_probe = run_cmd(["docker", "exec", args.container, "mongosh", "--quiet", *mongosh_auth, "--eval", eval_js])
    probe_data = json.loads(mongo_probe.stdout.strip()) if mongo_probe.returncode == 0 else {}
    container_info = {
        "id": cid,
        "name": cname,
        "image": cimage,
        "status": cstatus,
        "endpoint": args.mongo_endpoint,
        "databases": probe_data.get("dbs", []),
    }
    checks["mongodb_preflight"] = {
        "ok": cstatus == "running" and probe_data.get("ping") == 1,
        "detail": f"status={cstatus}, dbs={len(container_info['databases'])}",
    }

    # 2. Generate configs & validate with ar-imms-otelcol
    ca_pem, srv_pem, srv_key_pem = generate_tls_certs(output_dir / "certs")
    token_file = output_dir / "otlp_token.txt"
    token_val = f"arimms-e2e-token-{ts}"
    token_file.write_text(token_val, encoding="utf-8")

    mongo_log_file = output_dir / "mongodb-container.log"
    mongo_log_file.write_text("", encoding="utf-8")
    checkpoint_dir = output_dir / "checkpoints"

    json_cfg_path = output_dir / "e2e_bundle_json.yaml"
    json_cfg_path.write_text(
        build_json_bundle_config(
            args.mongo_endpoint,
            args.collection_interval,
            mongo_log_file,
            checkpoint_dir,
            args.mongo_username,
            bool(args.mongo_password),
        ),
        encoding="utf-8",
    )
    proto_cfg_path = output_dir / "e2e_metrics_proto.yaml"
    proto_cfg_path.write_text(
        build_proto_metrics_config(
            args.mongo_endpoint,
            "5s",
            args.mongo_username,
            bool(args.mongo_password),
        ),
        encoding="utf-8",
    )

    val_env = os.environ.copy()
    val_env.update(
        {
            "OTEL_GATEWAY_ENDPOINT": "127.0.0.1:4318",
            "AR_IMMS_OTLP_CA_FILE": str(ca_pem),
            "AR_IMMS_OTLP_TOKEN_FILE": str(token_file),
            "MONGODB_PASSWORD": args.mongo_password or "placeholder",
        }
    )
    val_json = run_cmd([str(otelcol_bin), "validate", f"--config=file:{json_cfg_path}"], env=val_env)
    val_proto = run_cmd([str(otelcol_bin), "validate", f"--config=file:{proto_cfg_path}"], env=val_env)
    smoke_yaml = WORKSPACE_ROOT / "telemetry-agent" / "packaging" / "collector" / "smoke.yaml"
    val_smoke = run_cmd([str(otelcol_bin), "validate", f"--config=file:{smoke_yaml}"], env=val_env) if smoke_yaml.is_file() else None
    checks["collector_validate"] = {
        "ok": val_json.returncode == 0 and val_proto.returncode == 0 and (val_smoke is None or val_smoke.returncode == 0),
        "detail": f"json_cfg={val_json.returncode}, proto_cfg={val_proto.returncode}, smoke={val_smoke.returncode if val_smoke else 'n/a'}",
    }

    # 3. Live capture over HTTPS OTLP (metrics + logs)
    store = OTLPCaptureStore(token_val)
    srv, port = start_otlp_https_server(srv_pem, srv_key_pem, store)

    col_env = os.environ.copy()
    col_env.update(
        {
            "OTEL_GATEWAY_ENDPOINT": f"127.0.0.1:{port}",
            "AR_IMMS_OTLP_CA_FILE": str(ca_pem),
            "AR_IMMS_OTLP_TOKEN_FILE": str(token_file),
        }
    )
    if args.mongo_password:
        col_env["MONGODB_PASSWORD"] = args.mongo_password

    docker_logs_proc: subprocess.Popen[Any] | None = None
    col_json_proc: subprocess.Popen[Any] | None = None
    col_proto_proc: subprocess.Popen[Any] | None = None

    try:
        log_fh = mongo_log_file.open("wb")
        docker_logs_proc = subprocess.Popen(
            ["docker", "logs", "--since", "2m", "-f", args.container],
            stdout=log_fh,
            stderr=subprocess.STDOUT,
        )
        time.sleep(1.5)

        col_json_log_fh = (output_dir / "collector_json.log").open("w", encoding="utf-8", errors="replace")
        col_json_proc = subprocess.Popen(
            [str(otelcol_bin), f"--config=file:{json_cfg_path}"],
            stdout=col_json_log_fh,
            stderr=subprocess.STDOUT,
            env=col_env,
        )

        # Gentle read-only probes every 15s to guarantee live MongoDB log activity without mutating DB state.
        start_t = time.monotonic()
        next_probe = 5.0
        while True:
            elapsed = time.monotonic() - start_t
            if elapsed >= args.duration:
                break
            if elapsed >= next_probe:
                run_cmd(["docker", "exec", args.container, "mongosh", "--quiet", *mongosh_auth, "--eval", eval_js], timeout=10)
                next_probe += 15.0
            time.sleep(1.0)

        terminate_process(col_json_proc)
        col_json_log_fh.close()
        terminate_process(docker_logs_proc)
        log_fh.close()

        # 4. Protobuf/Gzip wire check (exact mongodb-metrics-otlp exporter profile)
        col_proto_log_fh = (output_dir / "collector_proto.log").open("w", encoding="utf-8", errors="replace")
        col_proto_proc = subprocess.Popen(
            [str(otelcol_bin), f"--config=file:{proto_cfg_path}"],
            stdout=col_proto_log_fh,
            stderr=subprocess.STDOUT,
            env=col_env,
        )
        time.sleep(12.0)
        terminate_process(col_proto_proc)
        col_proto_log_fh.close()
    finally:
        terminate_process(col_json_proc)
        terminate_process(col_proto_proc)
        terminate_process(docker_logs_proc)
        srv.shutdown()
        srv.server_close()

    with store.lock:
        metric_batches = list(store.metric_batches)
        log_batches = list(store.log_batches)
        proto_reqs = list(store.proto_metric_requests)
        auth_failures = store.auth_failures

    summary = summarize_telemetry(metric_batches, log_batches)
    checks["live_metrics_json_https"] = {
        "ok": summary["unique_metric_count"] > 0 and summary["total_metric_datapoints"] > 0 and auth_failures == 0,
        "detail": f"batches={summary['metrics_batch_count']}, metrics={summary['unique_metric_count']}, datapoints={summary['total_metric_datapoints']}",
    }
    checks["live_logs_json_https"] = {
        "ok": summary["total_log_records"] > 0,
        "detail": f"batches={summary['logs_batch_count']}, records={summary['total_log_records']}",
    }
    checks["proto_gzip_wire_format"] = {
        "ok": len(proto_reqs) > 0 and all(len(r["mongodb_metrics"]) > 0 for r in proto_reqs),
        "detail": f"requests={len(proto_reqs)}, metrics_in_first={len(proto_reqs[0]['mongodb_metrics']) if proto_reqs else 0}",
    }

    # 5. OTel Gateway health check
    gw_ok = False
    gw_detail = ""
    try:
        with urllib.request.urlopen(args.gateway_health_url, timeout=5) as resp:
            body_text = resp.read().decode("utf-8", errors="replace").strip()
            gw_ok = resp.status == 200
            gw_detail = f"HTTP {resp.status}: {body_text}"
    except Exception as exc:
        gw_detail = f"error: {exc}"
    checks["otel_gateway_health"] = {"ok": gw_ok, "detail": gw_detail}

    (output_dir / "metrics_raw.json").write_text(json.dumps(metric_batches, indent=2), encoding="utf-8")
    (output_dir / "logs_raw.json").write_text(json.dumps(log_batches, indent=2), encoding="utf-8")
    full_summary = {"container": container_info, "checks": checks, "proto_requests": proto_reqs, "telemetry": summary}
    (output_dir / "telemetry_summary.json").write_text(json.dumps(full_summary, indent=2), encoding="utf-8")
    report_md = render_markdown_report(container_info, checks, summary, args.duration)
    (output_dir / "telemetry_report.md").write_text(report_md, encoding="utf-8")

    all_ok = all(c["ok"] for c in checks.values())
    print(f"OUTPUT_DIR={output_dir}")
    for k, v in checks.items():
        print(f"CHECK {k}: {'PASS' if v['ok'] else 'FAIL'} - {v['detail']}")
    print(f"OVERALL_PASS={all_ok}")
    return 0 if all_ok else 1


if __name__ == "__main__":
    sys.exit(main())

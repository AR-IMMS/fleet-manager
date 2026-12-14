#!/usr/bin/env python3
"""Real 2-Binary telemetry-agent E2E Suite for AR-IMMS Fleet Management V2.

Runs end-to-end as a normal non-admin user using foreground `agentctl`
subprocesses with isolated `--state-path` directories, builds `agentctl`,
verifies `node_id` + `agent_id` OTLP attribution on Prometheus, captures real
Grafana screenshots via headless Chrome CDP, and verifies dual-layer (OpAMP +
OTLP) 401 revocation after unlink.

Usage:
    python tests/e2e/run_real_agent_e2e.py
"""

from __future__ import annotations

import argparse
import base64
import ctypes
from datetime import datetime, timezone
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import shutil
import socket
import ssl
import struct
import subprocess
import sys
import time
from typing import Any
import urllib.error
import urllib.parse
import urllib.request
import uuid

REPO_ROOT = Path(__file__).resolve().parents[2]
DEFAULT_TELEMETRY_REPO = REPO_ROOT.parent / "telemetry-agent"
DEFAULT_INFRA_REPO = REPO_ROOT.parent / "ar-imms-infra"

DEFAULT_OTELCOL_CANDIDATES = [
    Path(r"C:\Program Files\AR-IMMS\Telemetry Agent\collector\versions\ar-imms-otelcol-0.2.0-windows-amd64\ar-imms-otelcol.exe"),
    Path("/usr/local/bin/ar-imms-otelcol"),
]
DEFAULT_SUPERVISOR_CANDIDATES = [
    Path(r"C:\Program Files\AR-IMMS\Telemetry Agent\opampsupervisor\versions\opampsupervisor-0.165.0-windows-amd64\opampsupervisor_0.165.0_windows_amd64.exe"),
    Path("/usr/local/bin/opampsupervisor"),
]
DEFAULT_CHROME_CANDIDATES = [
    Path(r"C:\Program Files\Google\Chrome\Application\chrome.exe"),
    Path(r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"),
    Path("/usr/bin/google-chrome"),
    Path("/usr/bin/chromium"),
]

SECRET_KEY_PATTERN = re.compile(
    r"(password|token|access_token|refresh_token|invitation_token|authorization|secret|cookie|set-cookie|recovery_proof|credential)",
    re.IGNORECASE,
)


def is_elevated() -> bool:
    if os.name == "nt":
        try:
            return bool(ctypes.windll.shell32.IsUserAnAdmin())
        except Exception:
            return False
    return hasattr(os, "geteuid") and os.geteuid() == 0


def redact(obj: Any) -> Any:
    if isinstance(obj, dict):
        out: dict[str, Any] = {}
        for k, v in obj.items():
            if isinstance(k, str) and SECRET_KEY_PATTERN.search(k):
                if isinstance(v, str):
                    out[k] = (v[:4] + "...<REDACTED>") if len(v) > 8 else "<REDACTED>"
                elif isinstance(v, dict):
                    out[k] = {sk: "<REDACTED>" for sk in v}
                else:
                    out[k] = "<REDACTED>"
            else:
                out[k] = redact(v)
        return out
    if isinstance(obj, list):
        return [redact(x) for x in obj]
    return obj


def utc_now() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def read_env_value(env_file: Path, key: str) -> str:
    if not env_file.is_file():
        return ""
    for line in env_file.read_text(encoding="utf-8", errors="replace").splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        if k.strip() == key:
            return v.strip().strip('"').strip("'")
    return ""


def first_existing(paths: list[Path], override: str, label: str) -> Path:
    if override:
        p = Path(override).resolve()
        if not p.is_file():
            raise FileNotFoundError(f"{label} not found at {p}")
        return p
    for p in paths:
        if p.is_file():
            return p
    raise FileNotFoundError(f"Unable to locate {label}; searched: {[str(x) for x in paths]}")


class ExchangeRecorder:
    def __init__(self) -> None:
        self.http_exchanges: list[dict[str, Any]] = []
        self.prometheus_queries: list[dict[str, Any]] = []
        self.steps: list[dict[str, Any]] = []

    def record_http(
        self,
        step: str,
        method: str,
        url: str,
        status: int,
        latency_ms: float,
        req_body: Any = None,
        resp_body: Any = None,
        note: str = "",
    ) -> None:
        self.http_exchanges.append(
            {
                "timestamp": utc_now(),
                "step": step,
                "method": method,
                "url": url,
                "status": status,
                "latency_ms": round(latency_ms, 1),
                "request_body": redact(req_body),
                "response_body": redact(resp_body),
                "note": note,
            }
        )

    def record_prom(self, step: str, query: str, status: int, result_count: int, response_body: Any) -> None:
        self.prometheus_queries.append(
            {
                "timestamp": utc_now(),
                "step": step,
                "query": query,
                "status": status,
                "result_count": result_count,
                "response": redact(response_body),
            }
        )

    def mark_step(self, name: str, passed: bool, details: str) -> None:
        status = "PASS" if passed else "FAIL"
        self.steps.append({"step": name, "status": status, "timestamp": utc_now(), "details": details})
        print(f"[{status}] {name}: {details}")


def http_request(
    method: str,
    url: str,
    body: Any = None,
    headers: dict[str, str] | None = None,
    timeout: float = 20.0,
    ssl_ctx: ssl.SSLContext | None = None,
    raw_bytes_response: bool = False,
) -> tuple[int, dict[str, str], Any, float]:
    hdrs = dict(headers or {})
    data = None
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        hdrs.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    t0 = time.perf_counter()
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=ssl_ctx) as resp:
            raw = resp.read()
            ms = (time.perf_counter() - t0) * 1000
            r_hdrs = {k.lower(): v for k, v in resp.headers.items()}
            if raw_bytes_response:
                return resp.status, r_hdrs, raw.decode("utf-8", errors="replace"), ms
            text = raw.decode("utf-8", errors="replace")
            parsed = json.loads(text) if text.strip() else None
            return resp.status, r_hdrs, parsed, ms
    except urllib.error.HTTPError as err:
        raw = err.read().decode("utf-8", errors="replace")
        ms = (time.perf_counter() - t0) * 1000
        r_hdrs = {k.lower(): v for k, v in err.headers.items()}
        try:
            parsed = json.loads(raw) if raw.strip() else None
        except json.JSONDecodeError:
            parsed = raw
        return err.code, r_hdrs, parsed, ms


def poll_until(desc: str, timeout_s: float, interval_s: float, fn: Any) -> Any:
    deadline = time.time() + timeout_s
    last_err = None
    last_val = None
    while time.time() < deadline:
        try:
            ok, val = fn()
            last_val = val
            if ok:
                return val
        except Exception as exc:  # noqa: BLE001
            last_err = exc
        time.sleep(interval_s)
    raise TimeoutError(f"Timed out waiting for {desc} after {timeout_s}s (last={last_val}, err={last_err})")


# ---------------------------------------------------------------------------
# Minimal Stdlib WebSocket + Chrome DevTools Protocol (CDP) Client
# ---------------------------------------------------------------------------


class SimpleCDPClient:
    def __init__(self, ws_url: str) -> None:
        parsed = urllib.parse.urlparse(ws_url)
        self.host = parsed.hostname or "127.0.0.1"
        self.port = parsed.port or 80
        self.path = parsed.path or "/"
        self.sock = socket.create_connection((self.host, self.port), timeout=30.0)
        key = base64.b64encode(os.urandom(16)).decode("ascii")
        handshake = (
            f"GET {self.path} HTTP/1.1\r\n"
            f"Host: {self.host}:{self.port}\r\n"
            f"Upgrade: websocket\r\n"
            f"Connection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\n"
            f"Sec-WebSocket-Version: 13\r\n\r\n"
        )
        self.sock.sendall(handshake.encode("ascii"))
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise RuntimeError("CDP WebSocket handshake closed")
            buf += chunk
        header_bytes, self._extra = buf.split(b"\r\n\r\n", 1)
        if b"101" not in header_bytes.splitlines()[0]:
            raise RuntimeError(f"CDP handshake failed: {header_bytes!r}")
        self._msg_id = 0

    def _recv_exact(self, n: int) -> bytes:
        out = bytearray()
        if self._extra:
            take = min(n, len(self._extra))
            out.extend(self._extra[:take])
            self._extra = self._extra[take:]
        while len(out) < n:
            chunk = self.sock.recv(n - len(out))
            if not chunk:
                raise RuntimeError("CDP socket EOF")
            out.extend(chunk)
        return bytes(out)

    def _send_frame(self, payload: bytes) -> None:
        mask = os.urandom(4)
        length = len(payload)
        header = bytearray([0x81])
        if length < 126:
            header.append(0x80 | length)
        elif length < 65536:
            header.append(0x80 | 126)
            header.extend(struct.pack("!H", length))
        else:
            header.append(0x80 | 127)
            header.extend(struct.pack("!Q", length))
        header.extend(mask)
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
        self.sock.sendall(bytes(header) + masked)

    def _recv_frame(self) -> tuple[int, bytes]:
        b1, b2 = self._recv_exact(2)
        opcode = b1 & 0x0F
        masked = (b2 & 0x80) != 0
        length = b2 & 0x7F
        if length == 126:
            (length,) = struct.unpack("!H", self._recv_exact(2))
        elif length == 127:
            (length,) = struct.unpack("!Q", self._recv_exact(8))
        mask = self._recv_exact(4) if masked else b""
        data = self._recv_exact(length)
        if masked:
            data = bytes(b ^ mask[i % 4] for i, b in enumerate(data))
        return opcode, data

    def call(self, method: str, params: dict[str, Any] | None = None) -> dict[str, Any]:
        self._msg_id += 1
        cid = self._msg_id
        self._send_frame(json.dumps({"id": cid, "method": method, "params": params or {}}).encode("utf-8"))
        while True:
            opcode, data = self._recv_frame()
            if opcode == 0x8:
                raise RuntimeError("CDP connection closed")
            if opcode == 0x9:
                # Ping -> skip
                continue
            if opcode != 0x1:
                continue
            msg = json.loads(data.decode("utf-8"))
            if msg.get("id") == cid:
                if "error" in msg:
                    raise RuntimeError(f"CDP error on {method}: {msg['error']}")
                return msg.get("result", {})

    def close(self) -> None:
        try:
            self.sock.close()
        except Exception:
            pass


def free_tcp_port(preferred: int | None = None, exclude: set[int] | None = None) -> int:
    excluded = exclude or set()
    if preferred is not None and preferred not in excluded:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
            try:
                s.bind(("127.0.0.1", preferred))
                return preferred
            except OSError:
                pass
    while True:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
            s.bind(("127.0.0.1", 0))
            port = int(s.getsockname()[1])
            if port not in excluded:
                return port


def kill_process_tree(pid: int) -> None:
    if pid <= 0:
        return
    if os.name == "nt":
        subprocess.run(["taskkill", "/PID", str(pid), "/T", "/F"], capture_output=True, check=False)
    else:
        try:
            os.kill(pid, 15)
        except OSError:
            pass


def capture_grafana_screenshots(
    chrome_bin: Path,
    chrome_profile: Path,
    grafana_url: str,
    grafana_user: str,
    grafana_password: str,
    node1_id: str,
    overview_png: Path,
    filtered_png: Path,
) -> None:
    port = free_tcp_port()
    chrome_profile.mkdir(parents=True, exist_ok=True)
    proc = subprocess.Popen(
        [
            str(chrome_bin),
            "--headless=new",
            "--disable-gpu",
            "--no-sandbox",
            "--window-size=1600,1300",
            f"--remote-debugging-port={port}",
            f"--user-data-dir={chrome_profile}",
            "about:blank",
        ],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    cdp: SimpleCDPClient | None = None
    try:
        targets: list[dict[str, Any]] = []
        deadline = time.time() + 15.0
        while time.time() < deadline:
            try:
                with urllib.request.urlopen(f"http://127.0.0.1:{port}/json/list", timeout=2.0) as resp:
                    targets = json.loads(resp.read().decode("utf-8"))
                    if any(t.get("type") == "page" and t.get("webSocketDebuggerUrl") for t in targets):
                        break
            except Exception:
                time.sleep(0.25)
        page = next((t for t in targets if t.get("type") == "page" and t.get("webSocketDebuggerUrl")), None)
        if not page:
            raise RuntimeError("Chrome CDP page target not available")
        cdp = SimpleCDPClient(page["webSocketDebuggerUrl"])
        cdp.call("Page.enable")
        cdp.call("Runtime.enable")
        cdp.call("Emulation.setDeviceMetricsOverride", {"width": 1600, "height": 1300, "deviceScaleFactor": 1, "mobile": False})

        # 1. Navigate to Grafana /login and establish authenticated session cookie via POST /login
        cdp.call("Page.navigate", {"url": f"{grafana_url}/login"})
        time.sleep(2.5)
        login_js = json.dumps(
            f"""
            (async () => {{
                const res = await fetch('/login', {{
                    method: 'POST',
                    headers: {{ 'Content-Type': 'application/json' }},
                    body: JSON.stringify({{ user: {json.dumps(grafana_user)}, password: {json.dumps(grafana_password)} }})
                }});
                return res.status;
            }})()
            """
        )
        res = cdp.call(
            "Runtime.evaluate",
            {
                "expression": f"(async () => {{ const r = await fetch('/login', {{ method: 'POST', headers: {{'Content-Type':'application/json'}}, body: JSON.stringify({{user: {json.dumps(grafana_user)}, password: {json.dumps(grafana_password)}}}) }}); return r.status; }})()",
                "awaitPromise": True,
                "returnByValue": True,
            },
        )
        _ = login_js
        login_status = res.get("result", {}).get("value")
        if login_status != 200:
            raise RuntimeError(f"Grafana browser /login failed with status={login_status}")

        def wait_panels_ready() -> None:
            time.sleep(4.0)
            for _ in range(16):
                eval_res = cdp.call(
                    "Runtime.evaluate",
                    {
                        "expression": "document.querySelectorAll('[data-testid=\"data-testid Panel header\"], .panel-container, [data-viz-panel-key]').length",
                        "returnByValue": True,
                    },
                )
                count = int(eval_res.get("result", {}).get("value") or 0)
                if count >= 6:
                    break
                time.sleep(0.5)
            # Let charts draw lines and stat values
            time.sleep(4.5)

        # 2. Capture Overview (All nodes)
        overview_url = f"{grafana_url}/d/arimms-fleet-host-infra?orgId=1&from=now-15m&to=now&kiosk"
        cdp.call("Page.navigate", {"url": overview_url})
        wait_panels_ready()
        shot1 = cdp.call("Page.captureScreenshot", {"format": "png"})
        overview_png.write_bytes(base64.b64decode(shot1["data"]))

        # 3. Capture Filtered by node-1
        filtered_url = (
            f"{grafana_url}/d/arimms-fleet-host-infra?orgId=1&from=now-15m&to=now"
            f"&var-node_id={urllib.parse.quote(node1_id)}&kiosk"
        )
        cdp.call("Page.navigate", {"url": filtered_url})
        wait_panels_ready()
        shot2 = cdp.call("Page.captureScreenshot", {"format": "png"})
        filtered_png.write_bytes(base64.b64decode(shot2["data"]))
    finally:
        if cdp is not None:
            cdp.close()
        kill_process_tree(proc.pid)


def check_revoked_opamp_handshake(fleet_http_url: str, fleet_ca_file: Path, opamp_token: str) -> str:
    """Verify server-side OpAMP endpoint rejects revoked token with 401."""
    parsed = urllib.parse.urlparse(fleet_http_url)
    host = parsed.hostname or "127.0.0.1"
    opamp_port = 28082
    ctx = ssl.create_default_context(cafile=str(fleet_ca_file))
    key = base64.b64encode(os.urandom(16)).decode("ascii")
    req = (
        f"GET /v1/opamp HTTP/1.1\r\n"
        f"Host: {host}:{opamp_port}\r\n"
        f"Upgrade: websocket\r\n"
        f"Connection: Upgrade\r\n"
        f"Sec-WebSocket-Key: {key}\r\n"
        f"Sec-WebSocket-Version: 13\r\n"
        f"Authorization: Bearer {opamp_token}\r\n\r\n"
    )
    with socket.create_connection((host, opamp_port), timeout=5.0) as raw:
        with ctx.wrap_socket(raw, server_hostname=host) as tls_sock:
            tls_sock.sendall(req.encode("ascii"))
            resp = tls_sock.recv(2048).decode("utf-8", errors="replace")
            return resp.splitlines()[0] if resp else "<empty response>"


def build_collector_yaml(health_port: int, host_name: str) -> str:
    os_type = "windows" if os.name == "nt" else "linux"
    return (
        "extensions:\n"
        "  health_check:\n"
        f"    endpoint: 127.0.0.1:{health_port}\n"
        "  bearertokenauth/otlp:\n"
        "    filename: '${env:AR_IMMS_OTLP_TOKEN_FILE}'\n"
        "    retry_on_failure:\n"
        "      enabled: false\n"
        "receivers:\n"
        "  host_metrics:\n"
        "    collection_interval: 5s\n"
        "    scrapers:\n"
        "      cpu: {}\n"
        "      disk: {}\n"
        "      filesystem: {}\n"
        "      load: {}\n"
        "      memory: {}\n"
        "      network: {}\n"
        "processors:\n"
        "  memory_limiter:\n"
        "    check_interval: 5s\n"
        "    limit_mib: 256\n"
        "    spike_limit_mib: 64\n"
        "  resource:\n"
        "    attributes:\n"
        "      - key: host.name\n"
        f"        value: {host_name}\n"
        "        action: upsert\n"
        "      - key: os.type\n"
        f"        value: {os_type}\n"
        "        action: upsert\n"
        "  batch:\n"
        "    send_batch_size: 256\n"
        "    timeout: 2s\n"
        "exporters:\n"
        "  otlp_http/gateway:\n"
        "    endpoint: 'https://${env:OTEL_GATEWAY_ENDPOINT}'\n"
        "    encoding: proto\n"
        "    compression: gzip\n"
        "    auth:\n"
        "      authenticator: bearertokenauth/otlp\n"
        "    tls:\n"
        "      insecure: false\n"
        "      ca_file: '${env:AR_IMMS_OTLP_CA_FILE}'\n"
        "service:\n"
        "  telemetry:\n"
        "    metrics:\n"
        "      level: none\n"
        "  extensions: [health_check, bearertokenauth/otlp]\n"
        "  pipelines:\n"
        "    metrics:\n"
        "      receivers: [host_metrics]\n"
        "      processors: [memory_limiter, resource, batch]\n"
        "      exporters: [otlp_http/gateway]\n"
    )


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    env_file = DEFAULT_INFRA_REPO / "deploy" / ".env"
    core_env_file = DEFAULT_INFRA_REPO / "deploy" / "env" / "core.env"
    default_g_pass = os.environ.get("GRAFANA_ADMIN_PASSWORD") or read_env_value(env_file, "GRAFANA_ADMIN_PASSWORD")
    default_core_pass = os.environ.get("E2E_CORE_PASSWORD") or read_env_value(core_env_file, "IAM_BOOTSTRAP_ADMIN_PASSWORD")
    parser = argparse.ArgumentParser(description="Real 2-agent telemetry-agent E2E verification suite.")
    parser.add_argument("--core-url", default=os.environ.get("E2E_CORE_URL", "http://127.0.0.1:18080"))
    parser.add_argument("--core-identifier", default=os.environ.get("E2E_CORE_IDENTIFIER", "it-admin@example.test"))
    parser.add_argument("--core-password", default=default_core_pass)
    parser.add_argument("--fleet-http-url", default=os.environ.get("E2E_FLEET_HTTP_URL", "https://127.0.0.1:28081"))
    parser.add_argument("--otlp-gateway-endpoint", default=os.environ.get("E2E_OTLP_GATEWAY", "127.0.0.1:14319"))
    parser.add_argument("--grafana-url", default=os.environ.get("E2E_GRAFANA_URL", "http://127.0.0.1:13000"))
    parser.add_argument("--grafana-user", default=os.environ.get("E2E_GRAFANA_USER", "admin"))
    parser.add_argument("--grafana-password", default=default_g_pass)
    parser.add_argument("--telemetry-agent-repo", default=str(DEFAULT_TELEMETRY_REPO))
    parser.add_argument("--otelcol-bin", default="")
    parser.add_argument("--supervisor-bin", default="")
    parser.add_argument("--chrome-bin", default="")
    parser.add_argument("--tmp-dir", default=str(REPO_ROOT / ".tmp-e2e"))
    parser.add_argument("--artifacts-dir", default=str(REPO_ROOT / "artifacts" / "e2e-real-agent"))
    parser.add_argument("--metrics-wait-sec", type=float, default=40.0)
    parser.add_argument(
        "--with-os-service",
        action="store_true",
        help="Optional OS service install check (requires Administrator/root privileges).",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    if args.with_os_service and not is_elevated():
        print(
            "ERROR: --with-os-service requires Administrator (Windows) or root (Linux/macOS) privileges "
            "to register OS services under %ProgramData% / systemd. Re-run in an elevated shell, or omit "
            "--with-os-service to run the standard non-admin foreground --state-path E2E suite.",
            file=sys.stderr,
        )
        return 2

    if not args.core_password:
        print("ERROR: --core-password or E2E_CORE_PASSWORD is required.", file=sys.stderr)
        return 2

    if not args.grafana_password:
        print("ERROR: --grafana-password or GRAFANA_ADMIN_PASSWORD is required.", file=sys.stderr)
        return 2

    run_tag = uuid.uuid4().hex[:8]
    tmp_dir = Path(args.tmp_dir).resolve()
    artifacts_dir = Path(args.artifacts_dir).resolve()
    artifacts_dir.mkdir(parents=True, exist_ok=True)
    if tmp_dir.exists():
        shutil.rmtree(tmp_dir, ignore_errors=True)
    bin_dir = tmp_dir / "bin"
    ca_dir = tmp_dir / "ca"
    bin_dir.mkdir(parents=True, exist_ok=True)
    ca_dir.mkdir(parents=True, exist_ok=True)

    rec = ExchangeRecorder()
    procs: list[tuple[str, subprocess.Popen[str], Any]] = []
    agent_log_files = {
        1: artifacts_dir / "agent_1.log",
        2: artifacts_dir / "agent_2.log",
    }
    agent_state_dirs = {
        1: tmp_dir / "agent-1",
        2: tmp_dir / "agent-2",
    }

    summary_meta: dict[str, Any] = {
        "run_tag": run_tag,
        "started_at": utc_now(),
        "node_ids": {},
        "agent_ids": {},
        "association_ids": {},
        "convergence_sec": {},
        "prometheus_checks": {},
        "revocation": {},
    }
    node_ids: dict[int, str] = {}
    agent_ids: dict[int, str] = {}
    assoc_ids: dict[int, str] = {}
    opamp_handshake_status = ""
    fm_log_lines: list[str] = []
    token = ""
    core_url = args.core_url.rstrip("/")
    fleet_http_url = args.fleet_http_url.rstrip("/")
    grafana_url = args.grafana_url.rstrip("/")
    grafana_auth = base64.b64encode(f"{args.grafana_user}:{args.grafana_password}".encode("utf-8")).decode("ascii")

    def auth_headers(extra: dict[str, str] | None = None) -> dict[str, str]:
        h = {"Authorization": f"Bearer {token}"}
        if extra:
            h.update(extra)
        return h

    def prom_query(step: str, expr: str) -> dict[str, Any]:
        qs = urllib.parse.urlencode({"query": expr})
        url = f"{grafana_url}/api/datasources/proxy/uid/prometheus/api/v1/query?{qs}"
        st, _, body, _ = http_request("GET", url, headers={"Authorization": f"Basic {grafana_auth}"})
        if st != 200 or not isinstance(body, dict) or body.get("status") != "success":
            raise RuntimeError(f"Prometheus query failed ({st}): {expr} -> {body}")
        results = body.get("data", {}).get("result", [])
        rec.record_prom(step, expr, st, len(results), body)
        return body

    try:
        # -----------------------------------------------------------------
        # Build agentctl and locate collector / supervisor / chrome binaries
        # -----------------------------------------------------------------
        telemetry_repo = Path(args.telemetry_agent_repo).resolve()
        ext = ".exe" if os.name == "nt" else ""
        agentctl_bin = bin_dir / f"agentctl{ext}"
        build_res = subprocess.run(
            ["go", "build", "-o", str(agentctl_bin), "./cmd/agentctl"],
            cwd=str(telemetry_repo),
            capture_output=True,
            text=True,
            check=False,
        )
        if build_res.returncode != 0:
            raise RuntimeError(f"Failed to build agentctl: {build_res.stderr or build_res.stdout}")

        otelcol_src = first_existing(DEFAULT_OTELCOL_CANDIDATES, args.otelcol_bin, "ar-imms-otelcol")
        supervisor_src = first_existing(DEFAULT_SUPERVISOR_CANDIDATES, args.supervisor_bin, "opampsupervisor")
        chrome_bin = first_existing(DEFAULT_CHROME_CANDIDATES, args.chrome_bin, "Chrome/Edge browser")

        otelcol_bin = bin_dir / otelcol_src.name
        supervisor_bin = bin_dir / supervisor_src.name
        shutil.copy2(otelcol_src, otelcol_bin)
        shutil.copy2(supervisor_src, supervisor_bin)
        rec.mark_step("00_build_binaries", True, f"Built {agentctl_bin.name}, copied {otelcol_bin.name} & {supervisor_bin.name}")

        # -----------------------------------------------------------------
        # Step 1: Topology (Rack + 2 Physical Nodes) & Invitations
        # -----------------------------------------------------------------
        login_req = {"identifier": args.core_identifier, "password": args.core_password}
        st, _, login_resp, ms = http_request("POST", f"{core_url}/api/v1/auth/login", login_req)
        rec.record_http("step1_login", "POST", f"{core_url}/api/v1/auth/login", st, ms, login_req, login_resp)
        assert st in (200, 201), f"Login failed: {st} {login_resp}"
        token = login_resp["data"]["access_token"]

        st, _, dc, ms = http_request("GET", f"{core_url}/api/v1/asset-topology/data-centers/default", headers=auth_headers())
        rec.record_http("step1_default_dc", "GET", f"{core_url}/api/v1/asset-topology/data-centers/default", st, ms, resp_body=dc)
        assert st == 200
        dc_id = dc["data"]["id"]

        st, _, site, ms = http_request("POST", f"{core_url}/api/v1/asset-topology/data-centers/{dc_id}/sites", {"name": f"e2e-real-site-{run_tag}"}, auth_headers())
        assert st == 201
        site_id = site["data"]["id"]

        st, _, room, ms = http_request("POST", f"{core_url}/api/v1/asset-topology/sites/{site_id}/rooms", {"name": f"e2e-real-room-{run_tag}", "width_mm": 100000, "depth_mm": 20000, "grid_snap_mm": 1000}, auth_headers())
        assert st == 201
        room_id = room["data"]["id"]

        st, _, room_map, _ = http_request("GET", f"{core_url}/api/v1/asset-topology/rooms/{room_id}/map", headers=auth_headers())
        assert st == 200
        layout_rev = str(int(room_map["data"].get("layout_revision", 0)))

        rack_req = {"name": f"e2e-real-rack-{run_tag}", "column": 0, "row": 0, "rotation": 0, "u_capacity": 42}
        st, _, rack, ms = http_request("POST", f"{core_url}/api/v1/asset-topology/rooms/{room_id}/racks", rack_req, auth_headers({"If-Match": f'"{layout_rev}"'}))
        rec.record_http("step1_create_rack", "POST", f"{core_url}/api/v1/asset-topology/rooms/{room_id}/racks", st, ms, rack_req, rack)
        assert st == 201
        rack_id = rack["data"]["id"]

        node_ids: dict[int, str] = {}
        node_names: dict[int, str] = {}
        invitations: dict[int, dict[str, Any]] = {}
        for idx, u_pos in ((1, 1), (2, 3)):
            n_name = f"e2e-real-node-{idx}-{run_tag}"
            node_names[idx] = n_name
            st, _, node_resp, ms = http_request("POST", f"{core_url}/api/v1/asset-topology/assets", {"name": n_name, "asset_type": "NODE"}, auth_headers())
            rec.record_http(f"step1_create_node_{idx}", "POST", f"{core_url}/api/v1/asset-topology/assets", st, ms, {"name": n_name, "asset_type": "NODE"}, node_resp)
            assert st == 201
            nid = node_resp["data"]["id"]
            node_ids[idx] = nid
            st, _, place_resp, ms = http_request("POST", f"{core_url}/api/v1/asset-topology/assets/{nid}/placement", {"rack_id": rack_id, "u_position": u_pos}, auth_headers())
            assert st in (200, 201), f"Place node-{idx} failed: {st} {place_resp}"

            st, _, inv_resp, ms = http_request(
                "POST",
                f"{core_url}/api/v1/fleet/invitations",
                {"node_id": nid},
                auth_headers({"Idempotency-Key": str(uuid.uuid4())}),
            )
            rec.record_http(f"step1_create_invitation_{idx}", "POST", f"{core_url}/api/v1/fleet/invitations", st, ms, {"node_id": nid}, inv_resp)
            assert st == 201
            invitations[idx] = inv_resp["data"]

        summary_meta["node_ids"] = {f"node-{k}": v for k, v in node_ids.items()}
        rec.mark_step("step1_topology_and_invitations", True, f"node-1={node_ids[1]}, node-2={node_ids[2]}")

        # -----------------------------------------------------------------
        # Step 2: Bootstrap CAs + Enroll & Run 2 Real Foreground Agents
        # -----------------------------------------------------------------
        fleet_ca_file = ca_dir / "fleet.crt"
        ingress_ca_file = ca_dir / "ingress.crt"
        for fname, dest in (("fleet.crt", fleet_ca_file), ("ingress.crt", ingress_ca_file)):
            st, _, pem_text, ms = http_request("GET", f"{core_url}/api/v1/fleet/bootstrap/ca/{fname}", raw_bytes_response=True)
            rec.record_http(f"step2_download_{fname}", "GET", f"{core_url}/api/v1/fleet/bootstrap/ca/{fname}", st, ms, resp_body=f"PEM len={len(pem_text)}")
            assert st == 200 and "BEGIN CERTIFICATE" in pem_text, f"Failed downloading {fname}: {st}"
            dest.write_text(pem_text, encoding="utf-8")

        hp1 = free_tcp_port(13133)
        hp2 = free_tcp_port(13134, exclude={hp1})
        sp1 = free_tcp_port(19181, exclude={hp1, hp2})
        sp2 = free_tcp_port(19182, exclude={hp1, hp2, sp1})
        health_ports = {1: hp1, 2: hp2}
        status_ports = {1: sp1, 2: sp2}
        summary_meta["health_ports"] = {f"agent-{k}": v for k, v in health_ports.items()}

        for idx in (1, 2):
            adir = agent_state_dirs[idx]
            sup_state_dir = adir / "credentials" / "opamp-supervisor-state"
            adir.mkdir(parents=True, exist_ok=True)
            sup_state_dir.mkdir(parents=True, exist_ok=True)
            state_json_path = adir / "state.json"
            state_db_path = adir / "state.db"

            state_payload = {
                "collector": {
                    "configRoot": str(adir),
                    "binaryPath": str(otelcol_bin),
                    "configPath": str(adir / "collector.yaml"),
                    "gatewayEndpoint": args.otlp_gateway_endpoint,
                    "healthEndpoint": f"http://127.0.0.1:{health_ports[idx]}",
                    "otlpCAFile": str(ingress_ca_file),
                },
                "supervisor": {
                    "binaryPath": str(supervisor_bin),
                    "configurationPath": "",
                    "stateDirectory": str(sup_state_dir),
                    "enabled": True,
                    "environment": "e2e-real-agent",
                    "hostTags": {"e2e_slot": f"agent-{idx}", "node_name": node_names[idx]},
                },
            }
            state_json_path.write_text(json.dumps(state_payload, indent=2), encoding="utf-8")

            env = os.environ.copy()
            env["AR_IMMS_FLEET_INVITATION_TOKEN"] = invitations[idx]["invitation_token"]
            enroll_cmd = [
                str(agentctl_bin),
                "enroll",
                "--fleet-origin",
                fleet_http_url,
                "--fleet-ca-file",
                str(fleet_ca_file),
                "--state-path",
                str(state_db_path),
                "--provision-supervisor",
            ]
            enr = subprocess.run(enroll_cmd, env=env, capture_output=True, text=True, check=False)
            log_path = agent_log_files[idx]
            log_handle = log_path.open("w", encoding="utf-8")
            log_handle.write(f"=== agent-{idx} ENROLL exit={enr.returncode} ===\n{enr.stdout}\n{enr.stderr}\n")
            log_handle.write(f"=== agent-{idx} RUN stdout/stderr (state={state_db_path}) ===\n")
            log_handle.flush()
            if enr.returncode != 0:
                log_handle.close()
                raise RuntimeError(f"agentctl enroll failed for agent-{idx}: {enr.stderr or enr.stdout}")

            run_cmd = [
                str(agentctl_bin),
                "run",
                "--state-path",
                str(state_db_path),
                "--status-address",
                f"127.0.0.1:{status_ports[idx]}",
            ]
            proc = subprocess.Popen(run_cmd, stdout=log_handle, stderr=subprocess.STDOUT, text=True)
            procs.append((f"agent-{idx}", proc, log_handle))

        agent_ids: dict[int, str] = {}
        assoc_ids: dict[int, str] = {}

        def wait_agents_live() -> tuple[bool, Any]:
            for name, proc, _ in procs:
                if proc.poll() is not None:
                    raise RuntimeError(f"{name} exited prematurely with code {proc.returncode}")
            s, _, b, _ = http_request("GET", f"{core_url}/api/v1/fleet/agents?limit=50", headers=auth_headers())
            if s != 200 or not isinstance(b, dict):
                return False, b
            by_node: dict[str, dict[str, Any]] = {}
            for a in b.get("data", []):
                n = a.get("node") or {}
                nid = n.get("id")
                assoc = a.get("asset_association") or {}
                if nid in (node_ids[1], node_ids[2]) and a.get("trust_status") == "ACTIVE" and assoc.get("association_status") == "ACTIVE":
                    by_node[nid] = a
            if len(by_node) < 2:
                return False, list(by_node.keys())
            for idx in (1, 2):
                aid = by_node[node_ids[idx]]["agent_id"]
                rs, _, rt, _ = http_request("GET", f"{core_url}/api/v1/fleet/agents/{aid}/runtime", headers=auth_headers())
                if rs != 200 or not (rt or {}).get("data", {}).get("live"):
                    return False, {"agent_id": aid, "runtime": rt}
            return True, by_node

        live_by_node = poll_until("both real agents ACTIVE + live", 45.0, 1.0, wait_agents_live)
        for idx in (1, 2):
            a_obj = live_by_node[node_ids[idx]]
            agent_ids[idx] = a_obj["agent_id"]
            assoc_ids[idx] = a_obj["asset_association"]["asset_association_id"]
            st, _, rt_resp, ms = http_request("GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[idx]}/runtime", headers=auth_headers())
            rec.record_http(f"step2_agent_{idx}_runtime", "GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[idx]}/runtime", st, ms, resp_body=rt_resp)

        summary_meta["agent_ids"] = {f"agent-{k}": v for k, v in agent_ids.items()}
        summary_meta["association_ids"] = {f"agent-{k}": v for k, v in assoc_ids.items()}
        rec.mark_step("step2_enroll_and_run_agents", True, f"agent-1={agent_ids[1]}, agent-2={agent_ids[2]} both ACTIVE & live=true")

        # -----------------------------------------------------------------
        # Step 3: Config Revisions & Convergence (distinct health_check ports)
        # -----------------------------------------------------------------
        rev_ids: dict[int, str] = {}
        for idx in (1, 2):
            yaml_body = build_collector_yaml(health_ports[idx], node_names[idx])
            req_body = {"raw_yaml": yaml_body, "description": f"e2e-real-agent-{idx}-{run_tag}"}
            st, _, rev_resp, ms = http_request("POST", f"{core_url}/api/v1/fleet/revisions", req_body, auth_headers())
            rec.record_http(f"step3_create_revision_{idx}", "POST", f"{core_url}/api/v1/fleet/revisions", st, ms, req_body, rev_resp)
            assert st == 201, f"Create revision {idx} failed: {st} {rev_resp}"
            rev_ids[idx] = rev_resp["data"]["revision_id"]

            t_assign = time.perf_counter()
            st, _, as_resp, ms = http_request(
                "PUT",
                f"{core_url}/api/v1/fleet/agents/{agent_ids[idx]}/assignment",
                {"revision_id": rev_ids[idx]},
                auth_headers({"Idempotency-Key": str(uuid.uuid4())}),
            )
            rec.record_http(f"step3_assign_agent_{idx}", "PUT", f"{core_url}/api/v1/fleet/agents/{agent_ids[idx]}/assignment", st, ms, {"revision_id": rev_ids[idx]}, as_resp)
            assert st == 202

            def wait_converged(aid: str = agent_ids[idx], rid: str = rev_ids[idx]) -> tuple[bool, Any]:
                s, _, b, _ = http_request("GET", f"{core_url}/api/v1/fleet/agents/{aid}/assignment", headers=auth_headers())
                if s != 200 or not isinstance(b, dict):
                    return False, b
                d = b.get("data", {})
                if d.get("state") == "CONVERGED" and d.get("desired_revision_id") == rid:
                    return True, d
                if d.get("state") == "ERROR":
                    raise RuntimeError(f"Agent {aid} assignment entered ERROR: {d}")
                return False, d

            conv = poll_until(f"agent-{idx} CONVERGED", 45.0, 0.75, wait_converged)
            elapsed_s = round(time.perf_counter() - t_assign, 2)
            summary_meta["convergence_sec"][f"agent-{idx}"] = elapsed_s
            st, _, conv_full, ms = http_request("GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[idx]}/assignment", headers=auth_headers())
            rec.record_http(f"step3_converged_agent_{idx}", "GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[idx]}/assignment", st, ms, resp_body=conv_full, note=f"converged_in={elapsed_s}s")
            _ = conv

        rec.mark_step("step3_config_convergence", True, f"Both agents CONVERGED (timings={summary_meta['convergence_sec']}s)")

        # -----------------------------------------------------------------
        # Step 4: Wait for Real Telemetry & Verify on Prometheus
        # -----------------------------------------------------------------
        print(f"Waiting {args.metrics_wait_sec:.0f}s for real host_metrics -> otlp-ingress -> otel-gateway -> Prometheus...")
        time.sleep(args.metrics_wait_sec)

        agent2_baseline_samples: list[tuple[float, float]] = []
        for idx in (1, 2):
            nid = node_ids[idx]
            aid = agent_ids[idx]
            cpu_q = f'system_cpu_time_seconds_total{{node_id="{nid}",agent_id="{aid}"}}'
            cpu_body = prom_query(f"step4_prom_cpu_node_{idx}", cpu_q)
            cpu_results = cpu_body["data"]["result"]
            assert len(cpu_results) > 0, f"No Prometheus CPU series for node-{idx} ({nid}) agent-{idx} ({aid})"
            for series in cpu_results:
                m = series.get("metric", {})
                assert m.get("node_id") == nid and m.get("agent_id") == aid, f"Label mismatch: {m}"
                if idx == 2:
                    ts, val = series["value"]
                    agent2_baseline_samples.append((float(ts), float(val)))

            mem_q = f'system_memory_usage_bytes{{node_id="{nid}",agent_id="{aid}"}}'
            mem_body = prom_query(f"step4_prom_mem_node_{idx}", mem_q)
            mem_results = mem_body["data"]["result"]
            assert len(mem_results) > 0, f"No Prometheus Memory series for node-{idx}"

            summary_meta["prometheus_checks"][f"node-{idx}"] = {
                "cpu_series_count": len(cpu_results),
                "memory_series_count": len(mem_results),
                "sample_labels": redact(cpu_results[0]["metric"]),
            }

        rec.mark_step(
            "step4_prometheus_verification",
            True,
            f"Verified node_id + agent_id time-series for both nodes: {summary_meta['prometheus_checks']}",
        )

        # -----------------------------------------------------------------
        # Step 5: Capture 2 Real Grafana Screenshots via Headless Chrome CDP
        # -----------------------------------------------------------------
        overview_png = artifacts_dir / "grafana_overview.png"
        filtered_png = artifacts_dir / "grafana_filtered_node.png"
        capture_grafana_screenshots(
            chrome_bin=chrome_bin,
            chrome_profile=tmp_dir / "chrome-profile",
            grafana_url=grafana_url,
            grafana_user=args.grafana_user,
            grafana_password=args.grafana_password,
            node1_id=node_ids[1],
            overview_png=overview_png,
            filtered_png=filtered_png,
        )
        assert overview_png.is_file() and overview_png.stat().st_size > 10_000
        assert filtered_png.is_file() and filtered_png.stat().st_size > 10_000
        rec.mark_step("step5_grafana_screenshots", True, f"Saved {overview_png.name} and {filtered_png.name}")

        # -----------------------------------------------------------------
        # Step 6: Unlink node-1 & Verify Dual-Layer 401 (OpAMP + OTLP)
        # -----------------------------------------------------------------
        sup1_token_path = agent_state_dirs[1] / "credentials" / "opamp-supervisor.token"
        sup1_token = sup1_token_path.read_text(encoding="utf-8").strip() if sup1_token_path.is_file() else ""

        st, _, unlink_body, ms = http_request(
            "POST",
            f"{core_url}/api/v1/fleet/asset-associations/{assoc_ids[1]}/unlink",
            headers=auth_headers(),
        )
        rec.record_http("step6_unlink_node1", "POST", f"{core_url}/api/v1/fleet/asset-associations/{assoc_ids[1]}/unlink", st, ms, resp_body=unlink_body)
        assert st == 204 and unlink_body is None, f"Expected 204 from unlink, got {st}"

        def wait_agent1_revoked() -> tuple[bool, Any]:
            s, _, b, _ = http_request("GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[1]}", headers=auth_headers())
            if s != 200 or not isinstance(b, dict):
                return False, b
            d = b.get("data", {})
            if d.get("trust_status") == "REVOKED":
                rs, _, rt, _ = http_request("GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[1]}/runtime", headers=auth_headers())
                if rs == 200 and (rt or {}).get("data", {}).get("live") is False:
                    return True, d
            return False, d

        poll_until("agent-1 REVOKED & disconnected", 25.0, 0.5, wait_agent1_revoked)

        # Wait for OTLP exporter inside agent-1 collector to log 401 Unauthorized
        sup1_agent_log = agent_state_dirs[1] / "credentials" / "opamp-supervisor-state" / "agent.log"

        def wait_otlp_401() -> tuple[bool, str]:
            if not sup1_agent_log.is_file():
                return False, "agent.log not present yet"
            txt = sup1_agent_log.read_text(encoding="utf-8", errors="replace")
            has_401 = "401" in txt and ("Unauthorized" in txt or "otlp_http" in txt or "Exporting failed" in txt)
            return has_401, f"agent.log len={len(txt)}"

        poll_until("agent-1 collector OTLP 401 log", 35.0, 1.0, wait_otlp_401)

        # Check fleet-manager logs + direct OpAMP handshake with revoked supervisor token
        fm_logs_proc = subprocess.run(
            ["docker", "logs", "ar-imms-fleet-manager-1", "--since", "2m"],
            capture_output=True,
            text=True,
            check=False,
        )
        fm_log_lines = [
            line for line in (fm_logs_proc.stdout + "\n" + fm_logs_proc.stderr).splitlines()
            if agent_ids[1] in line or "401" in line or "revoke" in line.lower() or "opamp" in line.lower()
        ]
        if sup1_token:
            opamp_handshake_status = check_revoked_opamp_handshake(fleet_http_url, fleet_ca_file, sup1_token)
            assert "401" in opamp_handshake_status, f"Expected OpAMP 401 on revoked token, got: {opamp_handshake_status}"

        # Verify agent-2 continues sending healthy metrics cleanly after agent-1 revocation
        time.sleep(15.0)
        st, _, a2_rt, _ = http_request("GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[2]}/runtime", headers=auth_headers())
        assert st == 200 and a2_rt["data"]["live"] is True, f"agent-2 should remain live: {a2_rt}"

        a2_after_body = prom_query(
            "step6_prom_cpu_node_2_after_unlink",
            f'system_cpu_time_seconds_total{{node_id="{node_ids[2]}",agent_id="{agent_ids[2]}"}}',
        )
        a2_after_samples = [(float(s["value"][0]), float(s["value"][1])) for s in a2_after_body["data"]["result"]]
        max_before_ts = max(ts for ts, _ in agent2_baseline_samples)
        max_after_ts = max(ts for ts, _ in a2_after_samples)
        assert max_after_ts > max_before_ts, f"agent-2 Prometheus timestamp did not advance: {max_before_ts} -> {max_after_ts}"

        summary_meta["revocation"] = {
            "unlinked_node": node_ids[1],
            "unlinked_agent": agent_ids[1],
            "opamp_handshake_with_revoked_token": opamp_handshake_status,
            "otlp_401_observed_in_collector_log": True,
            "agent2_live_after_unlink": True,
            "agent2_prom_ts_before": max_before_ts,
            "agent2_prom_ts_after": max_after_ts,
        }
        rec.mark_step(
            "step6_revoke_and_dual_401",
            True,
            f"agent-1 blocked on OpAMP ({opamp_handshake_status}) & OTLP (401 in agent_1.log); agent-2 healthy & advancing ({max_before_ts}->{max_after_ts})",
        )
        summary_meta["finished_at"] = utc_now()
        summary_meta["status"] = "PASS"
        exit_code = 0

    except Exception as exc:  # noqa: BLE001
        summary_meta["finished_at"] = utc_now()
        summary_meta["status"] = "FAIL"
        summary_meta["error"] = str(exc)
        rec.mark_step("e2e_failure", False, str(exc))
        exit_code = 1

    finally:
        # -----------------------------------------------------------------
        # Step 7: Terminate all agent subprocess trees, collect logs & clean ./.tmp-e2e/
        # -----------------------------------------------------------------
        for _, proc, handle in procs:
            kill_process_tree(proc.pid)
            try:
                if not handle.closed:
                    handle.flush()
                    handle.close()
            except Exception:
                pass
        time.sleep(1.5)
        for idx in (1, 2):
            sup_log = agent_state_dirs[idx] / "credentials" / "opamp-supervisor-state" / "agent.log"
            extra_sections: list[str] = []
            if sup_log.is_file():
                extra_sections.append(
                    f"\n=== agent-{idx} opamp-supervisor-state/agent.log (Collector OTLP/Runtime) ===\n"
                    + sup_log.read_text(encoding="utf-8", errors="replace")
                )
            if idx == 1 and (opamp_handshake_status or fm_log_lines):
                extra_sections.append(
                    "\n=== agent-1 OpAMP Revocation Evidence (fleet-manager + WS handshake) ===\n"
                    f"Direct OpAMP WebSocket handshake with agent-1 revoked bearer token: {opamp_handshake_status}\n"
                    "Relevant fleet-manager container logs:\n" + "\n".join(fm_log_lines[-15:]) + "\n"
                )
            if extra_sections and agent_log_files[idx].exists():
                with agent_log_files[idx].open("a", encoding="utf-8") as fh:
                    for sec in extra_sections:
                        fh.write(sec)
        for _ in range(5):
            if not tmp_dir.exists():
                break
            shutil.rmtree(tmp_dir, ignore_errors=True)
            time.sleep(0.5)

        rec.mark_step("step7_cleanup", not tmp_dir.exists(), f"Removed {tmp_dir}: {not tmp_dir.exists()}")

        evidence_json = {
            "summary": redact(summary_meta),
            "steps": rec.steps,
            "http_exchanges": rec.http_exchanges,
            "prometheus_queries": rec.prometheus_queries,
        }
        (artifacts_dir / "api_and_prom_responses.json").write_text(
            json.dumps(evidence_json, indent=2) + "\n",
            encoding="utf-8",
        )

        lines = [
            "# AR-IMMS Real 2-Agent E2E Verification Report",
            "",
            f"- **Status:** `{summary_meta.get('status')}`",
            f"- **Run Tag:** `{run_tag}`",
            f"- **Started At:** `{summary_meta.get('started_at')}`",
            f"- **Finished At:** `{summary_meta.get('finished_at')}`",
            f"- **Node 1:** `{node_ids.get(1, '') if 'node_ids' in locals() else ''}` -> Agent 1: `{agent_ids.get(1, '') if 'agent_ids' in locals() else ''}`",
            f"- **Node 2:** `{node_ids.get(2, '') if 'node_ids' in locals() else ''}` -> Agent 2: `{agent_ids.get(2, '') if 'agent_ids' in locals() else ''}`",
            f"- **Convergence Time (sec):** `{summary_meta.get('convergence_sec')}`",
            "",
            "## Step Results",
            "",
            "| Step | Status | Timestamp | Details |",
            "|---|---|---|---|",
        ]
        for s in rec.steps:
            lines.append(f"| `{s['step']}` | `{s['status']}` | `{s['timestamp']}` | {s['details']} |")
        lines.extend(
            [
                "",
                "## Prometheus Attribution Summary",
                "",
                "```json",
                json.dumps(summary_meta.get("prometheus_checks", {}), indent=2),
                "```",
                "",
                "## Dual-Layer Revocation Evidence",
                "",
                "```json",
                json.dumps(summary_meta.get("revocation", {}), indent=2),
                "```",
            ]
        )
        (artifacts_dir / "REPORT.md").write_text("\n".join(lines) + "\n", encoding="utf-8")

    return exit_code


if __name__ == "__main__":
    sys.exit(main())

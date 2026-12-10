"""Pure Python 3 stdlib helpers for AR-IMMS cross-platform E2E tests."""

from __future__ import annotations

import ctypes
from dataclasses import dataclass, field
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import signal
import ssl
import subprocess
import time
from typing import Any
import urllib.error
import urllib.request
import uuid


REDACTED = "[REDACTED]"


def utc_now_iso() -> str:
    return datetime.now(timezone.utc).isoformat()


def build_ssl_context(ca_file: str = "", insecure_tls: bool = False) -> ssl.SSLContext:
    if insecure_tls:
        ctx = ssl.create_default_context()
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE
        return ctx
    if ca_file:
        return ssl.create_default_context(cafile=ca_file)
    return ssl.create_default_context()


def redact_headers(headers: dict[str, str]) -> dict[str, str]:
    out: dict[str, str] = {}
    for key, value in headers.items():
        if key.lower() in {"authorization", "cookie", "x-api-key"}:
            out[key] = "Bearer " + REDACTED if value.lower().startswith("bearer ") else REDACTED
        else:
            out[key] = value
    return out


def unwrap_data(body: Any) -> Any:
    if isinstance(body, dict) and "data" in body:
        return body["data"]
    return body


def extract_next_cursor(body: Any) -> str | None:
    if not isinstance(body, dict):
        return None
    meta = body.get("meta")
    if isinstance(meta, dict):
        pagination = meta.get("pagination")
        if isinstance(pagination, dict) and pagination.get("next_cursor"):
            return str(pagination["next_cursor"])
    pagination = body.get("pagination")
    if isinstance(pagination, dict) and pagination.get("next_cursor"):
        return str(pagination["next_cursor"])
    return None


@dataclass
class HttpExchange:
    method: str
    url: str
    request_headers: dict[str, str]
    request_body: Any
    status_code: int
    response_body: Any
    latency_ms: float
    error: str = ""

    def to_dict(self) -> dict[str, Any]:
        return {
            "method": self.method,
            "url": self.url,
            "request_headers": self.request_headers,
            "request_body": self.request_body,
            "status_code": self.status_code,
            "response_body": self.response_body,
            "latency_ms": round(self.latency_ms, 2),
            "error": self.error,
        }


class HttpClient:
    """Minimal stdlib HTTP JSON client that captures redacted request/response logs."""

    def __init__(self, ssl_context: ssl.SSLContext | None = None, timeout_sec: float = 20.0) -> None:
        self.ssl_context = ssl_context
        self.timeout_sec = timeout_sec

    def request_json(
        self,
        method: str,
        url: str,
        headers: dict[str, str] | None = None,
        body: Any = None,
    ) -> HttpExchange:
        req_headers = dict(headers or {})
        raw_payload: bytes | None = None
        if body is not None:
            raw_payload = json.dumps(body).encode("utf-8")
            req_headers.setdefault("Content-Type", "application/json")

        req = urllib.request.Request(url=url, data=raw_payload, method=method.upper())
        for key, value in req_headers.items():
            req.add_header(key, value)

        started = time.perf_counter()
        status_code = 0
        resp_text = ""
        err_msg = ""
        try:
            with urllib.request.urlopen(req, timeout=self.timeout_sec, context=self.ssl_context) as resp:
                status_code = resp.status
                resp_text = resp.read().decode("utf-8", errors="replace")
        except urllib.error.HTTPError as exc:
            status_code = exc.code
            resp_text = exc.read().decode("utf-8", errors="replace")
        except Exception as exc:  # noqa: BLE001
            err_msg = str(exc)

        latency_ms = (time.perf_counter() - started) * 1000.0
        parsed_body: Any = None
        if resp_text.strip():
            try:
                parsed_body = json.loads(resp_text)
            except json.JSONDecodeError:
                parsed_body = resp_text

        return HttpExchange(
            method=method.upper(),
            url=url,
            request_headers=redact_headers(req_headers),
            request_body=body,
            status_code=status_code,
            response_body=parsed_body,
            latency_ms=latency_ms,
            error=err_msg,
        )


def core_login(client: HttpClient, core_url: str, identifier: str, password: str) -> str:
    url = core_url.rstrip("/") + "/api/v1/auth/login"
    ex = client.request_json("POST", url, body={"identifier": identifier, "password": password})
    if ex.status_code not in (200, 201):
        raise RuntimeError(f"Core login failed ({ex.status_code}): {ex.response_body or ex.error}")
    data = unwrap_data(ex.response_body)
    if isinstance(data, dict):
        for key in ("access_token", "accessToken", "token"):
            val = data.get(key)
            if isinstance(val, str) and val.strip():
                return val.strip()
    raise RuntimeError("Core login response missing access token")


def auth_headers(token: str, idempotency: bool = False) -> dict[str, str]:
    headers = {
        "Authorization": f"Bearer {token}",
        "Content-Type": "application/json",
    }
    if idempotency:
        headers["Idempotency-Key"] = str(uuid.uuid4())
    return headers


@dataclass
class AssertionResult:
    name: str
    passed: bool
    detail: str = ""


@dataclass
class CaseRecord:
    case_id: str
    title: str
    status: str = "PASS"
    duration_ms: float = 0.0
    note: str = ""
    exchanges: list[dict[str, Any]] = field(default_factory=list)
    assertions: list[dict[str, Any]] = field(default_factory=list)
    started_at: str = field(default_factory=utc_now_iso)


class CaseRecorder:
    """Records per-case HTTP logs, assertions, and final Markdown/JSON summaries."""

    def __init__(self, run_dir: Path) -> None:
        self.run_dir = run_dir
        self.run_dir.mkdir(parents=True, exist_ok=True)
        self.cases: list[CaseRecord] = []

    def record(
        self,
        case_id: str,
        title: str,
        exchanges: list[HttpExchange],
        assertions: list[AssertionResult],
        started_perf: float,
        note: str = "",
        skipped: bool = False,
    ) -> CaseRecord:
        duration_ms = (time.perf_counter() - started_perf) * 1000.0
        status = "SKIP" if skipped else ("PASS" if all(a.passed for a in assertions) else "FAIL")
        rec = CaseRecord(
            case_id=case_id,
            title=title,
            status=status,
            duration_ms=round(duration_ms, 2),
            note=note,
            exchanges=[ex.to_dict() for ex in exchanges],
            assertions=[{"name": a.name, "status": "PASS" if a.passed else "FAIL", "detail": a.detail} for a in assertions],
        )
        self.cases.append(rec)
        case_file = self.run_dir / f"{case_id}.json"
        payload = {
            "case_id": rec.case_id,
            "title": rec.title,
            "status": rec.status,
            "duration_ms": rec.duration_ms,
            "note": rec.note,
            "started_at": rec.started_at,
            "exchanges": rec.exchanges,
            "assertions": rec.assertions,
        }
        case_file.write_text(json.dumps(payload, indent=2) + "\n", encoding="utf-8")
        return rec

    def write_summary(self, run_id: str) -> tuple[Path, Path]:
        passed = sum(1 for c in self.cases if c.status == "PASS")
        failed = sum(1 for c in self.cases if c.status == "FAIL")
        skipped = sum(1 for c in self.cases if c.status == "SKIP")

        summary_json_path = self.run_dir / "summary.json"
        summary_data = {
            "run_id": run_id,
            "generated_at": utc_now_iso(),
            "totals": {"total": len(self.cases), "pass": passed, "fail": failed, "skip": skipped},
            "cases": [
                {
                    "case_id": c.case_id,
                    "title": c.title,
                    "status": c.status,
                    "duration_ms": c.duration_ms,
                    "note": c.note,
                }
                for c in self.cases
            ],
        }
        summary_json_path.write_text(json.dumps(summary_data, indent=2) + "\n", encoding="utf-8")

        lines = [
            f"# AR-IMMS Fleet E2E Summary (`{run_id}`)",
            "",
            f"- **Total:** {len(self.cases)} | **PASS:** {passed} | **FAIL:** {failed} | **SKIP:** {skipped}",
            "",
            "| Test Case | Status | Duration (ms) | Note |",
            "| :--- | :--- | ---: | :--- |",
        ]
        for c in self.cases:
            safe_note = c.note.replace("\n", " ").replace("|", "/")
            lines.append(f"| `{c.case_id}` — {c.title} | **{c.status}** | {c.duration_ms:.1f} | {safe_note} |")

        summary_md_path = self.run_dir / "summary.md"
        summary_md_path.write_text("\n".join(lines) + "\n", encoding="utf-8")
        return summary_md_path, summary_json_path


def save_state(run_dir: Path, logs_root: Path, state: dict[str, Any]) -> tuple[Path, Path]:
    run_state_path = run_dir / "state.json"
    latest_path = logs_root / "latest_state.json"
    serialized = json.dumps(state, indent=2) + "\n"
    run_state_path.write_text(serialized, encoding="utf-8")
    latest_path.write_text(serialized, encoding="utf-8")
    return run_state_path, latest_path


def load_state(state_path: Path) -> dict[str, Any]:
    return json.loads(state_path.read_text(encoding="utf-8"))


def is_pid_alive(pid: int | None) -> bool:
    if not pid or pid <= 0:
        return False
    if os.name == "nt":
        PROCESS_QUERY_LIMITED_INFORMATION = 0x1000
        STILL_ACTIVE = 259
        kernel32 = ctypes.windll.kernel32  # type: ignore[attr-defined]
        handle = kernel32.OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, False, int(pid))
        if not handle:
            return False
        try:
            exit_code = ctypes.c_ulong()
            if not kernel32.GetExitCodeProcess(handle, ctypes.byref(exit_code)):
                return False
            return exit_code.value == STILL_ACTIVE
        finally:
            kernel32.CloseHandle(handle)
    try:
        os.kill(pid, 0)
        return True
    except OSError:
        return False


def terminate_pid(pid: int | None, timeout_sec: float = 10.0) -> bool:
    if not is_pid_alive(pid):
        return False
    assert pid is not None
    if os.name == "nt":
        PROCESS_TERMINATE = 0x0001
        kernel32 = ctypes.windll.kernel32  # type: ignore[attr-defined]
        handle = kernel32.OpenProcess(PROCESS_TERMINATE, False, int(pid))
        if handle:
            try:
                if kernel32.TerminateProcess(handle, 1):
                    return True
            finally:
                kernel32.CloseHandle(handle)
        try:
            os.kill(pid, signal.SIGTERM)
            return True
        except OSError:
            return False
    try:
        os.kill(pid, signal.SIGTERM)
    except OSError:
        return False
    deadline = time.time() + timeout_sec
    while time.time() < deadline:
        if not is_pid_alive(pid):
            return True
        time.sleep(0.25)
    try:
        os.kill(pid, signal.SIGKILL)
    except OSError:
        pass
    return True

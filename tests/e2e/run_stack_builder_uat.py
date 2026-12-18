#!/usr/bin/env python3
"""Automated UAT-01..UAT-16 verification suite for Stack-Aware Telemetry Builder & Secret Injection.

Covers:
  - Phase 1 (UAT-01..UAT-10): Control Plane APIs (templates metadata, instantiate-bundle,
    SecretGuard 409 rejections, composer/compile dry-run & persist, OS platform metadata,
    live compatibility-check, and revision referenced_env_vars).
  - Phase 2 (UAT-11..UAT-16): Real Agent Binary + collector.env (agentctl env set/list,
    reserved variable guard, strict ACL fail-closed check, 2x Redis containers with distinct
    passwords on 16379/16380 sharing one Revision, missing-secret auth failure, and Policy rollout).

Usage:
    python tests/e2e/run_stack_builder_uat.py
"""

from __future__ import annotations

import argparse
import copy
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import socket
import ssl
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
    Path(r"C:\ProgramData\AR-IMMS\collector\versions\otelcol-contrib-0.160.0-windows-amd64\otelcol-contrib.exe"),
]
DEFAULT_SUPERVISOR_CANDIDATES = [
    Path(r"C:\Program Files\AR-IMMS\Telemetry Agent\opampsupervisor\versions\opampsupervisor-0.165.0-windows-amd64\opampsupervisor_0.165.0_windows_amd64.exe"),
    Path("/usr/local/bin/opampsupervisor"),
]

SECRET_KEY_PATTERN = re.compile(
    r"(password|token|access_token|refresh_token|invitation_token|authorization|secret|cookie|set-cookie|recovery_proof|credential)",
    re.IGNORECASE,
)


def redact(obj: Any, extra_secrets: list[str] | None = None) -> Any:
    secrets_list = [s for s in (extra_secrets or []) if s]
    if isinstance(obj, dict):
        out: dict[str, Any] = {}
        for k, v in obj.items():
            if isinstance(k, str) and SECRET_KEY_PATTERN.search(k):
                if isinstance(v, str):
                    out[k] = (v[:4] + "...<REDACTED>") if len(v) > 8 else "<REDACTED>"
                else:
                    out[k] = "<REDACTED>"
            else:
                out[k] = redact(v, secrets_list)
        return out
    if isinstance(obj, list):
        return [redact(x, secrets_list) for x in obj]
    if isinstance(obj, str):
        masked = obj
        for sec in secrets_list:
            masked = masked.replace(sec, "<REDACTED>")
        return masked
    return obj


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


def free_tcp_port(preferred: int, exclude: set[int] | None = None) -> int:
    blocked = exclude or set()
    for candidate in [preferred] + list(range(preferred + 1, preferred + 200)):
        if candidate in blocked:
            continue
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
            try:
                s.bind(("127.0.0.1", candidate))
                return candidate
            except OSError:
                continue
    raise RuntimeError(f"No free TCP port near {preferred}")


def kill_process_tree(pid: int) -> None:
    if pid <= 0:
        return
    if os.name == "nt":
        subprocess.run(["taskkill", "/F", "/T", "/PID", str(pid)], capture_output=True, check=False)
    else:
        try:
            os.kill(pid, 15)
        except OSError:
            pass


class UATRecorder:
    def __init__(self, secret_values: list[str]) -> None:
        self.secret_values = secret_values
        self.uats: list[dict[str, Any]] = []
        self.http_exchanges: list[dict[str, Any]] = []

    def record_uat(self, uat_id: str, passed: bool, details: str) -> None:
        status = "PASS" if passed else "FAIL"
        self.uats.append({"uat_id": uat_id, "status": status, "details": redact(details, self.secret_values)})
        print(f"[{status}] {uat_id}: {redact(details, self.secret_values)}")

    def record_http(self, step: str, method: str, url: str, status: int, req_body: Any = None, resp_body: Any = None) -> None:
        self.http_exchanges.append(
            {
                "step": step,
                "method": method,
                "url": url,
                "status": status,
                "request_body": redact(req_body, self.secret_values),
                "response_body": redact(resp_body, self.secret_values),
            }
        )


def http_request(
    method: str,
    url: str,
    body: Any = None,
    headers: dict[str, str] | None = None,
    timeout: float = 20.0,
    raw_bytes_response: bool = False,
) -> tuple[int, dict[str, str], Any]:
    hdrs = dict(headers or {})
    data = None
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        hdrs.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
            r_hdrs = {k.lower(): v for k, v in resp.headers.items()}
            if raw_bytes_response:
                return resp.status, r_hdrs, raw.decode("utf-8", errors="replace")
            text = raw.decode("utf-8", errors="replace")
            return resp.status, r_hdrs, (json.loads(text) if text.strip() else None)
    except urllib.error.HTTPError as err:
        raw = err.read().decode("utf-8", errors="replace")
        r_hdrs = {k.lower(): v for k, v in err.headers.items()}
        try:
            parsed = json.loads(raw) if raw.strip() else None
        except json.JSONDecodeError:
            parsed = raw
        return err.code, r_hdrs, parsed


def poll_until(desc: str, timeout_s: float, interval_s: float, fn: Any) -> Any:
    deadline = time.time() + timeout_s
    last_val = None
    last_err = None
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


def inject_telemetry_level_none(raw_yaml: str) -> str:
    """Sets service.telemetry.metrics.level: none so multiple local collectors avoid :8888 port collisions."""
    marker = "\nservice:\n"
    if "telemetry:" in raw_yaml:
        return raw_yaml
    if marker in raw_yaml:
        return raw_yaml.replace(marker, "\nservice:\n  telemetry:\n    metrics:\n      level: none\n", 1)
    if raw_yaml.startswith("service:\n"):
        return raw_yaml.replace("service:\n", "service:\n  telemetry:\n    metrics:\n      level: none\n", 1)
    return raw_yaml + "\nservice:\n  telemetry:\n    metrics:\n      level: none\n"


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    env_file = DEFAULT_INFRA_REPO / "deploy" / ".env"
    core_env_file = DEFAULT_INFRA_REPO / "deploy" / "env" / "core.env"
    default_g_pass = os.environ.get("GRAFANA_ADMIN_PASSWORD") or read_env_value(env_file, "GRAFANA_ADMIN_PASSWORD")
    default_core_pass = (
        os.environ.get("E2E_CORE_PASSWORD")
        or read_env_value(core_env_file, "IAM_BOOTSTRAP_PASSWORD")
        or read_env_value(core_env_file, "IAM_BOOTSTRAP_ADMIN_PASSWORD")
    )
    default_core_ident = (
        os.environ.get("E2E_CORE_IDENTIFIER")
        or read_env_value(core_env_file, "IAM_BOOTSTRAP_EMAIL")
        or "it-admin@example.test"
    )

    parser = argparse.ArgumentParser(description="Automated UAT-01..UAT-16 suite for Stack-Aware Builder & Secret Injection.")
    parser.add_argument("--core-url", default=os.environ.get("E2E_CORE_URL", "http://127.0.0.1:18080"))
    parser.add_argument("--core-identifier", default=default_core_ident)
    parser.add_argument("--core-password", default=default_core_pass)
    parser.add_argument("--fleet-http-url", default=os.environ.get("E2E_FLEET_HTTP_URL", "https://127.0.0.1:28081"))
    parser.add_argument("--otlp-gateway-endpoint", default=os.environ.get("E2E_OTLP_GATEWAY", "127.0.0.1:14319"))
    parser.add_argument("--grafana-url", default=os.environ.get("E2E_GRAFANA_URL", "http://127.0.0.1:13000"))
    parser.add_argument("--grafana-user", default=os.environ.get("E2E_GRAFANA_USER", "admin"))
    parser.add_argument("--grafana-password", default=default_g_pass)
    parser.add_argument("--telemetry-agent-repo", default=str(DEFAULT_TELEMETRY_REPO))
    parser.add_argument("--otelcol-bin", default="")
    parser.add_argument("--supervisor-bin", default="")
    parser.add_argument("--redis-port-1", type=int, default=16379)
    parser.add_argument("--redis-port-2", type=int, default=16380)
    parser.add_argument("--skip-docker-redis", action="store_true")
    parser.add_argument("--artifacts-dir", default=str(REPO_ROOT / ".tmp-e2e" / "stack_builder_uat"))
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    if not args.core_password:
        print("Missing --core-password or IAM_BOOTSTRAP_ADMIN_PASSWORD in ar-imms-infra/deploy/env/core.env", file=sys.stderr)
        return 2

    run_tag = uuid.uuid4().hex[:8]
    redis_pw_1 = f"uat-pw1-{secrets.token_hex(6)}"
    redis_pw_2 = f"uat-pw2-{secrets.token_hex(6)}"
    canary_secret = "S3cret!"
    rec = UATRecorder([redis_pw_1, redis_pw_2, canary_secret, args.core_password])

    artifacts_dir = Path(args.artifacts_dir).resolve()
    artifacts_dir.mkdir(parents=True, exist_ok=True)
    tmp_dir = REPO_ROOT / ".tmp-e2e" / f"uat-work-{run_tag}"
    if tmp_dir.exists():
        shutil.rmtree(tmp_dir, ignore_errors=True)
    bin_dir = tmp_dir / "bin"
    ca_dir = tmp_dir / "ca"
    logs_dir = tmp_dir / "uat-logs"
    bin_dir.mkdir(parents=True, exist_ok=True)
    ca_dir.mkdir(parents=True, exist_ok=True)
    logs_dir.mkdir(parents=True, exist_ok=True)
    (logs_dir / "redis.log").write_text("2026-12-15T12:00:00Z Ready to accept connections\n", encoding="utf-8")

    core_url = args.core_url.rstrip("/")
    fleet_http_url = args.fleet_http_url.rstrip("/")
    grafana_url = args.grafana_url.rstrip("/")
    redis_containers = [f"arimms-uat-redis1-{run_tag}", f"arimms-uat-redis2-{run_tag}"]
    procs: list[tuple[str, subprocess.Popen[str], Any]] = []
    assoc_ids: dict[int, str] = {}
    created_policies: list[str] = []
    token = ""

    def auth_headers(extra: dict[str, str] | None = None) -> dict[str, str]:
        h = {"Authorization": f"Bearer {token}"}
        if extra:
            h.update(extra)
        return h

    def run_agentctl_env(agentctl_bin: Path, state_db: Path, subcmd: list[str], stdin_val: str | None = None) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [str(agentctl_bin), "env", *subcmd, "--state-path", str(state_db)],
            input=stdin_val,
            capture_output=True,
            text=True,
            check=False,
        )

    try:
        # ------------------------------------------------------------------
        # Build agentctl & verify collector/supervisor binaries
        # ------------------------------------------------------------------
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

        otelcol_src = first_existing(DEFAULT_OTELCOL_CANDIDATES, args.otelcol_bin, "otelcol")
        supervisor_src = first_existing(DEFAULT_SUPERVISOR_CANDIDATES, args.supervisor_bin, "opampsupervisor")
        otelcol_bin = bin_dir / otelcol_src.name
        supervisor_bin = bin_dir / supervisor_src.name
        shutil.copy2(otelcol_src, otelcol_bin)
        shutil.copy2(supervisor_src, supervisor_bin)

        # Start 2 Redis containers with distinct passwords on distinct ports
        if not args.skip_docker_redis:
            for idx, (cname, port, pw) in enumerate(
                [(redis_containers[0], args.redis_port_1, redis_pw_1), (redis_containers[1], args.redis_port_2, redis_pw_2)],
                start=1,
            ):
                subprocess.run(["docker", "rm", "-f", cname], capture_output=True, check=False)
                r = subprocess.run(
                    [
                        "docker", "run", "-d", "--name", cname,
                        "-p", f"127.0.0.1:{port}:6379",
                        "redis:7-alpine", "redis-server", "--requirepass", pw,
                    ],
                    capture_output=True,
                    text=True,
                    check=False,
                )
                if r.returncode != 0:
                    raise RuntimeError(f"Failed starting Redis container {idx}: {r.stderr or r.stdout}")

        # ------------------------------------------------------------------
        # Login & Bootstrap 3 Real Agents (agent-1, agent-2, agent-3)
        # ------------------------------------------------------------------
        st, _, login_resp = http_request("POST", f"{core_url}/api/v1/auth/login", {"identifier": args.core_identifier, "password": args.core_password})
        assert st in (200, 201), f"Login failed: {st} {login_resp}"
        token = login_resp["data"]["access_token"]

        st, _, dc = http_request("GET", f"{core_url}/api/v1/asset-topology/data-centers/default", headers=auth_headers())
        assert st == 200
        dc_id = dc["data"]["id"]
        st, _, site = http_request("POST", f"{core_url}/api/v1/asset-topology/data-centers/{dc_id}/sites", {"name": f"uat-site-{run_tag}"}, auth_headers())
        assert st == 201
        st, _, room = http_request("POST", f"{core_url}/api/v1/asset-topology/sites/{site['data']['id']}/rooms", {"name": f"uat-room-{run_tag}", "width_mm": 100000, "depth_mm": 20000, "grid_snap_mm": 1000}, auth_headers())
        assert st == 201
        room_id = room["data"]["id"]
        st, _, room_map = http_request("GET", f"{core_url}/api/v1/asset-topology/rooms/{room_id}/map", headers=auth_headers())
        assert st == 200
        layout_rev = str(int(room_map["data"].get("layout_revision", 0)))
        st, _, rack = http_request("POST", f"{core_url}/api/v1/asset-topology/rooms/{room_id}/racks", {"name": f"uat-rack-{run_tag}", "column": 0, "row": 0, "rotation": 0, "u_capacity": 42}, auth_headers({"If-Match": f'"{layout_rev}"'}))
        assert st == 201
        rack_id = rack["data"]["id"]

        node_ids: dict[int, str] = {}
        invitations: dict[int, dict[str, Any]] = {}
        for idx, u_pos in ((1, 1), (2, 3), (3, 5)):
            st, _, node_resp = http_request("POST", f"{core_url}/api/v1/asset-topology/assets", {"name": f"uat-node-{idx}-{run_tag}", "asset_type": "NODE"}, auth_headers())
            assert st == 201
            nid = node_resp["data"]["id"]
            node_ids[idx] = nid
            st, _, _ = http_request("POST", f"{core_url}/api/v1/asset-topology/assets/{nid}/placement", {"rack_id": rack_id, "u_position": u_pos}, auth_headers())
            assert st in (200, 201)
            st, _, inv_resp = http_request("POST", f"{core_url}/api/v1/fleet/invitations", {"node_id": nid}, auth_headers({"Idempotency-Key": str(uuid.uuid4())}))
            assert st == 201
            invitations[idx] = inv_resp["data"]

        fleet_ca_file = ca_dir / "fleet.crt"
        ingress_ca_file = ca_dir / "ingress.crt"
        for fname, dest in (("fleet.crt", fleet_ca_file), ("ingress.crt", ingress_ca_file)):
            st, _, pem = http_request("GET", f"{core_url}/api/v1/fleet/bootstrap/ca/{fname}", raw_bytes_response=True)
            assert st == 200 and "BEGIN CERTIFICATE" in pem
            dest.write_text(pem, encoding="utf-8")

        used_ports: set[int] = set()
        health_ports: dict[int, int] = {}
        status_ports: dict[int, int] = {}
        for idx in (1, 2, 3):
            hp = free_tcp_port(13133 + idx, exclude=used_ports)
            used_ports.add(hp)
            sp = free_tcp_port(19180 + idx, exclude=used_ports)
            used_ports.add(sp)
            health_ports[idx] = hp
            status_ports[idx] = sp

        agent_state_dirs = {1: tmp_dir / "agent-1", 2: tmp_dir / "agent-2", 3: tmp_dir / "agent-3"}
        agent_log_files = {i: artifacts_dir / f"agent_{i}.log" for i in (1, 2, 3)}

        # ==================================================================
        # UAT-11: agentctl env set/list (before starting agents)
        # ==================================================================
        for idx in (1, 2, 3):
            adir = agent_state_dirs[idx]
            (adir / "credentials" / "opamp-supervisor-state").mkdir(parents=True, exist_ok=True)
            state_db = adir / "state.db"
            tags = {"e2e_slot": f"agent-{idx}"}
            if idx == 2:
                tags["stack"] = "redis"
            (adir / "state.json").write_text(
                json.dumps(
                    {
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
                            "stateDirectory": str(adir / "credentials" / "opamp-supervisor-state"),
                            "enabled": True,
                            "environment": "uat-stack-builder",
                            "hostTags": tags,
                        },
                    },
                    indent=2,
                ),
                encoding="utf-8",
            )

            enr_env = os.environ.copy()
            enr_env["AR_IMMS_FLEET_INVITATION_TOKEN"] = invitations[idx]["invitation_token"]
            enr = subprocess.run(
                [str(agentctl_bin), "enroll", "--fleet-origin", fleet_http_url, "--fleet-ca-file", str(fleet_ca_file), "--state-path", str(state_db), "--provision-supervisor"],
                env=enr_env,
                capture_output=True,
                text=True,
                check=False,
            )
            assert enr.returncode == 0, f"agent-{idx} enroll failed: {enr.stderr or enr.stdout}"

        # Set distinct Redis endpoints & passwords on agent-1 and agent-2; omit REDIS_PASSWORD on agent-3
        r_ep1 = run_agentctl_env(agentctl_bin, agent_state_dirs[1] / "state.db", ["set", "REDIS_ENDPOINT"], f"127.0.0.1:{args.redis_port_1}\n")
        r_pw1 = run_agentctl_env(agentctl_bin, agent_state_dirs[1] / "state.db", ["set", "REDIS_PASSWORD"], f"{redis_pw_1}\n")
        r_ep2 = run_agentctl_env(agentctl_bin, agent_state_dirs[2] / "state.db", ["set", "REDIS_ENDPOINT"], f"127.0.0.1:{args.redis_port_2}\n")
        r_pw2 = run_agentctl_env(agentctl_bin, agent_state_dirs[2] / "state.db", ["set", "REDIS_PASSWORD"], f"{redis_pw_2}\n")
        r_ep3 = run_agentctl_env(agentctl_bin, agent_state_dirs[3] / "state.db", ["set", "REDIS_ENDPOINT"], f"127.0.0.1:{args.redis_port_1}\n")
        assert all(x.returncode == 0 for x in (r_ep1, r_pw1, r_ep2, r_pw2, r_ep3)), "agentctl env set failed"
        assert redis_pw_1 not in r_pw1.stdout and redis_pw_1 not in r_pw1.stderr, "agentctl env set leaked password"

        r_list = run_agentctl_env(agentctl_bin, agent_state_dirs[1] / "state.db", ["list"])
        assert r_list.returncode == 0 and r_list.stdout.strip().splitlines() == ["REDIS_ENDPOINT", "REDIS_PASSWORD"]
        assert redis_pw_1 not in r_list.stdout, "agentctl env list leaked secret"
        rec.record_uat("UAT-11", True, "agentctl env set/list wrote protected collector.env without printing secret values")

        # Start all 3 agents
        for idx in (1, 2, 3):
            log_handle = agent_log_files[idx].open("w", encoding="utf-8")
            proc = subprocess.Popen(
                [str(agentctl_bin), "run", "--state-path", str(agent_state_dirs[idx] / "state.db"), "--status-address", f"127.0.0.1:{status_ports[idx]}"],
                stdout=log_handle,
                stderr=subprocess.STDOUT,
                text=True,
            )
            procs.append((f"agent-{idx}", proc, log_handle))

        def wait_all_live() -> tuple[bool, Any]:
            for name, p, _ in procs:
                if p.poll() is not None:
                    raise RuntimeError(f"{name} exited prematurely with code {p.returncode}")
            s, _, b = http_request("GET", f"{core_url}/api/v1/fleet/agents?limit=50", headers=auth_headers())
            if s != 200 or not isinstance(b, dict):
                return False, b
            by_node: dict[str, dict[str, Any]] = {}
            for a in b.get("data", []):
                nid = (a.get("node") or {}).get("id")
                assoc = a.get("asset_association") or {}
                if nid in node_ids.values() and a.get("trust_status") == "ACTIVE" and assoc.get("association_status") == "ACTIVE":
                    by_node[nid] = a
            if len(by_node) < 3:
                return False, list(by_node.keys())
            for nid, a in by_node.items():
                rs, _, rt = http_request("GET", f"{core_url}/api/v1/fleet/agents/{a['agent_id']}/runtime", headers=auth_headers())
                if rs != 200 or not (rt or {}).get("data", {}).get("live"):
                    return False, nid
            return True, by_node

        live_by_node = poll_until("3 live foreground agents", 45.0, 1.0, wait_all_live)
        agent_ids = {i: live_by_node[node_ids[i]]["agent_id"] for i in (1, 2, 3)}
        assoc_ids = {i: live_by_node[node_ids[i]]["asset_association"]["asset_association_id"] for i in (1, 2, 3)}

        # ==================================================================
        # Phase 1: Control Plane Stack Builder APIs (UAT-01..UAT-10)
        # ==================================================================
        # UAT-01: Stack templates metadata
        st, _, tpl_resp = http_request("GET", f"{core_url}/api/v1/fleet/templates?limit=100", headers=auth_headers())
        rec.record_http("uat_01_list_templates", "GET", f"{core_url}/api/v1/fleet/templates?limit=100", st, resp_body={"count": len((tpl_resp or {}).get("data", []))})
        assert st == 200
        tpls = tpl_resp["data"]
        stacks = {t.get("stack") for t in tpls if t.get("stack")}
        assert stacks == {"redis", "postgresql", "docker", "host", "application"}, f"Unexpected stacks: {stacks}"
        redis_signals = {t.get("signal") for t in tpls if t.get("stack") == "redis"}
        assert redis_signals == {"metrics", "logs"}, f"Unexpected redis signals: {redis_signals}"
        rec.record_uat("UAT-01", True, f"5 stacks present ({sorted(stacks)}); redis signals={sorted(redis_signals)} (traces disabled)")

        # UAT-02: Instantiate bundle Redis Metrics + Logs
        log_glob_override = str(logs_dir / "*.log").replace("\\", "/") if os.name == "nt" else "/tmp/arimms-uat-logs/*.log"
        bundle_req = {
            "items": [
                {"template_id": "redis-metrics-otlp", "params": {"redis_endpoint": "${env:REDIS_ENDPOINT}", "collection_interval": "5s"}},
                {"template_id": "redis-logs-otlp", "params": {"log_glob": log_glob_override}},
            ]
        }
        st, _, bundle_resp = http_request("POST", f"{core_url}/api/v1/fleet/templates/instantiate-bundle", bundle_req, auth_headers())
        rec.record_http("uat_02_instantiate_bundle", "POST", f"{core_url}/api/v1/fleet/templates/instantiate-bundle", st, bundle_req, bundle_resp)
        assert st == 200, f"instantiate-bundle failed: {st} {bundle_resp}"
        bdata = bundle_resp["data"]
        draft = bdata["draft_json"]
        assert len(draft.get("exporters", [])) == 1 and len(draft.get("pipelines", [])) == 2
        p_names = {f"{p['signal']}/{p['name']}" for p in draft["pipelines"]}
        assert p_names == {"metrics/redis-metrics-otlp", "logs/redis-logs-otlp"}, f"Unexpected pipelines: {p_names}"
        assert bdata["referenced_env_vars"] == ["REDIS_ENDPOINT", "REDIS_PASSWORD"], f"Unexpected env vars: {bdata['referenced_env_vars']}"
        rec.record_uat("UAT-02", True, f"Merged bundle pipelines={sorted(p_names)}, referenced_env_vars={bdata['referenced_env_vars']}")

        # UAT-03: Plaintext secret rejected by SecretGuard (409 SECRET_LITERAL_REJECTED) without echoing secret
        bad_draft = copy.deepcopy(draft)
        for rcv in bad_draft["receivers"]:
            if rcv["type"] == "redis":
                rcv["config"]["password"] = canary_secret
        st, _, bad_comp = http_request("POST", f"{core_url}/api/v1/fleet/composer/compile", {"composer_json": bad_draft, "dry_run": True}, auth_headers())
        rec.record_http("uat_03_plaintext_secret", "POST", f"{core_url}/api/v1/fleet/composer/compile", st, {"dry_run": True}, bad_comp)
        assert st == 409 and bad_comp.get("code") == "SECRET_LITERAL_REJECTED" and canary_secret not in json.dumps(bad_comp), f"Expected 409 without secret leak, got {st} {bad_comp}"
        rec.record_uat("UAT-03", True, f"Plaintext rejected with HTTP 409 {bad_comp.get('code')} without echoing secret")

        # UAT-04: Valid ${env:REDIS_PASSWORD} dry_run=true -> 200 valid=true
        st, _, ok_dry = http_request("POST", f"{core_url}/api/v1/fleet/composer/compile", {"composer_json": draft, "dry_run": True}, auth_headers())
        rec.record_http("uat_04_compile_dry", "POST", f"{core_url}/api/v1/fleet/composer/compile", st, {"dry_run": True}, ok_dry)
        assert st == 200 and ok_dry["data"]["valid"] is True and ok_dry["data"]["diagnostics"] == [], f"Dry-run failed: {st} {ok_dry}"
        assert ok_dry["data"]["referenced_env_vars"] == ["REDIS_ENDPOINT", "REDIS_PASSWORD"], f"Unexpected env vars: {ok_dry['data']}"
        rec.record_uat("UAT-04", True, "Dry-run compile passed with ${env:REDIS_PASSWORD} & ${env:REDIS_ENDPOINT}")

        # UAT-05: Literal default ${env:REDIS_PASSWORD:-abc} rejected (409)
        def_draft = copy.deepcopy(draft)
        for rcv in def_draft["receivers"]:
            if rcv["type"] == "redis":
                rcv["config"]["password"] = "${env:REDIS_PASSWORD:-abc}"
        st, _, def_comp = http_request("POST", f"{core_url}/api/v1/fleet/composer/compile", {"composer_json": def_draft, "dry_run": True}, auth_headers())
        assert st == 409 and def_comp.get("code") == "SECRET_LITERAL_REJECTED", f"Expected 409 on default literal, got {st} {def_comp}"
        rec.record_uat("UAT-05", True, "Rejected ${env:REDIS_PASSWORD:-abc} literal default with HTTP 409")

        # UAT-06: Pipeline missing exporter -> 400
        broken_draft = copy.deepcopy(draft)
        broken_draft["pipelines"][0]["exporters"] = []
        st, _, broken_comp = http_request("POST", f"{core_url}/api/v1/fleet/composer/compile", {"composer_json": broken_draft, "dry_run": True}, auth_headers())
        assert st == 400, f"Expected 400 for pipeline without exporter, got {st} {broken_comp}"
        rec.record_uat("UAT-06", True, "Rejected pipeline missing exporter with HTTP 400")

        # UAT-07: OS platform metadata on catalog & templates vs runtime OS
        st, _, cat_resp = http_request("GET", f"{core_url}/api/v1/fleet/catalog/components?kind=receiver", headers=auth_headers())
        assert st == 200, f"Catalog list failed: {st} {cat_resp}"
        cat_by_type = {c["type"]: c for c in cat_resp["data"]["items"]}
        assert cat_by_type["journald"]["platforms"] == ["linux"] and cat_by_type["windows_event_log"]["platforms"] == ["windows"], f"Unexpected platforms: journald={cat_by_type.get('journald')} win={cat_by_type.get('windows_event_log')}"
        st, _, rt1 = http_request("GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[1]}/runtime", headers=auth_headers())
        assert st == 200 and rt1["data"].get("os") in ("windows", "linux"), f"Runtime OS check failed: {st} {rt1}"
        rec.record_uat("UAT-07", True, f"Catalog OS metadata verified (journald=linux, windows_event_log=windows) vs live agent os={rt1['data'].get('os')}")

        # UAT-08 & UAT-09: Compatibility-check pass & fail
        st, _, compat_ok = http_request("POST", f"{core_url}/api/v1/fleet/agents/{agent_ids[1]}/compatibility-check", {"required_components": bdata["required_components"]}, auth_headers())
        assert st == 200 and compat_ok["data"]["compatible"] is True and compat_ok["data"]["reason"] == "COMPATIBLE", f"Compat pass failed: {st} {compat_ok}"
        rec.record_uat("UAT-08", True, f"Compatibility check passed: {compat_ok['data']}")

        st, _, compat_fail = http_request("POST", f"{core_url}/api/v1/fleet/agents/{agent_ids[1]}/compatibility-check", {"required_components": [{"kind": "receiver", "type": "nonexistent_uat_receiver"}]}, auth_headers())
        assert st == 200 and compat_fail["data"]["compatible"] is False and compat_fail["data"]["reason"] == "MISSING_COMPONENTS", f"Compat fail check failed: {st} {compat_fail}"
        rec.record_uat("UAT-09", True, f"Compatibility check caught missing component: {compat_fail['data']}")

        # UAT-10: Persist composer revision (dry_run=false) & deduplicate on repeat
        st, _, saved1 = http_request("POST", f"{core_url}/api/v1/fleet/composer/compile", {"composer_json": draft, "dry_run": False, "description": f"uat-10-{run_tag}"}, auth_headers())
        assert st == 201 and saved1["data"]["source"] == "COMPOSER" and saved1["data"]["deduplicated"] is False, f"Persist failed: {st} {saved1}"
        assert saved1["data"]["referenced_env_vars"] == ["REDIS_ENDPOINT", "REDIS_PASSWORD"], f"Unexpected saved env vars: {saved1}"
        st, _, saved2 = http_request("POST", f"{core_url}/api/v1/fleet/composer/compile", {"composer_json": draft, "dry_run": False, "description": f"uat-10-dup-{run_tag}"}, auth_headers())
        assert st == 201 and saved2["data"]["deduplicated"] is True and saved2["data"]["revision_id"] == saved1["data"]["revision_id"], f"Dedup failed: {st} {saved2}"
        st, _, got_rev = http_request("GET", f"{core_url}/api/v1/fleet/revisions/{saved1['data']['revision_id']}", headers=auth_headers())
        assert st == 200 and got_rev["data"]["referenced_env_vars"] == ["REDIS_ENDPOINT", "REDIS_PASSWORD"], f"Get revision failed: {st} {got_rev}"
        rec.record_uat("UAT-10", True, f"Composer revision created ({saved1['data']['revision_id']}) and SHA-256 deduplicated on repeat")

        # ==================================================================
        # UAT-13: Strict ACL/permission rejection on tampered collector.env
        # ==================================================================
        bad_perm_dir = tmp_dir / "bad-perm-agent"
        bad_perm_db = bad_perm_dir / "state.db"
        (bad_perm_dir / "credentials").mkdir(parents=True, exist_ok=True)
        bad_secret = "tampered-secret-never-leak"
        r_bad = run_agentctl_env(agentctl_bin, bad_perm_db, ["set", "REDIS_PASSWORD"], f"{bad_secret}\n")
        assert r_bad.returncode == 0
        bad_env_file = bad_perm_dir / "credentials" / "collector.env"
        if os.name == "nt":
            subprocess.run(["icacls", str(bad_env_file), "/grant", "*S-1-5-32-545:(R)"], capture_output=True, check=True)
        else:
            os.chmod(bad_env_file, 0o644)
        r_list_bad = run_agentctl_env(agentctl_bin, bad_perm_db, ["list"])
        assert r_list_bad.returncode != 0 and "collector.env" in r_list_bad.stderr and bad_secret not in (r_list_bad.stdout + r_list_bad.stderr)
        rec.record_uat("UAT-13", True, "Unsafe permissions on collector.env rejected fail-closed without leaking secret")

        # ==================================================================
        # UAT-12: Reserved var ignored in collector.env + 5s auto-reload
        # ==================================================================
        env1_path = agent_state_dirs[1] / "credentials" / "collector.env"
        current1 = env1_path.read_text(encoding="utf-8")
        env1_path.write_text(current1 + "OTEL_GATEWAY_ENDPOINT=evil.invalid:4318\n", encoding="utf-8")
        if os.name != "nt":
            os.chmod(env1_path, 0o600)

        def wait_reserved_warning() -> tuple[bool, str]:
            txt = agent_log_files[1].read_text(encoding="utf-8", errors="replace")
            return ("reserved variable ignored: OTEL_GATEWAY_ENDPOINT" in txt), f"log_len={len(txt)}"

        poll_until("agent-1 auto-reload reserved variable warning", 20.0, 1.0, wait_reserved_warning)
        rec.record_uat("UAT-12", True, "5s watcher reloaded collector.env and ignored reserved OTEL_GATEWAY_ENDPOINT")

        # ==================================================================
        # UAT-14: Shared Revision rollout to agent-1 & agent-2 -> Prometheus redis_*
        # ==================================================================
        shared_yaml = inject_telemetry_level_none(ok_dry["data"]["raw_yaml"])
        st, _, shared_rev = http_request("POST", f"{core_url}/api/v1/fleet/revisions", {"raw_yaml": shared_yaml, "description": f"shared-redis-uat-{run_tag}"}, auth_headers())
        assert st == 201, f"Create shared revision failed: {st} {shared_rev}"
        shared_rev_id = shared_rev["data"]["revision_id"]

        st, _, dep_resp = http_request(
            "POST",
            f"{core_url}/api/v1/fleet/deployments",
            {"revision_id": shared_rev_id, "target_agent_ids": [agent_ids[1], agent_ids[2]], "force_override": True},
            auth_headers({"Idempotency-Key": str(uuid.uuid4())}),
        )
        assert st == 202, f"Create deployment failed: {st} {dep_resp}"
        dep_id = dep_resp["data"]["deployment_id"]

        def wait_dep_converged() -> tuple[bool, Any]:
            s, _, b = http_request("GET", f"{core_url}/api/v1/fleet/deployments/{dep_id}", headers=auth_headers())
            if s != 200:
                return False, b
            targets = b["data"].get("targets", [])
            ok = len(targets) == 2 and all(t.get("state") == "DISPATCHED" and t.get("assignment_state") == "CONVERGED" for t in targets)
            return ok, targets

        poll_until("deployment CONVERGED on agent-1 and agent-2", 45.0, 1.0, wait_dep_converged)

        def wait_prom_redis() -> tuple[bool, Any]:
            found: dict[int, int] = {}
            for idx in (1, 2):
                qs = urllib.parse.urlencode({"query": f'{{__name__=~"redis_.*",node_id="{node_ids[idx]}"}}'})
                url = f"{grafana_url}/api/datasources/proxy/uid/prometheus/api/v1/query?{qs}"
                import base64
                g_auth = base64.b64encode(f"{args.grafana_user}:{args.grafana_password}".encode("utf-8")).decode("ascii")
                s, _, body = http_request("GET", url, headers={"Authorization": f"Basic {g_auth}"})
                if s != 200 or not isinstance(body, dict) or body.get("status") != "success":
                    return False, body
                res = body.get("data", {}).get("result", [])
                if not res:
                    return False, f"no redis_* metrics yet for node-{idx}"
                found[idx] = len(res)
            return True, found

        prom_counts = poll_until("Prometheus redis_* metrics for both agents", 45.0, 3.0, wait_prom_redis)
        rec.record_uat("UAT-14", True, f"Shared revision converged on 2 hosts with distinct Redis passwords; Prometheus series counts={prom_counts}")

        # ==================================================================
        # UAT-15: Rollout shared Revision to agent-3 (missing REDIS_PASSWORD)
        # ==================================================================
        st, _, _ = http_request("PUT", f"{core_url}/api/v1/fleet/agents/{agent_ids[3]}/assignment", {"revision_id": shared_rev_id}, auth_headers({"Idempotency-Key": str(uuid.uuid4())}))
        assert st == 202

        def wait_agent3_auth_err() -> tuple[bool, str]:
            sup3_log = agent_state_dirs[3] / "credentials" / "opamp-supervisor-state" / "agent.log"
            txt = sup3_log.read_text(encoding="utf-8", errors="replace") if sup3_log.is_file() else ""
            has_err = any(marker in txt for marker in ("NOAUTH", "WRONGPASS", "invalid password", "ERR AUTH"))
            return has_err, f"agent3_log_len={len(txt)}"

        poll_until("agent-3 Redis auth error due to missing REDIS_PASSWORD", 30.0, 1.0, wait_agent3_auth_err)
        rec.record_uat("UAT-15", True, "agent-3 missing REDIS_PASSWORD logged Redis NOAUTH/WRONGPASS auth error as expected")

        # ==================================================================
        # UAT-16: Policy by tag (stack=redis) converges agent-2
        # ==================================================================
        # Ensure manual lock is released if set during bulk deployment, then assign via Policy to a fresh revision
        http_request("DELETE", f"{core_url}/api/v1/fleet/agents/{agent_ids[2]}/assignment/manual-lock", headers=auth_headers())
        pol_yaml = shared_yaml.replace("collection_interval: 5s", "collection_interval: 6s")
        st, _, pol_rev = http_request("POST", f"{core_url}/api/v1/fleet/revisions", {"raw_yaml": pol_yaml, "description": f"policy-redis-uat-{run_tag}"}, auth_headers())
        assert st == 201
        pol_rev_id = pol_rev["data"]["revision_id"]

        st, _, pol_resp = http_request(
            "POST",
            f"{core_url}/api/v1/fleet/policies",
            {"name": f"uat-redis-policy-{run_tag}", "selector": {"stack": "redis"}, "desired_revision_id": pol_rev_id, "enabled": True},
            auth_headers({"Idempotency-Key": str(uuid.uuid4())}),
        )
        assert st == 201, f"Create policy failed: {st} {pol_resp}"
        created_policies.append(pol_resp["data"]["policy_id"])

        def wait_policy_converged() -> tuple[bool, Any]:
            s, _, b = http_request("GET", f"{core_url}/api/v1/fleet/agents/{agent_ids[2]}/assignment", headers=auth_headers())
            if s != 200:
                return False, b
            d = b["data"]
            return (d.get("managed_by") == "POLICY" and d.get("desired_revision_id") == pol_rev_id and d.get("state") == "CONVERGED"), d

        poll_until("agent-2 POLICY convergence", 30.0, 1.0, wait_policy_converged)
        rec.record_uat("UAT-16", True, f"Policy selector stack=redis converged agent-2 to {pol_rev_id}")

        report = {"status": "PASS", "run_tag": run_tag, "uats": rec.uats, "http_exchanges": rec.http_exchanges}
        (artifacts_dir / "uat_report.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
        print(f"\n=== ALL {len(rec.uats)} UAT CHECKS PASSED (report: {artifacts_dir / 'uat_report.json'}) ===")
        return 0

    except Exception as exc:  # noqa: BLE001
        rec.record_uat("UAT-ABORTED", False, str(exc))
        report = {"status": "FAIL", "run_tag": run_tag, "error": redact(str(exc), rec.secret_values), "uats": rec.uats, "http_exchanges": rec.http_exchanges}
        (artifacts_dir / "uat_report.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
        print(f"\n[FAIL] {redact(str(exc), rec.secret_values)}", file=sys.stderr)
        return 1

    finally:
        for _, proc, handle in procs:
            kill_process_tree(proc.pid)
            try:
                if not handle.closed:
                    handle.close()
            except Exception:
                pass
        if token:
            for pid in created_policies:
                http_request("DELETE", f"{core_url}/api/v1/fleet/policies/{pid}", headers=auth_headers())
            for aid in assoc_ids.values():
                http_request("POST", f"{core_url}/api/v1/fleet/asset-associations/{aid}/unlink", headers=auth_headers())
        if not args.skip_docker_redis:
            for cname in redis_containers:
                subprocess.run(["docker", "rm", "-f", cname], capture_output=True, check=False)
        shutil.rmtree(tmp_dir, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())

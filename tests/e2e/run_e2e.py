#!/usr/bin/env python3
"""Cross-platform (Windows + Linux) E2E Test Runner for AR-IMMS Fleet."""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time
from typing import Any
import urllib.parse

from e2e_lib import (
    AssertionResult,
    CaseRecorder,
    HttpClient,
    HttpExchange,
    auth_headers,
    build_ssl_context,
    core_login,
    extract_next_cursor,
    save_state,
    terminate_pid,
    unwrap_data,
    utc_now_iso,
)

REPO_ROOT = Path(__file__).resolve().parents[2]
LOGS_ROOT = Path(__file__).resolve().parent / "logs"


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Run AR-IMMS Fleet End-to-End validation suite.")
    parser.add_argument("--core-url", default=os.environ.get("E2E_CORE_URL", "http://127.0.0.1:38080"))
    parser.add_argument("--core-token", default=os.environ.get("E2E_CORE_TOKEN") or os.environ.get("FLEET_SIM_CORE_TOKEN", ""))
    parser.add_argument("--core-email", default=os.environ.get("E2E_CORE_EMAIL", ""))
    parser.add_argument("--core-password", default=os.environ.get("E2E_CORE_PASSWORD", ""))
    parser.add_argument("--fleet-http-url", default=os.environ.get("E2E_FLEET_HTTP_URL", "https://127.0.0.1:38081"))
    parser.add_argument("--opamp-url-override", default=os.environ.get("E2E_OPAMP_URL_OVERRIDE", ""))
    parser.add_argument("--otlp-endpoint", default=os.environ.get("E2E_OTLP_ENDPOINT", "https://127.0.0.1:34319/v1/metrics"))
    parser.add_argument("--prometheus-url", default=os.environ.get("E2E_PROMETHEUS_URL", ""))
    parser.add_argument("--fleet-ca-file", default=os.environ.get("E2E_FLEET_CA_FILE", ""))
    parser.add_argument("--insecure-tls", action="store_true", default=os.environ.get("E2E_INSECURE_TLS", "").lower() == "true")
    parser.add_argument("--count", type=int, default=int(os.environ.get("E2E_COUNT", "5")))
    parser.add_argument("--fleet-sim-bin", default=os.environ.get("E2E_FLEET_SIM_BIN", ""))
    parser.add_argument("--run-k6", action="store_true")
    parser.add_argument("--keep-running", action="store_true")
    parser.add_argument("--poll-timeout", type=float, default=45.0)
    return parser.parse_args(argv)


def composer_payload(interval: str, dry_run: bool, description: str) -> dict[str, Any]:
    return {
        "dry_run": dry_run,
        "description": description,
        "composer_json": {
            "schema_version": "v1",
            "receivers": [
                {
                    "type": "host_metrics",
                    "config": {
                        "collection_interval": interval,
                        "scrapers": {"cpu": {}, "memory": {}, "disk": {}},
                    },
                }
            ],
            "processors": [
                {"type": "memory_limiter", "config": {"check_interval": "5s", "limit_mib": 256, "spike_limit_mib": 64}},
                {"type": "batch", "config": {"send_batch_size": 512, "timeout": "5s"}},
            ],
            "exporters": [
                {
                    "type": "otlp_http",
                    "config": {
                        "endpoint": "${env:OTLP_HTTP_ENDPOINT}",
                        "headers": {"Authorization": "Bearer ${env:OTLP_TOKEN}"},
                    },
                }
            ],
            "pipelines": [
                {
                    "signal": "metrics",
                    "receivers": ["host_metrics"],
                    "processors": ["memory_limiter", "batch"],
                    "exporters": ["otlp_http"],
                }
            ],
        },
    }


def list_active_agents(client: HttpClient, core_url: str, token: str) -> tuple[list[dict[str, Any]], list[HttpExchange]]:
    items: list[dict[str, Any]] = []
    exchanges: list[HttpExchange] = []
    cursor: str | None = None
    for _ in range(20):
        qs = f"limit=50&trust_status=ACTIVE" + (f"&cursor={urllib.parse.quote(cursor)}" if cursor else "")
        ex = client.request_json("GET", f"{core_url}/api/v1/fleet/agents?{qs}", headers=auth_headers(token))
        exchanges.append(ex)
        if ex.status_code != 200 or not isinstance(ex.response_body, dict):
            break
        page_items = ex.response_body.get("data")
        if isinstance(page_items, list):
            for it in page_items:
                if isinstance(it, dict):
                    items.append(it)
        cursor = extract_next_cursor(ex.response_body)
        if not cursor:
            break
    return items, exchanges


def poll_until(timeout_sec: float, interval_sec: float, fn: Any) -> Any:
    deadline = time.time() + timeout_sec
    last_val = None
    while time.time() <= deadline:
        done, val = fn()
        last_val = val
        if done:
            return val
        time.sleep(interval_sec)
    return last_val


def build_or_locate_fleet_sim(args: argparse.Namespace, run_dir: Path) -> Path:
    if args.fleet_sim_bin:
        p = Path(args.fleet_sim_bin).resolve()
        if not p.is_file():
            raise RuntimeError(f"fleet-sim binary not found at {p}")
        return p
    ext = ".exe" if os.name == "nt" else ""
    out_bin = run_dir / f"fleet-sim{ext}"
    proc = subprocess.run(
        ["go", "build", "-o", str(out_bin), "./cmd/fleet-sim"],
        cwd=str(REPO_ROOT),
        capture_output=True,
        text=True,
        check=False,
    )
    if proc.returncode != 0:
        raise RuntimeError(f"failed to build fleet-sim: {proc.stderr or proc.stdout}")
    return out_bin


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    if args.count < 2:
        print("ERROR: --count must be >= 2 to cover manual-lock skip and unlink cases.", file=sys.stderr)
        return 2

    run_id = datetime.now(timezone.utc).strftime("%Y%m%d_%H%M%S")
    run_dir = LOGS_ROOT / run_id
    run_dir.mkdir(parents=True, exist_ok=True)
    recorder = CaseRecorder(run_dir)

    ssl_ctx = build_ssl_context(args.fleet_ca_file, args.insecure_tls)
    client = HttpClient(ssl_context=ssl_ctx, timeout_sec=25.0)
    core_url = args.core_url.rstrip("/")
    fleet_http_url = args.fleet_http_url.rstrip("/")

    token = args.core_token.strip()
    if not token and args.core_email and args.core_password:
        token = core_login(client, core_url, args.core_email, args.core_password)
    if not token:
        print("ERROR: provide --core-token or --core-email + --core-password", file=sys.stderr)
        return 2

    state: dict[str, Any] = {
        "run_id": run_id,
        "created_at": utc_now_iso(),
        "core_url": core_url,
        "fleet_http_url": fleet_http_url,
        "fleet_sim_pid": None,
        "sim_rack_id": None,
        "node_ids": [],
        "agent_ids": [],
        "association_ids": [],
        "revision_ids": [],
        "policy_ids": [],
        "deployment_ids": [],
    }
    save_state(run_dir, LOGS_ROOT, state)

    fleet_sim_proc: subprocess.Popen[str] | None = None
    fleet_sim_log_handle = None
    pre_existing_agents: set[str] = set()
    rev1_id = ""
    rev2_id = ""
    sim_agents: list[dict[str, Any]] = []
    sim_agent_envs: dict[str, str] = {}

    try:
        # 01. Pre-flight
        t0 = time.perf_counter()
        ex_fleet = client.request_json("GET", f"{fleet_http_url}/health/ready")
        existing, ex_core_list = list_active_agents(client, core_url, token)
        for item in existing:
            if item.get("agent_id"):
                pre_existing_agents.add(str(item["agent_id"]))
        ex01 = [ex_fleet, *ex_core_list]
        a01 = [
            AssertionResult("fleet /health/ready == 200", ex_fleet.status_code == 200, f"status={ex_fleet.status_code}"),
            AssertionResult("core /api/v1/fleet/agents == 200", bool(ex_core_list and ex_core_list[0].status_code == 200), f"existing={len(pre_existing_agents)}"),
        ]
        recorder.record("01_preflight", "Pre-flight Core & Fleet Readiness", ex01, a01, t0, note=f"existing_agents={len(pre_existing_agents)}")
        if any(not a.passed for a in a01):
            raise RuntimeError("Pre-flight failed; aborting E2E suite.")

        # 02. Catalog, Templates & Instantiate
        t0 = time.perf_counter()
        ex_cat = client.request_json("GET", f"{core_url}/api/v1/fleet/catalog/components", headers=auth_headers(token))
        ex_tpl = client.request_json("GET", f"{core_url}/api/v1/fleet/templates", headers=auth_headers(token))
        cat_raw = unwrap_data(ex_cat.response_body)
        cat_data = cat_raw.get("items", []) if isinstance(cat_raw, dict) else (cat_raw or [])
        tpl_data = unwrap_data(ex_tpl.response_body) or []
        tpl_id = "host-metrics-otlp"
        if isinstance(tpl_data, list) and tpl_data and isinstance(tpl_data[0], dict) and tpl_data[0].get("template_id"):
            tpl_id = str(tpl_data[0]["template_id"])
            for item in tpl_data:
                if isinstance(item, dict) and item.get("template_id") == "host-metrics-otlp":
                    tpl_id = "host-metrics-otlp"
                    break
        ex_inst = client.request_json(
            "POST",
            f"{core_url}/api/v1/fleet/templates/{urllib.parse.quote(tpl_id)}/instantiate",
            headers=auth_headers(token),
            body={"params": {"collection_interval": "15s"}},
        )
        inst_data = unwrap_data(ex_inst.response_body)
        a02 = [
            AssertionResult("catalog non-empty", ex_cat.status_code == 200 and isinstance(cat_data, list) and len(cat_data) > 0),
            AssertionResult("templates non-empty", ex_tpl.status_code == 200 and isinstance(tpl_data, list) and len(tpl_data) > 0),
            AssertionResult(
                "instantiate returns raw_yaml_preview",
                ex_inst.status_code == 200 and isinstance(inst_data, dict) and bool(inst_data.get("raw_yaml_preview")),
                f"template_id={tpl_id}",
            ),
        ]
        recorder.record("02_catalog_templates", "Catalog, Templates & Instantiate", [ex_cat, ex_tpl, ex_inst], a02, t0, note=f"template={tpl_id}")

        # 03. Composer Compile (dry_run + persist rev1/rev2)
        t0 = time.perf_counter()
        ex_dry = client.request_json("POST", f"{core_url}/api/v1/fleet/composer/compile", headers=auth_headers(token), body=composer_payload("10s", True, f"e2e-dry-{run_id}"))
        ex_c1 = client.request_json("POST", f"{core_url}/api/v1/fleet/composer/compile", headers=auth_headers(token), body=composer_payload("10s", False, f"e2e-rev1-{run_id}"))
        ex_c2 = client.request_json("POST", f"{core_url}/api/v1/fleet/composer/compile", headers=auth_headers(token), body=composer_payload("20s", False, f"e2e-rev2-{run_id}"))
        d_dry = unwrap_data(ex_dry.response_body)
        d_c1 = unwrap_data(ex_c1.response_body)
        d_c2 = unwrap_data(ex_c2.response_body)
        rev1_id = str(d_c1.get("revision_id", "")) if isinstance(d_c1, dict) else ""
        rev2_id = str(d_c2.get("revision_id", "")) if isinstance(d_c2, dict) else ""
        for rid in (rev1_id, rev2_id):
            if rid and rid not in state["revision_ids"]:
                state["revision_ids"].append(rid)
        save_state(run_dir, LOGS_ROOT, state)
        a03 = [
            AssertionResult("composer dry_run == 200", ex_dry.status_code == 200 and isinstance(d_dry, dict) and bool(d_dry.get("raw_yaml"))),
            AssertionResult("composer persist rev1 (201)", ex_c1.status_code == 201 and bool(rev1_id), f"rev1={rev1_id}"),
            AssertionResult("composer persist rev2 (201)", ex_c2.status_code == 201 and bool(rev2_id) and rev2_id != rev1_id, f"rev2={rev2_id}"),
        ]
        recorder.record("03_composer_compile", "Composer Compile & Revision Persist", [ex_dry, ex_c1, ex_c2], a03, t0, note=f"rev1={rev1_id}, rev2={rev2_id}")

        # 04. Hot Case: SecretGuard rejects hardcoded secret
        t0 = time.perf_counter()
        bad_yaml = (
            "receivers:\n  nop:\nexporters:\n  otlp_http:\n    endpoint: https://otlp.example:4318\n"
            "    headers:\n      Authorization: Bearer plaintext-secret-token-should-fail\n"
            "service:\n  pipelines:\n    metrics:\n      receivers: [nop]\n      exporters: [otlp_http]\n"
        )
        ex_sec = client.request_json("POST", f"{core_url}/api/v1/fleet/revisions/validate", headers=auth_headers(token), body={"raw_yaml": bad_yaml})
        sec_data = unwrap_data(ex_sec.response_body)
        rejected = ex_sec.status_code in (400, 409, 422) or (isinstance(sec_data, dict) and sec_data.get("valid") is False)
        a04 = [AssertionResult("SecretGuard blocks hardcoded Bearer token", rejected, f"status={ex_sec.status_code}")]
        recorder.record("04_secretguard_reject", "Hot Case: SecretGuard Rejects Plaintext Secret", [ex_sec], a04, t0, note=f"status={ex_sec.status_code}")

        # 05. Hot Case: SHA-256 Deduplication
        t0 = time.perf_counter()
        nop_yaml = "receivers:\n  nop:\nexporters:\n  nop:\nservice:\n  pipelines:\n    metrics:\n      receivers: [nop]\n      exporters: [nop]\n"
        ex_r1 = client.request_json("POST", f"{core_url}/api/v1/fleet/revisions", headers=auth_headers(token), body={"raw_yaml": nop_yaml, "description": f"dedup-1-{run_id}"})
        ex_r2 = client.request_json("POST", f"{core_url}/api/v1/fleet/revisions", headers=auth_headers(token), body={"raw_yaml": nop_yaml, "description": f"dedup-2-{run_id}"})
        r1_d = unwrap_data(ex_r1.response_body)
        r2_d = unwrap_data(ex_r2.response_body)
        dedup_ok = (
            ex_r1.status_code in (200, 201)
            and ex_r2.status_code in (200, 201)
            and isinstance(r1_d, dict)
            and isinstance(r2_d, dict)
            and r1_d.get("revision_id") == r2_d.get("revision_id")
            and r1_d.get("sha256") == r2_d.get("sha256")
        )
        if isinstance(r1_d, dict) and r1_d.get("revision_id"):
            rid = str(r1_d["revision_id"])
            if rid not in state["revision_ids"]:
                state["revision_ids"].append(rid)
        save_state(run_dir, LOGS_ROOT, state)
        a05 = [AssertionResult("identical YAML deduplicates to same revision_id & sha256", dedup_ok, f"id1={r1_d.get('revision_id') if isinstance(r1_d, dict) else ''}")]
        recorder.record("05_sha256_dedup", "Hot Case: SHA-256 Revision Deduplication", [ex_r1, ex_r2], a05, t0)

        # 06. Launch fleet-sim & verify Enrollment + Runtime + Compatibility
        t0 = time.perf_counter()
        sim_bin = build_or_locate_fleet_sim(args, run_dir)
        sim_cmd = [
            str(sim_bin),
            "--count", str(args.count),
            "--bootstrap-mode", "core",
            "--core-url", core_url,
            "--core-token", token,
            "--fleet-http-url", fleet_http_url,
            "--otlp-endpoint", args.otlp_endpoint,
            "--profile-preset", "linux-only",
            "--apply-delay", "50ms..150ms",
        ]
        if args.opamp_url_override:
            sim_cmd.extend(["--opamp-url-override", args.opamp_url_override])
        if args.fleet_ca_file:
            sim_cmd.extend(["--fleet-ca-file", args.fleet_ca_file])
        if args.insecure_tls:
            sim_cmd.append("--insecure-tls")

        fleet_sim_log_handle = (run_dir / "fleet-sim.log").open("w", encoding="utf-8")
        fleet_sim_proc = subprocess.Popen(
            sim_cmd,
            cwd=str(REPO_ROOT),
            stdout=fleet_sim_log_handle,
            stderr=subprocess.STDOUT,
            text=True,
        )
        state["fleet_sim_pid"] = fleet_sim_proc.pid
        save_state(run_dir, LOGS_ROOT, state)

        ex_enroll: list[HttpExchange] = []

        def check_enrolled() -> tuple[bool, list[dict[str, Any]]]:
            all_active, exs = list_active_agents(client, core_url, token)
            ex_enroll.extend(exs[-1:])
            new_ones = [it for it in all_active if str(it.get("agent_id", "")) not in pre_existing_agents]
            if len(new_ones) < args.count:
                return False, new_ones
            live_ready: list[dict[str, Any]] = []
            for it in new_ones[: args.count]:
                aid = str(it["agent_id"])
                ex_rt = client.request_json("GET", f"{core_url}/api/v1/fleet/agents/{aid}/runtime", headers=auth_headers(token))
                ex_enroll.append(ex_rt)
                rt = unwrap_data(ex_rt.response_body)
                if ex_rt.status_code == 200 and isinstance(rt, dict) and rt.get("live") is True:
                    sim_agent_envs[aid] = str(rt.get("env") or "prod")
                    live_ready.append(it)
            return len(live_ready) >= args.count, live_ready

        sim_agents = poll_until(args.poll_timeout, 1.5, check_enrolled) or []
        for it in sim_agents:
            aid = str(it.get("agent_id", ""))
            if aid and aid not in state["agent_ids"]:
                state["agent_ids"].append(aid)
            node = it.get("node")
            if isinstance(node, dict) and node.get("id"):
                nid = str(node["id"])
                if nid not in state["node_ids"]:
                    state["node_ids"].append(nid)
            assoc = it.get("asset_association")
            if isinstance(assoc, dict) and assoc.get("asset_association_id"):
                asid = str(assoc["asset_association_id"])
                if asid not in state["association_ids"]:
                    state["association_ids"].append(asid)
        save_state(run_dir, LOGS_ROOT, state)

        compat_ok = False
        if sim_agents and rev1_id:
            aid0 = str(sim_agents[0]["agent_id"])
            ex_compat = client.request_json(
                "POST",
                f"{core_url}/api/v1/fleet/agents/{aid0}/compatibility-check",
                headers=auth_headers(token),
                body={"revision_id": rev1_id},
            )
            ex_enroll.append(ex_compat)
            cd = unwrap_data(ex_compat.response_body)
            compat_ok = ex_compat.status_code == 200 and isinstance(cd, dict) and cd.get("compatible") is True

        a06 = [
            AssertionResult(f"enrolled & live == {args.count}", len(sim_agents) >= args.count, f"live={len(sim_agents)}"),
            AssertionResult("compatibility-check == true", compat_ok),
        ]
        recorder.record("06_enrollment_fleet_sim", "Enrollment via fleet-sim & Runtime Inventory", ex_enroll[-6:], a06, t0, note=f"pid={fleet_sim_proc.pid}, live={len(sim_agents)}")
        if len(sim_agents) < 2:
            raise RuntimeError("Need at least 2 live simulated agents to run rollout/unlink cases.")

        agent0 = str(sim_agents[0]["agent_id"])
        agent_last = str(sim_agents[-1]["agent_id"])
        all_sim_ids = [str(a["agent_id"]) for a in sim_agents]

        # 07. Single Assign + MANUAL Lock
        t0 = time.perf_counter()
        ex_assign = client.request_json("PUT", f"{core_url}/api/v1/fleet/agents/{agent0}/assignment", headers=auth_headers(token, idempotency=True), body={"revision_id": rev1_id})
        ex_a_polls: list[HttpExchange] = [ex_assign]

        def wait_agent0_rev1() -> tuple[bool, Any]:
            ex = client.request_json("GET", f"{core_url}/api/v1/fleet/agents/{agent0}/assignment", headers=auth_headers(token))
            ex_a_polls.append(ex)
            d = unwrap_data(ex.response_body)
            ok = isinstance(d, dict) and d.get("state") == "EFFECTIVE" and d.get("managed_by") == "MANUAL" and d.get("desired_revision_id") == rev1_id
            return ok, d

        a0_view = poll_until(args.poll_timeout, 1.0, wait_agent0_rev1)
        a07 = [
            AssertionResult("assign accepted (202)", ex_assign.status_code == 202),
            AssertionResult("agent0 EFFECTIVE with MANUAL lock", isinstance(a0_view, dict) and a0_view.get("state") == "EFFECTIVE" and a0_view.get("managed_by") == "MANUAL"),
        ]
        recorder.record("07_single_assign_manual_lock", "Single Assign & MANUAL Lock Convergence", ex_a_polls[-4:], a07, t0, note=f"agent={agent0}")

        # 08. Hot Case: Bulk Deployment respects MANUAL Lock
        t0 = time.perf_counter()
        ex_dep = client.request_json(
            "POST",
            f"{core_url}/api/v1/fleet/deployments",
            headers=auth_headers(token, idempotency=True),
            body={"revision_id": rev2_id, "target_agent_ids": all_sim_ids, "force_override": False},
        )
        dep_d = unwrap_data(ex_dep.response_body)
        dep_id = str(dep_d.get("deployment_id", "")) if isinstance(dep_d, dict) else ""
        if dep_id:
            state["deployment_ids"].append(dep_id)
            save_state(run_dir, LOGS_ROOT, state)
        ex_dep_polls: list[HttpExchange] = [ex_dep]

        def wait_dep() -> tuple[bool, Any]:
            if not dep_id:
                return True, None
            ex = client.request_json("GET", f"{core_url}/api/v1/fleet/deployments/{dep_id}", headers=auth_headers(token))
            ex_dep_polls.append(ex)
            d = unwrap_data(ex.response_body)
            if not isinstance(d, dict) or not isinstance(d.get("summary"), dict):
                return False, d
            s = d["summary"]
            running = int(s.get("in_progress", 0)) + int(s.get("pending_offline", 0))
            return running == 0, d

        dep_view = poll_until(args.poll_timeout, 1.0, wait_dep)
        targets = dep_view.get("targets", []) if isinstance(dep_view, dict) else []
        a0_target = next((t for t in targets if isinstance(t, dict) and t.get("agent_id") == agent0), None)
        others_effective = all(t.get("state") == "EFFECTIVE" for t in targets if isinstance(t, dict) and t.get("agent_id") != agent0)
        a08 = [
            AssertionResult("bulk deploy accepted (202)", ex_dep.status_code == 202 and bool(dep_id)),
            AssertionResult("MANUAL-locked agent0 skipped with skip_reason", isinstance(a0_target, dict) and a0_target.get("state") == "SKIPPED" and bool(a0_target.get("skip_reason"))),
            AssertionResult("remaining targets EFFECTIVE", others_effective and len(targets) == len(all_sim_ids)),
        ]
        recorder.record("08_bulk_deploy_respects_manual_lock", "Hot Case: Bulk Deploy Respects MANUAL Lock", ex_dep_polls[-4:], a08, t0, note=f"deployment_id={dep_id}")

        # 09. Release MANUAL Lock
        t0 = time.perf_counter()
        ex_rel = client.request_json("DELETE", f"{core_url}/api/v1/fleet/agents/{agent0}/assignment/manual-lock", headers=auth_headers(token))
        a09 = [AssertionResult("release manual-lock == 200", ex_rel.status_code == 200, f"status={ex_rel.status_code}")]
        recorder.record("09_release_manual_lock", "Release MANUAL Lock", [ex_rel], a09, t0)

        # 10. Hot Case: Policy Conflict
        t0 = time.perf_counter()
        env0 = sim_agent_envs.get(agent0, "prod")
        selector = {"os": "linux", "env": env0}
        ex_p1 = client.request_json("POST", f"{core_url}/api/v1/fleet/policies", headers=auth_headers(token, idempotency=True), body={"name": f"e2e-pol-a-{run_id}", "selector": selector, "desired_revision_id": rev1_id, "enabled": True})
        ex_p2 = client.request_json("POST", f"{core_url}/api/v1/fleet/policies", headers=auth_headers(token, idempotency=True), body={"name": f"e2e-pol-b-{run_id}", "selector": selector, "desired_revision_id": rev2_id, "enabled": True})
        p1_d = unwrap_data(ex_p1.response_body)
        p2_d = unwrap_data(ex_p2.response_body)
        p1_id = str(p1_d.get("policy_id", "")) if isinstance(p1_d, dict) else ""
        p2_id = str(p2_d.get("policy_id", "")) if isinstance(p2_d, dict) else ""
        for pid in (p1_id, p2_id):
            if pid:
                state["policy_ids"].append(pid)
        save_state(run_dir, LOGS_ROOT, state)
        ex_p_list = [ex_p1, ex_p2]

        def wait_conflict() -> tuple[bool, Any]:
            if not p1_id:
                return True, None
            ex = client.request_json("GET", f"{core_url}/api/v1/fleet/policies/{p1_id}", headers=auth_headers(token))
            ex_p_list.append(ex)
            d = unwrap_data(ex.response_body)
            conflicts = d.get("conflict_agents", []) if isinstance(d, dict) else []
            return isinstance(conflicts, list) and len(conflicts) > 0, d

        p1_view = poll_until(20.0, 1.0, wait_conflict)
        conflicts = p1_view.get("conflict_agents", []) if isinstance(p1_view, dict) else []
        for pid in (p1_id, p2_id):
            if pid:
                ex_del = client.request_json("DELETE", f"{core_url}/api/v1/fleet/policies/{pid}", headers=auth_headers(token))
                ex_p_list.append(ex_del)
                if ex_del.status_code in (200, 204) and pid in state["policy_ids"]:
                    state["policy_ids"].remove(pid)
        save_state(run_dir, LOGS_ROOT, state)
        a10 = [
            AssertionResult("two overlapping policies created", ex_p1.status_code == 201 and ex_p2.status_code == 201),
            AssertionResult("conflict_agents detected", isinstance(conflicts, list) and len(conflicts) > 0, f"conflicts={len(conflicts) if isinstance(conflicts, list) else 0}"),
        ]
        recorder.record("10_policy_conflict", "Hot Case: Policy Conflict Detection", ex_p_list[-5:], a10, t0)

        # 11. Hot Case: Rollback
        t0 = time.perf_counter()
        ex_up2 = client.request_json("PUT", f"{core_url}/api/v1/fleet/agents/{agent0}/assignment", headers=auth_headers(token, idempotency=True), body={"revision_id": rev2_id})
        ex_rb_list = [ex_up2]

        def wait_rev2() -> tuple[bool, Any]:
            ex = client.request_json("GET", f"{core_url}/api/v1/fleet/agents/{agent0}/assignment", headers=auth_headers(token))
            ex_rb_list.append(ex)
            d = unwrap_data(ex.response_body)
            return isinstance(d, dict) and d.get("state") == "EFFECTIVE" and d.get("desired_revision_id") == rev2_id, d

        _ = poll_until(args.poll_timeout, 1.0, wait_rev2)
        ex_rb = client.request_json("POST", f"{core_url}/api/v1/fleet/agents/{agent0}/assignment/rollback", headers=auth_headers(token, idempotency=True), body={"target_revision_id": rev1_id})
        ex_rb_list.append(ex_rb)

        def wait_rb_rev1() -> tuple[bool, Any]:
            ex = client.request_json("GET", f"{core_url}/api/v1/fleet/agents/{agent0}/assignment", headers=auth_headers(token))
            ex_rb_list.append(ex)
            d = unwrap_data(ex.response_body)
            return isinstance(d, dict) and d.get("state") == "EFFECTIVE" and d.get("desired_revision_id") == rev1_id, d

        rb_view = poll_until(args.poll_timeout, 1.0, wait_rb_rev1)
        a11 = [
            AssertionResult("rollback accepted (202)", ex_rb.status_code == 202),
            AssertionResult("agent0 rolled back to rev1 EFFECTIVE", isinstance(rb_view, dict) and rb_view.get("state") == "EFFECTIVE" and rb_view.get("desired_revision_id") == rev1_id),
        ]
        recorder.record("11_rollback", "Hot Case: Single Agent Rollback", ex_rb_list[-4:], a11, t0)

        # 12. Day-2 Restart -> VERIFIED_HEALTHY
        t0 = time.perf_counter()
        ex_rst = client.request_json("POST", f"{core_url}/api/v1/fleet/agents/{agent0}/restart", headers=auth_headers(token, idempotency=True), body={})
        rst_d = unwrap_data(ex_rst.response_body)
        rst_op_id = str(rst_d.get("operation_id", "")) if isinstance(rst_d, dict) else ""
        ex_rst_list = [ex_rst]

        def wait_restart() -> tuple[bool, Any]:
            if not rst_op_id:
                return True, None
            ex = client.request_json("GET", f"{core_url}/api/v1/fleet/operations/{rst_op_id}", headers=auth_headers(token))
            ex_rst_list.append(ex)
            d = unwrap_data(ex.response_body)
            st = d.get("status") if isinstance(d, dict) else None
            return st in ("VERIFIED_HEALTHY", "FAILED"), d

        rst_view = poll_until(args.poll_timeout, 1.0, wait_restart)
        a12 = [
            AssertionResult("restart accepted (202)", ex_rst.status_code == 202 and bool(rst_op_id)),
            AssertionResult("restart status == VERIFIED_HEALTHY", isinstance(rst_view, dict) and rst_view.get("status") == "VERIFIED_HEALTHY", f"status={rst_view.get('status') if isinstance(rst_view, dict) else None}"),
        ]
        recorder.record("12_restart_verified_healthy", "Day-2 Restart Collector -> VERIFIED_HEALTHY", ex_rst_list[-4:], a12, t0, note=f"op={rst_op_id}")

        # 13. Hot Case: Unlink & Monitoring Parity
        t0 = time.perf_counter()
        last_assoc = ""
        ex_get_last = client.request_json("GET", f"{core_url}/api/v1/fleet/agents/{agent_last}", headers=auth_headers(token))
        last_d = unwrap_data(ex_get_last.response_body)
        if isinstance(last_d, dict) and isinstance(last_d.get("asset_association"), dict):
            last_assoc = str(last_d["asset_association"].get("asset_association_id", ""))
        ex_unlink_list = [ex_get_last]
        ex_unlink = client.request_json("POST", f"{core_url}/api/v1/fleet/asset-associations/{last_assoc}/unlink", headers=auth_headers(token))
        ex_unlink_list.append(ex_unlink)
        ul_d = unwrap_data(ex_unlink.response_body)
        ul_op_id = str(ul_d.get("operation_id", "")) if isinstance(ul_d, dict) else ""

        def wait_unlink() -> tuple[bool, Any]:
            if not ul_op_id:
                return True, None
            ex = client.request_json("GET", f"{core_url}/api/v1/fleet/operations/{ul_op_id}", headers=auth_headers(token))
            ex_unlink_list.append(ex)
            d = unwrap_data(ex.response_body)
            st = d.get("status") if isinstance(d, dict) else None
            return st in ("COMPLETED", "FAILED"), d

        ul_view = poll_until(args.poll_timeout, 1.0, wait_unlink)
        ex_after = client.request_json("GET", f"{core_url}/api/v1/fleet/agents/{agent_last}", headers=auth_headers(token))
        ex_unlink_list.append(ex_after)
        after_d = unwrap_data(ex_after.response_body)
        if ex_unlink.status_code in (200, 202) and last_assoc in state["association_ids"]:
            state["association_ids"].remove(last_assoc)
            save_state(run_dir, LOGS_ROOT, state)

        prom_note = "prometheus_url not provided"
        prom_ok = True
        if args.prometheus_url:
            prom_q = urllib.parse.quote("system_cpu_utilization")
            ex_prom = client.request_json("GET", f"{args.prometheus_url.rstrip('/')}/api/v1/query?query={prom_q}")
            ex_unlink_list.append(ex_prom)
            prom_ok = ex_prom.status_code == 200
            prom_note = f"prometheus_status={ex_prom.status_code}"

        a13 = [
            AssertionResult("unlink accepted (202)", ex_unlink.status_code in (200, 202) and bool(ul_op_id)),
            AssertionResult("unlink operation COMPLETED", isinstance(ul_view, dict) and ul_view.get("status") == "COMPLETED"),
            AssertionResult("unlinked agent trust_status == REVOKED", isinstance(after_d, dict) and after_d.get("trust_status") == "REVOKED"),
            AssertionResult("prometheus metric query (if enabled)", prom_ok, prom_note),
        ]
        recorder.record("13_unlink_and_monitoring", "Hot Case: Unlink & Monitoring Parity", ex_unlink_list[-5:], a13, t0, note=prom_note)

        # 14. Audit Events
        t0 = time.perf_counter()
        ex_aud = client.request_json("GET", f"{core_url}/api/v1/fleet/audit-events?limit=50", headers=auth_headers(token))
        aud_d = unwrap_data(ex_aud.response_body)
        a14 = [AssertionResult("audit events recorded", ex_aud.status_code == 200 and isinstance(aud_d, list) and len(aud_d) > 0, f"count={len(aud_d) if isinstance(aud_d, list) else 0}")]
        recorder.record("14_audit_events", "Fleet Audit Events Verification", [ex_aud], a14, t0)

        # 15. Optional k6 Load Run
        t0 = time.perf_counter()
        k6_bin = shutil.which("k6")
        if args.run_k6 and k6_bin:
            k6_env = dict(os.environ)
            k6_env.update({"CORE_API_URL": core_url, "CORE_TOKEN": token, "VUS": "5", "DURATION": "10s"})
            k6_proc = subprocess.run([k6_bin, "run", "tests/load/k6/inventory_browse.js"], cwd=str(REPO_ROOT), env=k6_env, capture_output=True, text=True, check=False)
            recorder.record("15_k6_load_optional", "Optional k6 Load Smoke", [], [AssertionResult("k6 inventory_browse exit == 0", k6_proc.returncode == 0, k6_proc.stderr[-300:])], t0)
        else:
            reason = "k6 not in PATH" if args.run_k6 else "--run-k6 not set"
            recorder.record("15_k6_load_optional", "Optional k6 Load Smoke", [], [], t0, note=reason, skipped=True)

    finally:
        if fleet_sim_proc is not None and not args.keep_running:
            terminate_pid(fleet_sim_proc.pid)
            try:
                fleet_sim_proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                pass
            state["fleet_sim_pid"] = None
            save_state(run_dir, LOGS_ROOT, state)
        if fleet_sim_log_handle is not None:
            fleet_sim_log_handle.close()

    md_path, json_path = recorder.write_summary(run_id)
    print(md_path.read_text(encoding="utf-8"))
    print(f"Artifacts saved under: {run_dir}")
    print(f"Summary JSON: {json_path}")
    return 1 if any(c.status == "FAIL" for c in recorder.cases) else 0


if __name__ == "__main__":
    raise SystemExit(main())

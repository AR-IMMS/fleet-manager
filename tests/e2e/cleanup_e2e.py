#!/usr/bin/env python3
"""Cross-platform (Windows + Linux) cleanup script for AR-IMMS E2E runs."""

from __future__ import annotations

import argparse
import os
from pathlib import Path
import sys
import time
from typing import Any

from e2e_lib import (
    HttpClient,
    auth_headers,
    build_ssl_context,
    core_login,
    is_pid_alive,
    load_state,
    terminate_pid,
    unwrap_data,
    utc_now_iso,
)

LOGS_ROOT = Path(__file__).resolve().parent / "logs"


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Clean up simulated AR-IMMS Fleet E2E resources.")
    parser.add_argument("--state-file", default=str(LOGS_ROOT / "latest_state.json"))
    parser.add_argument("--core-url", default="")
    parser.add_argument("--core-token", default=os.environ.get("E2E_CORE_TOKEN") or os.environ.get("FLEET_SIM_CORE_TOKEN", ""))
    parser.add_argument("--core-email", default=os.environ.get("E2E_CORE_EMAIL", ""))
    parser.add_argument("--core-password", default=os.environ.get("E2E_CORE_PASSWORD", ""))
    parser.add_argument("--fleet-ca-file", default=os.environ.get("E2E_FLEET_CA_FILE", ""))
    parser.add_argument("--insecure-tls", action="store_true", default=os.environ.get("E2E_INSECURE_TLS", "").lower() == "true")
    parser.add_argument("--purge-assets", action="store_true", help="Also retire and purge test Nodes/Racks in Core Asset Topology")
    parser.add_argument("--dry-run", action="store_true")
    return parser.parse_args(argv)


def poll_unlink_operation(client: HttpClient, core_url: str, token: str, op_id: str, timeout_sec: float = 30.0) -> str:
    if not op_id:
        return "UNKNOWN"
    deadline = time.time() + timeout_sec
    last_status = "PENDING"
    while time.time() <= deadline:
        ex = client.request_json("GET", f"{core_url}/api/v1/fleet/operations/{op_id}", headers=auth_headers(token))
        d = unwrap_data(ex.response_body)
        if isinstance(d, dict) and d.get("status"):
            last_status = str(d["status"])
            if last_status in ("COMPLETED", "FAILED"):
                return last_status
        time.sleep(1.0)
    return last_status


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    state_path = Path(args.state_file)
    if not state_path.is_file():
        print(f"ERROR: state file not found: {state_path}", file=sys.stderr)
        return 2

    state: dict[str, Any] = load_state(state_path)
    run_dir = state_path.parent if state_path.name != "latest_state.json" else LOGS_ROOT / str(state.get("run_id", ""))
    run_dir.mkdir(parents=True, exist_ok=True)
    log_lines: list[str] = [f"[{utc_now_iso()}] Starting cleanup for run_id={state.get('run_id')}"]

    core_url = (args.core_url or str(state.get("core_url", "http://127.0.0.1:38080"))).rstrip("/")
    ssl_ctx = build_ssl_context(args.fleet_ca_file, args.insecure_tls)
    client = HttpClient(ssl_context=ssl_ctx, timeout_sec=20.0)

    token = args.core_token.strip()
    if not token and args.core_email and args.core_password:
        token = core_login(client, core_url, args.core_email, args.core_password)

    summary_rows: list[tuple[str, str, str]] = []

    # 1. Stop fleet-sim process if still running
    pid = state.get("fleet_sim_pid")
    if isinstance(pid, int) and is_pid_alive(pid):
        if args.dry_run:
            summary_rows.append(("fleet-sim process", f"pid={pid}", "DRY_RUN"))
        else:
            stopped = terminate_pid(pid)
            status = "STOPPED" if stopped else "NOT_RUNNING"
            log_lines.append(f"Stopped fleet-sim pid={pid} -> {status}")
            summary_rows.append(("fleet-sim process", f"pid={pid}", status))
    else:
        summary_rows.append(("fleet-sim process", str(pid or "-"), "ALREADY_STOPPED"))

    if not args.dry_run and not token and (state.get("policy_ids") or state.get("association_ids") or args.purge_assets):
        print("ERROR: provide --core-token (or --core-email/--core-password) to clean up Core API resources.", file=sys.stderr)
        return 2

    # 2. Delete remaining Policies
    for pid_str in list(state.get("policy_ids") or []):
        if args.dry_run:
            summary_rows.append(("policy", pid_str, "DRY_RUN"))
            continue
        ex = client.request_json("DELETE", f"{core_url}/api/v1/fleet/policies/{pid_str}", headers=auth_headers(token))
        outcome = "DELETED" if ex.status_code in (200, 204, 404) else f"ERROR_{ex.status_code}"
        log_lines.append(f"DELETE policy {pid_str} -> {ex.status_code} ({outcome})")
        summary_rows.append(("policy", pid_str, outcome))

    # 3. Unlink remaining Associations
    for assoc_id in list(state.get("association_ids") or []):
        if args.dry_run:
            summary_rows.append(("association", assoc_id, "DRY_RUN"))
            continue
        ex = client.request_json("POST", f"{core_url}/api/v1/fleet/asset-associations/{assoc_id}/unlink", headers=auth_headers(token))
        if ex.status_code in (200, 202):
            d = unwrap_data(ex.response_body)
            op_id = str(d.get("operation_id", "")) if isinstance(d, dict) else ""
            final_st = poll_unlink_operation(client, core_url, token, op_id)
            log_lines.append(f"Unlink {assoc_id} op={op_id} -> {final_st}")
            summary_rows.append(("association", assoc_id, final_st))
        elif ex.status_code in (404, 409):
            log_lines.append(f"Unlink {assoc_id} -> {ex.status_code} (ALREADY_REVOKED)")
            summary_rows.append(("association", assoc_id, "ALREADY_REVOKED"))
        else:
            log_lines.append(f"Unlink {assoc_id} -> ERROR {ex.status_code}: {ex.response_body}")
            summary_rows.append(("association", assoc_id, f"ERROR_{ex.status_code}"))

    # 4. Optional Asset Topology purge
    if args.purge_assets:
        for node_id in list(state.get("node_ids") or []):
            if args.dry_run:
                summary_rows.append(("asset-node", node_id, "DRY_RUN"))
                continue
            _ = client.request_json("POST", f"{core_url}/api/v1/asset-topology/assets/{node_id}/retire", headers=auth_headers(token))
            ex_p = client.request_json("DELETE", f"{core_url}/api/v1/asset-topology/assets/{node_id}/purge", headers=auth_headers(token))
            outcome = "PURGED" if ex_p.status_code in (200, 204, 404) else f"ERROR_{ex_p.status_code}"
            log_lines.append(f"Purge node {node_id} -> {ex_p.status_code} ({outcome})")
            summary_rows.append(("asset-node", node_id, outcome))

    cleanup_log_path = run_dir / "cleanup.log"
    cleanup_log_path.write_text("\n".join(log_lines) + "\n", encoding="utf-8")

    print("| Resource Type | Identifier | Cleanup Outcome |")
    print("| :--- | :--- | :--- |")
    for rtype, rid, out in summary_rows:
        print(f"| {rtype} | `{rid}` | **{out}** |")
    print(f"\nCleanup log written to: {cleanup_log_path}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

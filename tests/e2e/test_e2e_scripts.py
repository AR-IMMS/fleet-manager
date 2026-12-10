"""Unit tests for pure-stdlib E2E helper library and CLI parsers."""

from __future__ import annotations

import json
from pathlib import Path
import sys
import tempfile
import time
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))

import cleanup_e2e  # noqa: E402
import e2e_lib  # noqa: E402
import run_e2e  # noqa: E402


class TestE2ELibAndScripts(unittest.TestCase):
    def test_redact_headers_hides_bearer_secret(self) -> None:
        redacted = e2e_lib.redact_headers({
            "Authorization": "Bearer super-secret-jwt",
            "Idempotency-Key": "1234",
        })
        self.assertEqual(redacted["Authorization"], "Bearer [REDACTED]")
        self.assertEqual(redacted["Idempotency-Key"], "1234")

    def test_unwrap_data_and_next_cursor(self) -> None:
        self.assertEqual(e2e_lib.unwrap_data({"data": {"id": "a1"}}), {"id": "a1"})
        self.assertEqual(e2e_lib.unwrap_data({"id": "a2"}), {"id": "a2"})
        self.assertEqual(
            e2e_lib.extract_next_cursor({"data": [], "meta": {"pagination": {"next_cursor": "cur-1"}}}),
            "cur-1",
        )

    def test_case_recorder_and_state_persistence(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            logs_root = Path(tmp)
            run_dir = logs_root / "20261210_134500"
            rec = e2e_lib.CaseRecorder(run_dir)
            ex = e2e_lib.HttpExchange(
                method="GET",
                url="http://127.0.0.1:38080/api/v1/fleet/agents",
                request_headers={"Authorization": "Bearer [REDACTED]"},
                request_body=None,
                status_code=200,
                response_body={"data": []},
                latency_ms=12.5,
            )
            rec.record(
                "01_preflight",
                "Pre-flight",
                [ex],
                [e2e_lib.AssertionResult("status == 200", True)],
                time.perf_counter(),
                note="ok",
            )
            md_path, json_path = rec.write_summary("20261210_134500")
            self.assertTrue((run_dir / "01_preflight.json").is_file())
            self.assertIn("**PASS**", md_path.read_text(encoding="utf-8"))
            summary = json.loads(json_path.read_text(encoding="utf-8"))
            self.assertEqual(summary["totals"]["pass"], 1)

            state = {"run_id": "20261210_134500", "agent_ids": ["a1"]}
            run_state, latest_state = e2e_lib.save_state(run_dir, logs_root, state)
            self.assertEqual(e2e_lib.load_state(run_state)["agent_ids"], ["a1"])
            self.assertEqual(e2e_lib.load_state(latest_state)["run_id"], "20261210_134500")

    def test_cli_parsers_and_cleanup_dry_run(self) -> None:
        r_args = run_e2e.parse_args(["--count", "3", "--insecure-tls", "--keep-running"])
        self.assertEqual(r_args.count, 3)
        self.assertTrue(r_args.insecure_tls)
        self.assertTrue(r_args.keep_running)
        self.assertEqual(r_args.core_url, "http://127.0.0.1:38080")

        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp) / "20261210_134500"
            run_dir.mkdir(parents=True, exist_ok=True)
            state_file = run_dir / "state.json"
            state_file.write_text(
                json.dumps({
                    "run_id": "20261210_134500",
                    "core_url": "http://127.0.0.1:38080",
                    "fleet_sim_pid": None,
                    "policy_ids": ["pol-1"],
                    "association_ids": ["fleet:inv-1"],
                    "node_ids": ["node-1"],
                }),
                encoding="utf-8",
            )
            rc = cleanup_e2e.main(["--state-file", str(state_file), "--dry-run", "--purge-assets"])
            self.assertEqual(rc, 0)
            self.assertTrue((run_dir / "cleanup.log").is_file())


if __name__ == "__main__":
    unittest.main()

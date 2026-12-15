"""Check the first-scan report with deterministic CLI durations."""
import io
import json
import os
from pathlib import Path
import runpy
import sys
import tempfile
import time
from contextlib import redirect_stderr, redirect_stdout
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch


SCRIPT = Path(__file__).with_name("realrepo.py")


class AuthoringStarted(Exception):
    """Stop after the harness has printed its scan report."""


class RealRepoTimingsTests(unittest.TestCase):
    def scan_report(self, *options):
        elapsed = 0

        def run(binary, repo, command, *args, check=False):
            nonlocal elapsed
            elapsed += {"init": 2.3124, "config": 3.4816, "scan": 0.8746, "scope": 8}[command]
            return SimpleNamespace(stdout='{"fingerprint_count": 7}' if command == "scan" else "{}")

        with tempfile.TemporaryDirectory() as tmp:
            source = Path(tmp, "source")
            (source / ".git").mkdir(parents=True)
            argv = [str(SCRIPT), str(source), sys.executable, f"--work={tmp}", "--ignored-tree=0", *options]
            upgrade = SimpleNamespace(run=run, Session=Mock(side_effect=AuthoringStarted))
            output = io.StringIO()
            with (patch.object(sys, "argv", argv), patch.object(sys, "path", sys.path.copy()),
                  patch.dict(os.environ), patch.dict(sys.modules, mcp_upgrade=upgrade),
                  patch("subprocess.run", return_value=SimpleNamespace(stdout="fixture")),
                  patch.object(time, "time", lambda: 1700000000 + elapsed),
                  patch.object(time, "perf_counter", lambda: elapsed),
                  redirect_stdout(output), redirect_stderr(io.StringIO()), self.assertRaises(AuthoringStarted)):
                runpy.run_path(str(SCRIPT))
        return json.loads(output.getvalue().removeprefix("scan: "))

    def test_reports_init_and_scan_separately_with_the_historical_total(self):
        report = self.scan_report()
        self.assertEqual(report["fingerprints"], 7)
        self.assertEqual(report["seconds"], 3.2)
        self.assertEqual(report["command_seconds"], {"init": 2.312, "scan": 0.875})

    def test_parallel_setup_is_timed_separately(self):
        report = self.scan_report("--parallel=3")
        self.assertEqual(report["seconds"], 6.7)
        self.assertEqual(report["command_seconds"], {"init": 2.312, "config": 3.482, "scan": 0.875})


if __name__ == "__main__":
    unittest.main()

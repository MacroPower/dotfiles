"""Tests for the check:changed task of the root Taskfile.

Each test runs `task check:changed` in the repository with fake `dagger`
and `nc` commands first on PATH. The fake `dagger` records its arguments
and does not start an engine. The fake `nc` fails, so the readiness
script does not find an engine on a Unix socket that DAGGER_ENGINE
names. The tests skip without `task` on PATH.

Run with: python3 test_check_changed.py.
"""

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TASK = shutil.which("task")

FAKE_DAGGER = """\
#!/bin/sh
echo "$@" >>"$FAKE_DIR/dagger-calls"
"""

FAKE_NC = """\
#!/bin/sh
exit 1
"""


@unittest.skipIf(TASK is None, "task is not on PATH")
class CheckChangedTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        for name, text in (("dagger", FAKE_DAGGER), ("nc", FAKE_NC)):
            fake = bin_dir / name
            fake.write_text(text)
            fake.chmod(0o755)

        self.env = {k: v for k, v in os.environ.items() if k != "DAGGER_ENGINE"}
        self.env.update(
            FAKE_DIR=str(self.root),
            PATH=f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        )

    def run_task(self, *args: str) -> subprocess.CompletedProcess:
        return subprocess.run(
            [TASK, "--dir", str(ROOT), "check:changed", *args],
            check=False,
            env=self.env,
            capture_output=True,
            text=True,
        )

    def dagger_calls(self) -> list[str]:
        calls = self.root / "dagger-calls"
        if not calls.exists():
            return []
        return calls.read_text().splitlines()

    def test_runs_only_the_checks_of_uncommitted_changes(self) -> None:
        proc = self.run_task()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.dagger_calls(), ["check --uncommitted"])

    def test_passes_arguments_to_dagger(self) -> None:
        proc = self.run_task("--", "-l")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.dagger_calls(), ["check --uncommitted -l"])

    def test_stops_before_dagger_without_an_engine(self) -> None:
        self.env["DAGGER_ENGINE"] = f"unix://{self.root}/engine.sock"
        proc = self.run_task()
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("dagger-engine-ready", proc.stderr)
        self.assertEqual(self.dagger_calls(), [])


if __name__ == "__main__":
    unittest.main()

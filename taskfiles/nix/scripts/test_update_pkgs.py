"""Tests for the pkg:update task and update-pkgs.sh.

Each test copies taskfiles/nix/Taskfile.yaml and update-pkgs.sh into a
temporary directory. It writes a fake for each update script that the
task lists, and it runs the task there. The fakes do not reach the
network. The tests skip without `task` or `yq` on PATH.

Run with: python3 test_update_pkgs.py.
"""

import json
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

NIX = Path(__file__).resolve().parents[1]


@unittest.skipIf(shutil.which("task") is None, "task is not on PATH")
@unittest.skipIf(shutil.which("yq") is None, "yq is not on PATH")
class UpdatePkgsTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        nix = self.root / "taskfiles/nix"
        (nix / "scripts").mkdir(parents=True)
        shutil.copy(NIX / "Taskfile.yaml", nix)
        shutil.copy(NIX / "scripts/update-pkgs.sh", nix / "scripts")
        self.scripts = json.loads(
            subprocess.run(
                ["yq", "-o=json", '.tasks["pkg:update"].vars.SCRIPTS', str(nix / "Taskfile.yaml")],
                check=True,
                stdout=subprocess.PIPE,
                text=True,
            ).stdout
        )
        (self.root / "pkgs").mkdir()
        for script in self.scripts:
            self.fake(script)

    def fake(self, script: str, end: str = "") -> None:
        """Write a fake that records its own name, then runs the text of end."""
        (self.root / script).write_text(f'echo "$0" >>ran\n{end}\n')

    def update(self) -> subprocess.CompletedProcess:
        return subprocess.run(
            [
                "task",
                "--dir",
                str(self.root),
                "--taskfile",
                str(self.root / "taskfiles/nix/Taskfile.yaml"),
                "pkg:update",
            ],
            check=False,
            capture_output=True,
            text=True,
        )

    def ran(self) -> list[str]:
        return (self.root / "ran").read_text().splitlines()

    def test_runs_each_script(self) -> None:
        proc = self.update()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.ran(), self.scripts)
        self.assertNotIn("failed", proc.stderr)

    def test_a_failure_does_not_stop_the_other_scripts(self) -> None:
        failing = [self.scripts[0], self.scripts[-2]]
        for script in failing:
            self.fake(script, "exit 3")
        proc = self.update()
        self.assertNotEqual(proc.returncode, 0)
        self.assertEqual(self.ran(), self.scripts)
        self.assertIn(
            "update-pkgs: these scripts failed:\n" + "".join(f"  {s}\n" for s in failing) + "task: ",
            proc.stderr,
        )

    def test_an_interrupt_stops_the_scripts(self) -> None:
        # The fake exits with its own status, as nix does after Ctrl-C.
        self.fake(self.scripts[1], "kill -INT $PPID; exit 1")
        proc = self.update()
        self.assertNotEqual(proc.returncode, 0)
        self.assertEqual(self.ran(), self.scripts[:2])


if __name__ == "__main__":
    unittest.main()

"""Tests for the checks task, which builds every flake check of a system.

Each test runs the task from taskfiles/nix/Taskfile.yaml with a fake `nix`
and a fake `uname` first on PATH. The fake `nix` prints the names of the
checks and records the arguments of each build. The tests skip without
`task` on PATH.

Run with: python3 test_flake_checks.py.
"""

import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

TASKFILE = Path(__file__).resolve().parents[1] / "Taskfile.yaml"

FAKE_NIX = """\
#!/bin/sh
case "$1" in
eval)
  case " $* " in
  *" .#checks.$FAKE_SYSTEM "*) printf '%s\\n' "$FAKE_CHECKS" ;;
  *) exit 1 ;;
  esac
  ;;
build)
  printf '%s\\n' "$@" >"$FAKE_DIR/build"
  exit "$FAKE_STATUS"
  ;;
esac
"""

FAKE_UNAME = """\
#!/bin/sh
case "$1" in
-m) echo "$FAKE_MACHINE" ;;
-s) echo "$FAKE_KERNEL" ;;
esac
"""


@unittest.skipIf(shutil.which("task") is None, "task is not on PATH")
class FlakeChecksTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        for name, text in (("nix", FAKE_NIX), ("uname", FAKE_UNAME)):
            (bin_dir / name).write_text(text)
            (bin_dir / name).chmod(0o755)
        self.env = os.environ | {
            "FAKE_DIR": str(self.root),
            "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        }

    def checks(
        self, names: list[str], *, machine: str = "x86_64", kernel: str = "Linux", system: str = "x86_64-linux", status: int = 0
    ) -> subprocess.CompletedProcess:
        fakes = {
            "FAKE_CHECKS": json.dumps(names),
            "FAKE_MACHINE": machine,
            "FAKE_KERNEL": kernel,
            "FAKE_SYSTEM": system,
            "FAKE_STATUS": str(status),
        }
        return subprocess.run(
            ["task", "--dir", str(self.root), "--taskfile", str(TASKFILE), "checks"],
            check=False,
            env=self.env | fakes,
            capture_output=True,
            text=True,
        )

    def built(self) -> list[str]:
        """Return the arguments of the build, or an empty list without a build."""
        log = self.root / "build"
        return log.read_text().splitlines() if log.exists() else []

    def test_builds_each_check_of_the_system(self) -> None:
        proc = self.checks(["cf-wrapper", "dev@x86_64-linux_home"])
        self.assertEqual(proc.returncode, 0, proc.stderr)
        built = self.built()
        self.assertIn("--keep-going", built)
        self.assertEqual(
            [arg for arg in built if arg.startswith(".#")],
            ['.#checks.x86_64-linux."cf-wrapper"', '.#checks.x86_64-linux."dev@x86_64-linux_home"'],
        )

    def test_a_failed_build_fails_the_task(self) -> None:
        self.assertNotEqual(self.checks(["cf-wrapper"], status=1).returncode, 0)
        self.assertTrue(self.built())

    def test_a_failed_evaluation_builds_nothing(self) -> None:
        self.assertNotEqual(self.checks(["cf-wrapper"], system="other").returncode, 0)
        self.assertEqual(self.built(), [])

    def test_a_mac_fails_and_builds_nothing(self) -> None:
        proc = self.checks(["treefmt"], machine="arm64", kernel="Darwin", system="aarch64-darwin")
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("exist only on Linux", proc.stderr)
        self.assertEqual(self.built(), [])


if __name__ == "__main__":
    unittest.main()

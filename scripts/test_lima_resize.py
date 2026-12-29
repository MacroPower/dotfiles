"""Tests for lima-resize.sh.

Each test runs the script with a workmux config and with a fake
`limactl` first on PATH. The fake prints the instances that the test
names and records the arguments of each edit, so no test reads ~/.lima.
The tests need bash 4 or later, jq, and yq.

Run with: python3 test_lima_resize.py.
"""

import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "lima-resize.sh"
GIB = 1024**3

FAKE_LIMACTL = """\
#!/bin/sh
case "$1" in
list)
  cat "$FAKE_DIR/instances"
  ;;
edit)
  printf '%s\\n' "$@" >>"$FAKE_DIR/edits"
  [ ! -e "$FAKE_DIR/edit-fails" ]
  ;;
*)
  exit 2
  ;;
esac
"""


def vm(name: str = "wm-1", status: str = "Running", **size: int) -> dict:
    return {
        "name": name,
        "status": status,
        "dir": f"/lima/{name}",
        "cpus": 12,
        "memory": 48 * GIB,
        "disk": 1024 * GIB,
    } | size


class LimaResizeTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.config = self.root / "workmux" / "config.yaml"
        self.config.parent.mkdir()
        self.write_config()
        fake = self.root / "bin" / "limactl"
        fake.parent.mkdir()
        fake.write_text(FAKE_LIMACTL)
        fake.chmod(0o755)

    def write_config(self, cpus: int = 16, memory: str = "64GiB", disk: str = "2TiB") -> None:
        self.config.write_text(
            f"sandbox:\n  lima:\n    cpus: {cpus}\n    memory: {memory}\n    disk: {disk}\n    isolation: shared\n"
        )

    def run_script(self, *vms: dict) -> subprocess.CompletedProcess:
        (self.root / "instances").write_text("".join(json.dumps(v) + "\n" for v in vms))
        return subprocess.run(
            [str(SCRIPT)],
            check=False,
            env=os.environ
            | {
                "FAKE_DIR": str(self.root),
                "PATH": f"{self.root / 'bin'}{os.pathsep}{os.environ['PATH']}",
                "XDG_CONFIG_HOME": str(self.root),
            },
            capture_output=True,
            text=True,
        )

    def edits(self) -> list[str]:
        path = self.root / "edits"
        return path.read_text().splitlines() if path.exists() else []

    def edit(self, expression: str, name: str = "wm-1") -> list[str]:
        return ["edit", "--tty=false", "--set", expression, f"/lima/{name}/lima.yaml"]

    def test_running_vm(self) -> None:
        proc = self.run_script(vm())
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.edits(), self.edit('.cpus = 16 | .memory = "64GiB" | .disk = "2TiB"'))
        self.assertIn("memory 48GiB -> 64GiB", proc.stdout)
        self.assertIn("limactl stop wm-1 && limactl start wm-1", proc.stdout)

    def test_stopped_vm(self) -> None:
        proc = self.run_script(vm(status="Stopped"))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.edits(), self.edit('.cpus = 16 | .memory = "64GiB" | .disk = "2TiB"'))
        self.assertIn("next start", proc.stdout)
        self.assertNotIn("limactl stop", proc.stdout)

    def test_equal_size(self) -> None:
        proc = self.run_script(vm(cpus=16, memory=64 * GIB, disk=2048 * GIB))
        self.assertEqual((proc.returncode, proc.stdout, proc.stderr), (0, "", ""))
        self.assertEqual(self.edits(), [])

    def test_edits_only_the_fields_that_differ(self) -> None:
        self.write_config(cpus=8, disk="1024GiB")
        proc = self.run_script(vm(memory=64 * GIB))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.edits(), self.edit(".cpus = 8"))

    def test_smaller_disk(self) -> None:
        self.write_config(disk="512GiB")
        proc = self.run_script(vm())
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.edits(), self.edit('.cpus = 16 | .memory = "64GiB"'))
        self.assertIn("cannot shrink", proc.stderr)

    def test_only_a_smaller_disk(self) -> None:
        self.write_config(cpus=12, memory="48GiB", disk="512GiB")
        proc = self.run_script(vm())
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.edits(), [])
        self.assertIn("cannot shrink", proc.stderr)

    def test_skips_the_vms_of_other_tools(self) -> None:
        proc = self.run_script(vm("terrarium"), vm("wm-2"))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(self.edits(), self.edit('.cpus = 16 | .memory = "64GiB" | .disk = "2TiB"', "wm-2"))

    def test_no_vm(self) -> None:
        proc = self.run_script()
        self.assertEqual((proc.returncode, proc.stdout), (0, ""), proc.stderr)

    def test_no_config(self) -> None:
        self.config.unlink()
        proc = self.run_script(vm())
        self.assertEqual((proc.returncode, proc.stdout), (0, ""), proc.stderr)
        self.assertEqual(self.edits(), [])

    def test_config_without_a_size(self) -> None:
        self.config.write_text("sandbox:\n  enabled: false\n")
        proc = self.run_script(vm())
        self.assertEqual((proc.returncode, proc.stdout), (0, ""), proc.stderr)
        self.assertEqual(self.edits(), [])

    def test_rejected_edit(self) -> None:
        (self.root / "edit-fails").touch()
        proc = self.run_script(vm())
        self.assertNotEqual(proc.returncode, 0)
        self.assertNotIn("new size", proc.stdout)


if __name__ == "__main__":
    unittest.main()

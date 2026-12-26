"""Tests for the format task of the go Taskfile.

The test copies taskfiles/go/Taskfile.yaml and .golangci.yaml into a
temporary tree that holds one Go module. It runs the format task and the
lint task there with the real golangci-lint. The test skips without
`task`, `yq`, `go`, or `golangci-lint` on PATH.

Run with: python3 test_format.py.
"""

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

TASKFILE = Path(__file__).resolve().with_name("Taskfile.yaml")
CONFIG = TASKFILE.parents[2] / ".golangci.yaml"
TOOLS = ("task", "yq", "go", "golangci-lint")

# The copied Taskfile lists only the module of the test. The check of the
# module list needs the directories of the repository.
ONE_MODULE = '.vars.GO_MODULES = "example" | .tasks.*.deps |= map(select(. != "_check-modules"))'

# The fields of T waste memory in this order, so the fieldalignment check
# of govet reports T. The fix run replaces the interface{} of V with any.
# V is outside T, because golangci-lint drops one of two fixes that change
# the same lines.
SOURCE = """\
// Package example holds a misaligned struct.
package example

// T is a type.
type T struct {
	// A says one thing.
	A bool
	B string // B says another.
	C bool
}

// V is a variable.
var V interface{}
"""


class FormatTest(unittest.TestCase):
    def setUp(self) -> None:
        for tool in TOOLS:
            if shutil.which(tool) is None:
                self.skipTest(f"{tool} is not on PATH")
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.tree = self.root / "tree"
        module = self.tree / "example"
        module.mkdir(parents=True)
        self.source = module / "example.go"
        self.source.write_text(SOURCE)
        (module / "go.mod").write_text("module example.com/example\n\ngo 1.25\n")
        shutil.copy(CONFIG, self.tree)
        taskfile = subprocess.run(
            ["yq", ONE_MODULE, str(TASKFILE)],
            check=True,
            stdout=subprocess.PIPE,
            text=True,
        ).stdout
        (self.tree / "Taskfile.yaml").write_text(taskfile)

    def run_task(self, name: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            ["task", "--dir", str(self.tree), "--taskfile", str(self.tree / "Taskfile.yaml"), name],
            check=False,
            env={**os.environ, "GOLANGCI_LINT_CACHE": str(self.root / "cache")},
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )

    def test_format_keeps_a_misaligned_struct_for_lint_to_report(self) -> None:
        proc = self.run_task("format")
        self.assertEqual(proc.returncode, 0, proc.stdout)
        self.assertEqual(self.source.read_text(), SOURCE.replace("interface{}", "any"))

        proc = self.run_task("lint")
        self.assertNotEqual(proc.returncode, 0, proc.stdout)
        self.assertIn("fieldalignment: T has size", proc.stdout)


if __name__ == "__main__":
    unittest.main()

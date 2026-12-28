"""Tests for the pass records of the slow tests in the py Taskfile.

Each test copies taskfiles/py/Taskfile.yaml into temporary worktrees. It
writes a fake for each test file that the Taskfile lists, and it runs
the test task there. Each fake of a slow test records that it ran. HOME
names a temporary directory, so no test reads or writes the records of
the user. The tests skip without `task` or `yq` on PATH.

Run with: python3 test_slow_records.py.
"""

import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

TASKFILE = Path(__file__).resolve().with_name("Taskfile.yaml")
SKILLS = Path("configs/claude/skills")
SOURCE = SKILLS / "aven-ultraclose/SKILL.md"
AGENT = Path("configs/claude/agents/aven-worker.md")
CACHE = "Library/Caches" if sys.platform == "darwin" else ".cache"

# The fake runs the code of the file `during`, when its worktree holds one.
FAKE = """\
from pathlib import Path

with open("ran", "a") as ran:
    print(Path(__file__).name, file=ran)
if Path("during").exists():
    exec(Path("during").read_text())
"""


def listed(name: str) -> list[str]:
    """Return the test files that a variable of the Taskfile lists."""
    return subprocess.run(
        ["yq", f".vars.{name}", str(TASKFILE)],
        check=True,
        stdout=subprocess.PIPE,
        text=True,
    ).stdout.split()


@unittest.skipIf(shutil.which("task") is None, "task is not on PATH")
@unittest.skipIf(shutil.which("yq") is None, "yq is not on PATH")
class SlowRecordsTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.home = self.root / "home"
        self.home.mkdir()
        self.records = self.home / CACHE / "dotfiles-checks"
        self.slow = sorted(Path(file).name for file in listed("SLOW_TESTS"))

    def worktree(self, name: str) -> Path:
        tree = self.root / name
        files = {file: "" for file in listed("TESTS")}
        files.update({file: FAKE for file in listed("SLOW_TESTS")})
        files.update(
            {
                str(SOURCE): "text\n",
                str(AGENT): "text\n",
                str(SKILLS / "track-issue/SKILL.md"): "text\n",
                "devbox.lock": "{}\n",
                "taskfiles/py/Taskfile.yaml": TASKFILE.read_text(),
            }
        )
        for file, text in files.items():
            path = tree / file
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)
        return tree

    def check(self, tree: Path, ok: bool = True) -> str:
        """Run the test task in a worktree and return its stderr."""
        proc = subprocess.run(
            ["task", "--dir", str(tree), "--taskfile", str(tree / "taskfiles/py/Taskfile.yaml"), "test"],
            check=False,
            env={**os.environ, "HOME": str(self.home)},
            capture_output=True,
            text=True,
        )
        self.assertEqual(proc.returncode == 0, ok, proc.stdout + proc.stderr)
        return proc.stderr

    def ran(self, tree: Path) -> list[str]:
        """Return the slow tests that ran since the last call."""
        log = tree / "ran"
        names = sorted(log.read_text().splitlines()) if log.exists() else []
        log.unlink(missing_ok=True)
        return names

    def test_a_pass_counts_in_every_worktree(self) -> None:
        x, y = self.worktree("x"), self.worktree("y")
        self.check(x)
        self.assertEqual(self.ran(x), self.slow)
        self.assertEqual(sorted(path.name for path in self.records.iterdir()), self.slow)
        for tree in (x, y):
            self.check(tree)
            self.assertEqual(self.ran(tree), [])

    def test_worktrees_with_other_sources_keep_their_records(self) -> None:
        x, y = self.worktree("x"), self.worktree("y")
        self.check(x)
        self.ran(x)
        text = (y / SOURCE).read_text()
        (y / SOURCE).write_text("changed\n")
        self.check(y)
        self.assertEqual(self.ran(y), self.slow)
        self.check(x)
        self.assertEqual(self.ran(x), [])
        (y / SOURCE).write_text(text)
        self.check(y)
        self.assertEqual(self.ran(y), [])

    def test_each_change_of_the_sources_runs_the_tests(self) -> None:
        tree = self.worktree("x")
        self.check(tree)
        self.ran(tree)
        changes = {
            "lock": lambda: (tree / "devbox.lock").write_text("{ }\n"),
            "agent": lambda: (tree / AGENT).write_text("changed\n"),
            "content": lambda: (tree / SKILLS / "track-issue/SKILL.md").write_text("changed\n"),
            "new file": lambda: (tree / SKILLS / "aven-ultrareview/.new").touch(),
            "rename": lambda: (tree / SOURCE).rename(tree / SOURCE.with_name("OTHER.md")),
            "new skill": lambda: (tree / SKILLS / "other").mkdir(),
        }
        for name, change in changes.items():
            with self.subTest(name):
                change()
                self.check(tree)
                self.assertEqual(self.ran(tree), self.slow)

    def test_bytecode_is_not_a_source(self) -> None:
        tree = self.worktree("x")
        self.check(tree)
        self.ran(tree)
        for parent in (SKILLS, SOURCE.parent / "scripts"):
            cache = tree / parent / "__pycache__"
            cache.mkdir()
            (cache / "module.pyc").touch()
        self.check(tree)
        self.assertEqual(self.ran(tree), [])

    def test_a_failure_leaves_no_record(self) -> None:
        tree = self.worktree("x")
        (tree / "during").write_text("raise SystemExit(1)")
        self.check(tree, ok=False)
        self.assertFalse(self.records.exists())

    def test_a_change_during_the_run_leaves_no_record(self) -> None:
        tree = self.worktree("x")
        (tree / "during").write_text(f"Path({str(SOURCE)!r}).write_text('changed')")
        self.assertIn("the sources changed during the run", self.check(tree))
        self.assertFalse(self.records.exists())

    def test_missing_source_fails(self) -> None:
        tree = self.worktree("x")
        (tree / "devbox.lock").unlink()
        self.check(tree, ok=False)
        self.assertFalse(self.records.exists())

    def test_a_record_that_cannot_be_written_does_not_fail_the_test(self) -> None:
        tree = self.worktree("x")
        self.records.parent.mkdir(parents=True)
        self.records.touch()
        self.assertIn("cannot record the pass", self.check(tree))
        self.assertEqual(self.ran(tree), self.slow)


if __name__ == "__main__":
    unittest.main()

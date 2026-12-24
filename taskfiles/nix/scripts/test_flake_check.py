"""Tests for the pass records of the flake-check task.

Each test copies taskfiles/nix/Taskfile.yaml, flake-check-key.sh, and
staged-tree.sh into a git repository in a temporary directory, and it
runs the flake-check task there. A fake `nix` first on PATH records each
check. HOME names a temporary directory, so no test reads or writes the
records of the user. The tests skip without `task` on PATH.

Run with: python3 test_flake_check.py.
"""

import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
FILES = (
    "scripts/staged-tree.sh",
    "taskfiles/nix/Taskfile.yaml",
    "taskfiles/nix/scripts/flake-check-key.sh",
)
CACHE = "Library/Caches" if sys.platform == "darwin" else ".cache"

# The second line of the version differs between runs, as the config
# files that Lix lists do. A check runs the script of $FAKE_DIR/during
# when the file exists.
FAKE_NIX = """\
#!/bin/sh
if [ "$1" = --version ]; then
  echo "nix (Lix, like Nix) $FAKE_VERSION"
  echo "User configuration files: $$"
  exit 0
fi
echo "$*" >>"$FAKE_DIR/checks"
if [ -e "$FAKE_DIR/during" ]; then
  . "$FAKE_DIR/during"
fi
"""


@unittest.skipIf(shutil.which("task") is None, "task is not on PATH")
class FlakeCheckTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()

        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        nix = bin_dir / "nix"
        nix.write_text(FAKE_NIX)
        nix.chmod(0o755)

        home = self.root / "home"
        home.mkdir()
        self.records = home / CACHE / "dotfiles-checks/flake-check"

        # The commit hook runs this test with STAGED_TREE set.
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_") and k != "STAGED_TREE"}
        self.env.update(
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_CONFIG_NOSYSTEM="1",
            FAKE_DIR=str(self.root),
            FAKE_VERSION="1",
            HOME=str(home),
            PATH=f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        )

        self.repo = self.root / "repo"
        for name in FILES:
            (self.repo / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(REPO_ROOT / name, self.repo / name)
        self.source = self.repo / "flake.nix"
        self.source.write_text("{ }\n")
        self.git("init", "-q")
        # By default, a commit starts git maintenance in the background.
        # The maintenance can still change files under .git after the
        # commit returns.
        self.git("config", "maintenance.auto", "false")
        self.git("add", ".")
        self.commit()

    def git(self, *args: str) -> str:
        return subprocess.run(
            ["git", "-C", str(self.repo), *args],
            env=self.env,
            check=True,
            stdout=subprocess.PIPE,
            text=True,
        ).stdout

    def commit(self) -> None:
        self.git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--no-verify", "-m", "c")

    def check(self, tree: Path | None = None, *, staged: bool = False, ok: bool = True) -> str:
        """Run the task in a worktree or on its staged tree and return its stderr."""
        command = ["task", "--taskfile", "taskfiles/nix/Taskfile.yaml", "--dir", ".", "flake-check"]
        proc = subprocess.run(
            ["scripts/staged-tree.sh", *command] if staged else command,
            check=False,
            cwd=tree or self.repo,
            env=self.env,
            capture_output=True,
            text=True,
        )
        self.assertEqual(proc.returncode == 0, ok, proc.stdout + proc.stderr)
        return proc.stderr

    def ran(self) -> bool:
        """Return whether Nix checked the flake since the last call."""
        log = self.root / "checks"
        ran = log.exists()
        log.unlink(missing_ok=True)
        return ran

    def test_a_pass_counts_in_another_worktree(self) -> None:
        self.check()
        self.assertTrue(self.ran())
        other = self.root / "other"
        self.git("worktree", "add", "-q", "--detach", str(other))
        for tree in (self.repo, other):
            self.check(tree)
            self.assertFalse(self.ran())

    def test_a_pass_with_uncommitted_changes_counts_for_the_commit(self) -> None:
        self.source.write_text("{ a = 1; }\n")
        (self.repo / "new.nix").write_text("1\n")
        self.git("add", "-N", "new.nix")
        self.check()
        self.assertTrue(self.ran())
        self.git("add", ".")
        self.check(staged=True)
        self.assertFalse(self.ran())
        self.commit()
        self.check()
        self.assertFalse(self.ran())

    def test_a_pass_on_the_staged_tree_counts_in_the_worktree(self) -> None:
        self.check(staged=True)
        self.assertTrue(self.ran())
        self.check()
        self.assertFalse(self.ran())

    def test_the_staged_tree_does_not_hold_unstaged_changes(self) -> None:
        self.source.write_text("{ a = 1; }\n")
        self.check()
        self.ran()
        self.check(staged=True)
        self.assertTrue(self.ran())

    def test_a_worktree_ignores_the_hash_of_a_staged_tree(self) -> None:
        self.env["STAGED_TREE"] = self.git("write-tree").strip()
        self.check()
        self.ran()
        self.source.write_text("{ a = 1; }\n")
        self.check()
        self.assertTrue(self.ran())

    def test_each_change_of_the_key_runs_the_check(self) -> None:
        self.check()
        self.ran()
        changes = {
            "content": lambda: self.source.write_text("{ a = 1; }\n"),
            "mode": lambda: self.source.chmod(0o755),
            "new file": lambda: ((self.repo / "new.nix").touch(), self.git("add", "-N", "new.nix")),
            "deleted file": lambda: (self.repo / "new.nix").unlink(),
            "nix version": lambda: self.env.update(FAKE_VERSION="2"),
        }
        for name, change in changes.items():
            with self.subTest(name):
                change()
                self.check()
                # Deleting the new file restores a tree that passed.
                self.assertEqual(self.ran(), name != "deleted file")

    def test_a_change_in_the_clock_tick_of_the_index_runs_the_check(self) -> None:
        # The times of the file equal the time of the index before and
        # after the change. The size does not change, so git finds the
        # change only when it reads the file.
        self.git("config", "core.trustctime", "false")
        tick = (10**18, 10**18)
        os.utime(self.source, ns=tick)
        self.git("add", ".")
        os.utime(self.repo / ".git/index", ns=tick)
        self.check()
        self.ran()
        self.source.write_text("{;}\n")
        os.utime(self.source, ns=tick)
        self.check()
        self.assertTrue(self.ran())

    def test_an_untracked_file_is_not_in_the_key(self) -> None:
        self.check()
        self.ran()
        (self.repo / "untracked.nix").touch()
        self.check()
        self.assertFalse(self.ran())

    def test_the_check_does_not_write_to_the_repository(self) -> None:
        # The repository already holds the objects of the uncommitted
        # change, and git freshens an object that it finds.
        self.source.write_text("{ a = 1; }\n")
        self.git("add", ".")
        self.commit()
        self.source.write_text("{ }\n")

        def state() -> dict[Path, tuple[int, bytes]]:
            files = (path for path in (self.repo / ".git").rglob("*") if path.is_file())
            return {path: (path.stat().st_mtime_ns, path.read_bytes()) for path in files}

        before = state()
        self.check()
        self.assertEqual(state(), before)

    def test_a_failure_leaves_no_record(self) -> None:
        (self.root / "during").write_text("exit 1\n")
        self.check(ok=False)
        self.assertFalse(self.records.exists())

    def test_a_change_during_the_run_leaves_no_record(self) -> None:
        (self.root / "during").write_text("echo '{ a = 1; }' >flake.nix\n")
        self.assertIn("the tree changed during the run", self.check())
        self.assertFalse(self.records.exists())

    def test_a_record_that_cannot_be_written_does_not_fail_the_check(self) -> None:
        self.records.parent.mkdir(parents=True)
        self.records.touch()
        self.assertIn("cannot record the pass", self.check())
        self.assertTrue(self.ran())

    def test_an_unknown_tree_runs_the_check_without_a_record(self) -> None:
        def no_index() -> None:
            (self.repo / ".git/index").unlink()

        def no_repository() -> None:
            shutil.rmtree(self.repo / ".git")

        for remove, message in ((no_index, "cannot hash the worktree"), (no_repository, "")):
            with self.subTest(remove.__name__):
                remove()
                for _ in range(2):
                    self.assertIn(message, self.check())
                    self.assertTrue(self.ran())
                self.assertFalse(self.records.exists())


if __name__ == "__main__":
    unittest.main()

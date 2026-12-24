"""Tests for staged-tree.sh.

Each test builds a git repository in a temporary directory and runs
staged-tree.sh there. A fake `git` first on PATH can change what one call
of `git checkout-index` reads before it runs the real git. A fake `sleep`
returns at once, so no test waits between attempts. The tests that make a
loose object unreadable skip as root, because root opens a mode 000 file.

Run with: python3 test_staged_tree.py.
"""

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "staged-tree.sh"
GIT = shutil.which("git")

# The fake counts the checkout-index calls in $FAKE_DIR/calls. Before
# call N, it sources the file $FAKE_DIR/call-N when the file exists.
FAKE_GIT = """\
#!/bin/sh
case " $* " in
*" checkout-index "*)
  echo call >>"$FAKE_DIR/calls"
  n=$(($(wc -l <"$FAKE_DIR/calls")))
  if [ -e "$FAKE_DIR/call-$n" ]; then
    . "$FAKE_DIR/call-$n"
  fi
  ;;
esac
exec "$REAL_GIT" "$@"
"""

FAKE_SLEEP = """\
#!/bin/sh
exit 0
"""


class StagedTreeTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        for name, text in (("git", FAKE_GIT), ("sleep", FAKE_SLEEP)):
            fake = bin_dir / name
            fake.write_text(text)
            fake.chmod(0o755)

        # A git hook sets variables such as GIT_DIR, which point git at
        # the repository of the hook. The test leaves out the config of
        # the user.
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        self.env.update(
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_CONFIG_NOSYSTEM="1",
            FAKE_DIR=str(self.root),
            REAL_GIT=GIT,
            PATH=f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        )

        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.git("init", "-q")

    def git(self, *args: str) -> str:
        proc = subprocess.run(
            [GIT, "-C", str(self.repo), *args],
            env=self.env,
            check=True,
            capture_output=True,
            text=True,
        )
        return proc.stdout.strip()

    def stage_files(self) -> None:
        # git exports A.md before z.txt, so a failure on z.txt leaves
        # part of the tree behind.
        for name, text in (("A.md", "a\n"), ("z.txt", "z\n")):
            (self.repo / name).write_text(text)
        self.git("add", "A.md", "z.txt")

    def lock_object(self) -> Path:
        """Make the loose object of z.txt unreadable."""
        if os.geteuid() == 0:
            self.skipTest("root opens a mode 000 file")
        oid = self.git("rev-parse", ":z.txt")
        obj = self.repo / ".git" / "objects" / oid[:2] / oid[2:]
        obj.chmod(0o000)
        return obj

    def before_call(self, n: int, script: str) -> None:
        (self.root / f"call-{n}").write_text(script)

    def export(self, command: str = "cat A.md z.txt") -> subprocess.CompletedProcess:
        return subprocess.run(
            [str(SCRIPT), "sh", "-c", command],
            check=False,
            cwd=self.repo,
            env=self.env,
            capture_output=True,
            text=True,
        )

    def calls(self) -> int:
        return len((self.root / "calls").read_text().splitlines())

    def test_retries_unreadable_object(self) -> None:
        self.stage_files()
        obj = self.lock_object()
        self.before_call(3, f"chmod 444 '{obj}'\n")

        proc = self.export()

        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stdout, "a\nz\n")
        self.assertEqual(self.calls(), 3)

    def test_fails_when_object_stays_unreadable(self) -> None:
        self.stage_files()
        self.lock_object()

        proc = self.export()

        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertEqual(proc.stdout, "")
        self.assertIn("unable to open loose object", proc.stderr)
        self.assertTrue(
            proc.stderr.endswith("staged-tree: git could not export the index; retry the commit\n"),
            proc.stderr,
        )
        self.assertEqual(self.calls(), 5)

    def test_passes_the_hash_of_the_staged_tree(self) -> None:
        self.stage_files()
        tree = self.git("write-tree")
        (self.repo / "A.md").write_text("unstaged\n")
        (self.repo / "new").touch()
        self.git("add", "-N", "new")

        proc = self.export('echo "$STAGED_TREE" && ls')

        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stdout.split(), [tree, "A.md", "z.txt"])

    def test_exports_the_tree_of_its_hash_when_the_index_changes(self) -> None:
        self.stage_files()
        tree = self.git("write-tree")
        # The index changes after the script hashed it.
        self.before_call(
            1,
            "echo changed >A.md\n"
            '(unset GIT_INDEX_FILE && "$REAL_GIT" add A.md)\n',
        )

        proc = self.export('echo "$STAGED_TREE" && cat A.md')

        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stdout, f"{tree}\na\n")
        self.assertNotEqual(self.git("write-tree"), tree)

    def test_a_retry_exports_the_same_tree(self) -> None:
        self.stage_files()
        tree = self.git("write-tree")
        obj = self.lock_object()
        self.before_call(
            1,
            "echo changed >A.md\n"
            '(unset GIT_INDEX_FILE && "$REAL_GIT" add A.md)\n',
        )
        self.before_call(2, f"chmod 444 '{obj}'\n")

        proc = self.export('echo "$STAGED_TREE" && cat A.md')

        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stdout, f"{tree}\na\n")
        self.assertEqual(self.calls(), 2)

    def test_retries_missing_index(self) -> None:
        self.stage_files()
        index = self.repo / ".git" / "index"
        hidden = index.rename(self.root / "hidden")
        sleep = self.root / "bin" / "sleep"
        sleep.write_text(f"#!/bin/sh\nmv '{hidden}' '{index}'\n")

        proc = self.export()

        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stdout, "a\nz\n")

    def test_fails_on_missing_index(self) -> None:
        proc = self.export()

        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertEqual(proc.stdout, "")
        self.assertTrue(
            proc.stderr.endswith("staged-tree: git could not export the index; retry the commit\n"),
            proc.stderr,
        )

    def test_fails_on_empty_index(self) -> None:
        self.git("read-tree", "--empty")

        proc = self.export()

        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertEqual(proc.stdout, "")
        self.assertEqual(proc.stderr, "staged-tree: git read an index with no entries; retry the commit\n")
        self.assertEqual(self.calls(), 1)


if __name__ == "__main__":
    unittest.main()

"""Tests for update-inventory.sh.

Each test copies update-inventory.sh, inventory.jq, and staged-tree.sh
into a git repository in a temporary directory, with the same layout as
this repository. It runs the script there with a fake `nix` first on
PATH. The copy of the script writes the README.md of the temporary
repository and not the README.md of this one.

Run with: python3 test_update_inventory.py.
"""

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS.parents[2]

README = """\
# Test

<!-- BEGIN INVENTORY -->
old inventory
<!-- END INVENTORY -->
"""

INVENTORY_JSON = (
    '{"host":{"platform":"linux","programs":[],"nixPackages":'
    '[{"name":"jq","homepage":"","version":"1.7","description":"JSON processor","license":"MIT"}]}}'
)

# FAKE_NIX_MODE picks what the fake nix does. "ok" writes progress lines
# to stderr and the inventory JSON to stdout, as a successful
# `nix eval --raw .#inventory` does. "fail" writes an error to stderr and
# exits 1.
FAKE_NIX = f"""\
#!/bin/sh
echo "fetching path input 'path:.'" >&2
if [ "$FAKE_NIX_MODE" = fail ]; then
  echo "error: syntax error, unexpected end of file at /tmp/x/hosts/shared.nix:1:9" >&2
  exit 1
fi
printf '%s' '{INVENTORY_JSON}'
"""


class UpdateInventoryTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

        self.repo = self.root / "repo"
        scripts = self.repo / "taskfiles" / "nix" / "scripts"
        scripts.mkdir(parents=True)
        for name in ("update-inventory.sh", "inventory.jq"):
            shutil.copy2(SCRIPTS / name, scripts / name)
        (self.repo / "scripts").mkdir()
        shutil.copy2(REPO_ROOT / "scripts" / "staged-tree.sh", self.repo / "scripts" / "staged-tree.sh")
        (self.repo / "README.md").write_text(README)
        self.script = scripts / "update-inventory.sh"

        self.git = [
            "git",
            "-C",
            str(self.repo),
            "-c",
            "user.name=t",
            "-c",
            "user.email=t@t",
            "-c",
            "commit.gpgsign=false",
        ]
        subprocess.run([*self.git, "init", "-q"], check=True)
        subprocess.run([*self.git, "add", "."], check=True)
        subprocess.run([*self.git, "commit", "-q", "--no-verify", "-m", "init"], check=True)

        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        nix = bin_dir / "nix"
        nix.write_text(FAKE_NIX)
        nix.chmod(0o755)

        self.env = {**os.environ, "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}"}
        for name in ("GIT_DIR", "GIT_INDEX_FILE", "GIT_WORK_TREE"):
            self.env.pop(name, None)

    def run_script(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [str(self.script), *args],
            check=False,
            cwd=self.repo,
            env={**self.env, **env},
            capture_output=True,
            text=True,
            timeout=60,
        )

    def assert_failed(self, proc: subprocess.CompletedProcess[str], message: str) -> None:
        self.assertNotEqual(proc.returncode, 0, proc.stderr)
        self.assertIn(message, proc.stderr)
        self.assertEqual((self.repo / "README.md").read_text(), README)

    def assert_succeeded(self, proc: subprocess.CompletedProcess[str]) -> None:
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stderr, "")
        readme = (self.repo / "README.md").read_text()
        self.assertNotIn("old inventory", readme)
        self.assertIn("| jq | 1.7 | JSON processor | MIT |", readme)

    def test_prints_nix_error(self) -> None:
        proc = self.run_script(FAKE_NIX_MODE="fail")
        self.assert_failed(proc, "error: syntax error, unexpected end of file")

    def test_staged_prints_nix_error(self) -> None:
        proc = self.run_script("--staged", FAKE_NIX_MODE="fail")
        self.assert_failed(proc, "error: syntax error, unexpected end of file")

    def test_staged_prints_export_error(self) -> None:
        # A missing index file reads as an empty index, so staged-tree.sh
        # retries and then fails with its own message.
        proc = self.run_script("--staged", GIT_INDEX_FILE=str(self.root / "no-such-index"))
        self.assert_failed(proc, "staged-tree: git read an index with no entries; retry the commit")

    def test_success_is_silent(self) -> None:
        self.assert_succeeded(self.run_script(FAKE_NIX_MODE="ok"))

    def test_staged_success_is_silent(self) -> None:
        self.assert_succeeded(self.run_script("--staged", FAKE_NIX_MODE="ok"))


if __name__ == "__main__":
    unittest.main()

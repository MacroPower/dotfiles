"""Tests for flake-pkg-diff.py.

Each test builds a git repository in a temporary directory and runs
flake-pkg-diff.py there with a fake `nix` first on PATH. A stub
`certifi` module stands in for the real package, so the tests run under
a plain python3 and do not reach the network.

Run with: python3 test_flake_pkg_diff.py.
"""

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "flake-pkg-diff.py"

FAKE_NIX = """\
#!/bin/sh
echo "error: assertion '(config.programs.wayprompt.enable)' failed" >&2
exit 1
"""


class FailedEvalTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

        self.repo = self.root / "repo"
        self.repo.mkdir()
        git = ["git", "-C", str(self.repo), "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"]
        subprocess.run([*git, "init", "-q"], check=True)
        (self.repo / "flake.lock").write_text("{}\n")
        subprocess.run([*git, "add", "flake.lock"], check=True)
        subprocess.run([*git, "commit", "-q", "--no-verify", "-m", "init"], check=True)

        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        nix = bin_dir / "nix"
        nix.write_text(FAKE_NIX)
        nix.chmod(0o755)

        stubs = self.root / "stubs"
        stubs.mkdir()
        (stubs / "certifi.py").write_text("def where():\n    return None\n")

        self.env = {
            **os.environ,
            "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
            "PYTHONPATH": str(stubs),
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        self.env.pop("SSL_CERT_FILE", None)

    def test_prints_nix_stderr(self) -> None:
        proc = subprocess.run(
            [sys.executable, str(SCRIPT)],
            cwd=self.repo,
            env=self.env,
            capture_output=True,
            text=True,
        )
        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertEqual(proc.stdout, "")
        self.assertIn("command failed: nix eval --raw", proc.stderr)
        self.assertIn("error: assertion '(config.programs.wayprompt.enable)' failed", proc.stderr)
        self.assertNotIn("Traceback", proc.stderr)


if __name__ == "__main__":
    unittest.main()

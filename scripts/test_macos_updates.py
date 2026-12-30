"""Tests for macos-updates.sh.

Each test runs the script with a fake `defaults` first on PATH. The fake
prints the preference that the test sets, in the format of macOS.

Run with: python3 test_macos_updates.py.
"""

import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "macos-updates.sh"

FAKE_DEFAULTS = """\
#!/bin/sh
[ "$*" = "read /Library/Preferences/com.apple.SoftwareUpdate RecommendedUpdates" ] || exit 2
cat "$FAKE_DIR/updates"
"""

UPDATES = """\
(
        {
        "Display Name" = "macOS 27.3.1";
        "Display Version" = "27.3.1";
        Identifier = "MSU_UPDATE_26C91_patch_27.3.1_major";
        MobileSoftwareUpdate = 1;
        "Product Key" = "MSU_UPDATE_26C91_patch_27.3.1_major";
    },
        {
        "Display Name" = Safari;
        "Display Version" = "27.3.1";
        Identifier = "Safari27.3.1TahoeAuto";
        "Product Key" = "142-84285";
    }
)
"""


class MacosUpdatesTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        fake = self.root / "bin" / "defaults"
        fake.parent.mkdir()
        fake.write_text(FAKE_DEFAULTS)
        fake.chmod(0o755)

    def run_script(self, updates: str | None) -> subprocess.CompletedProcess:
        if updates is not None:
            (self.root / "updates").write_text(updates)
        return subprocess.run(
            [str(SCRIPT)],
            check=False,
            env=os.environ
            | {
                "FAKE_DIR": str(self.root),
                "PATH": f"{self.root / 'bin'}{os.pathsep}{os.environ['PATH']}",
            },
            capture_output=True,
            text=True,
        )

    def test_updates(self) -> None:
        proc = self.run_script(UPDATES)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("\n\n  macOS 27.3.1\n  Safari 27.3.1\n\n", proc.stdout)

    def test_empty_list(self) -> None:
        proc = self.run_script("(\n)\n")
        self.assertEqual((proc.returncode, proc.stdout, proc.stderr), (0, "", ""))

    def test_missing_key(self) -> None:
        proc = self.run_script(None)
        self.assertEqual((proc.returncode, proc.stdout, proc.stderr), (0, "", ""))


if __name__ == "__main__":
    unittest.main()

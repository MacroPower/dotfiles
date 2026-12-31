"""Tests for spotlight-volume-blocker.sh.

Each test runs the script with a fake `mdutil` first on PATH. The fake
records its arguments. The text of the script runs through `/bin/sh -c`,
the same way as the launchd daemon runs it.

Run with: python3 test_spotlight_volume_blocker.py.
"""

import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "spotlight-volume-blocker.sh"

FAKE_MDUTIL = """\
#!/bin/sh
IFS="|"
echo "$*" >> "$FAKE_LOG"
exit "${FAKE_STATUS:-0}"
"""


class SpotlightVolumeBlockerTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.volumes = root / "Volumes"
        self.volumes.mkdir()
        self.log = root / "log"
        self.log.touch()
        self.bin = root / "bin"
        self.bin.mkdir()
        fake = self.bin / "mdutil"
        fake.write_text(FAKE_MDUTIL)
        fake.chmod(0o755)

    def run_script(self, status: int = 0) -> list[str]:
        subprocess.run(
            ["/bin/sh", "-c", SCRIPT.read_text(), "blocker", str(self.volumes)],
            check=False,
            env=os.environ
            | {
                "FAKE_LOG": str(self.log),
                "FAKE_STATUS": str(status),
                "PATH": f"{self.bin}{os.pathsep}{os.environ['PATH']}",
            },
        )
        return self.log.read_text().splitlines()

    def test_volumes(self) -> None:
        (self.volumes / "Backup").mkdir()
        (self.volumes / "Time Machine").mkdir()
        self.assertEqual(
            self.run_script(),
            [
                f"-i|off|{self.volumes}/Backup/",
                f"-i|off|{self.volumes}/Time Machine/",
            ],
        )

    def test_startup_volume(self) -> None:
        (self.volumes / "Backup").mkdir()
        (self.volumes / "Macintosh HD").symlink_to("/")
        self.assertEqual(self.run_script(), [f"-i|off|{self.volumes}/Backup/"])

    def test_failed_volume(self) -> None:
        (self.volumes / "Backup").mkdir()
        (self.volumes / "Share").mkdir()
        self.assertEqual(
            self.run_script(status=1),
            [f"-i|off|{self.volumes}/Backup/", f"-i|off|{self.volumes}/Share/"],
        )

    def test_no_volumes(self) -> None:
        self.assertEqual(self.run_script(), [])


if __name__ == "__main__":
    unittest.main()

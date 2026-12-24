"""Tests for dagger-engine-ready.sh.

Each test runs the script with a DAGGER_ENGINE value. A Unix socket that
the test binds stands in for the socket that Lima forwards. The tests
need an `nc` that takes -z and -U, such as the netcat of OpenBSD or of
macOS, and skip without one. A fake `nc` first on PATH records each call
for the tests that expect no probe.

Run with: python3 test_dagger_engine_ready.py.
"""

import os
import shutil
import socket
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "dagger-engine-ready.sh"

FAKE_NC = """\
#!/bin/sh
echo "$@" >>"$FAKE_DIR/nc-calls"
exit 1
"""


class DaggerEngineReadyTest(unittest.TestCase):
    def setUp(self) -> None:
        # The path of a Unix socket must fit in about 100 bytes, so the
        # directory comes from /tmp and not from TMPDIR.
        tmp = tempfile.TemporaryDirectory(dir="/tmp")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.socket = self.root / "engine.sock"

    def run_script(self, engine: str | None, path: str | None = None) -> subprocess.CompletedProcess:
        env = {k: v for k, v in os.environ.items() if k != "DAGGER_ENGINE"}
        env["FAKE_DIR"] = str(self.root)
        if engine is not None:
            env["DAGGER_ENGINE"] = engine
        if path is not None:
            env["PATH"] = path
        return subprocess.run(
            [str(SCRIPT)],
            check=False,
            env=env,
            capture_output=True,
            text=True,
        )

    def fake_nc_path(self) -> str:
        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        fake = bin_dir / "nc"
        fake.write_text(FAKE_NC)
        fake.chmod(0o755)
        return f"{bin_dir}{os.pathsep}{os.environ['PATH']}"

    def require_nc(self) -> None:
        if shutil.which("nc") is None:
            self.skipTest("no nc on PATH")

    def listen(self) -> socket.socket:
        server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.addCleanup(server.close)
        server.bind(str(self.socket))
        server.listen(1)
        return server

    def assert_hint(self, proc: subprocess.CompletedProcess) -> None:
        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertIn(f"no Dagger engine accepts connections on {self.socket}", proc.stderr)
        self.assertIn("limactl start", proc.stderr)
        self.assertIn("DAGGER_ENGINE= task check:ci", proc.stderr)

    def test_skips_probe_without_engine(self) -> None:
        for engine in (None, ""):
            with self.subTest(engine=engine):
                proc = self.run_script(engine, self.fake_nc_path() if engine is None else None)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertEqual(proc.stderr, "")
        self.assertFalse((self.root / "nc-calls").exists())

    def test_skips_probe_for_other_schemes(self) -> None:
        path = self.fake_nc_path()
        for engine in ("tcp://127.0.0.1:18412", "cloud", "image://registry.dagger.io/engine"):
            with self.subTest(engine=engine):
                proc = self.run_script(engine, path)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertEqual(proc.stderr, "")
        self.assertFalse((self.root / "nc-calls").exists())

    def test_passes_when_engine_listens(self) -> None:
        self.require_nc()
        self.listen()

        proc = self.run_script(f"unix://{self.socket}")

        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stderr, "")

    def test_fails_without_socket(self) -> None:
        self.require_nc()

        self.assert_hint(self.run_script(f"unix://{self.socket}"))

    def test_fails_on_stale_socket(self) -> None:
        """A socket file that nothing listens on fails the probe."""
        self.require_nc()
        self.listen().close()
        self.assertTrue(self.socket.is_socket())

        self.assert_hint(self.run_script(f"unix://{self.socket}"))


if __name__ == "__main__":
    unittest.main()

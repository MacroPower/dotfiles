"""Tests for check-pkg-update.py.

Each test runs the script on a repository in a temporary directory. The
tests skip without `yq` on PATH.

Run with: python3 test_check_pkg_update.py.
"""

import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "check-pkg-update.py"


@unittest.skipIf(shutil.which("yq") is None, "yq is not on PATH")
class CheckPkgUpdateTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.write("pkgs/foo.nix", "{ }\n")
        self.write("pkgs/foo-update.sh", "#!/bin/sh\n")
        self.write_task("      - bash pkgs/foo-update.sh\n")

    def write(self, path: str, text: str) -> None:
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)

    def write_task(self, cmds: str, name: str = "pkg:update") -> None:
        self.write(
            "taskfiles/nix/Taskfile.yaml",
            f'version: "3"\ntasks:\n  {name}:\n    cmds:\n{cmds}',
        )

    def run_script(self) -> subprocess.CompletedProcess:
        return subprocess.run(
            [sys.executable, str(SCRIPT), str(self.root)],
            check=False,
            capture_output=True,
            text=True,
        )

    def assert_faults(self, *want: str) -> None:
        proc = self.run_script()
        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertEqual(
            proc.stderr.splitlines(), [f"check-pkg-update: {fault}" for fault in want]
        )

    def test_passes_when_the_task_runs_each_script(self) -> None:
        proc = self.run_script()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stderr, "")

    def test_reports_a_script_without_a_command(self) -> None:
        self.write("pkgs/bar.nix", "{ }\n")
        self.write("pkgs/bar-update.sh", "#!/bin/sh\n")
        self.assert_faults("the pkg:update task does not run pkgs/bar-update.sh")

    def test_reports_a_command_without_a_script(self) -> None:
        self.write_task("      - bash pkgs/foo-update.sh\n      - bash pkgs/gone-update.sh\n")
        self.assert_faults(
            "the pkg:update task runs pkgs/gone-update.sh, which the repository does not hold"
        )

    def test_reports_an_entry_of_another_form(self) -> None:
        for entry, shown in (
            ("cmd: bash pkgs/foo-update.sh", "{'cmd': 'bash pkgs/foo-update.sh'}"),
            ("./pkgs/foo-update.sh", "'./pkgs/foo-update.sh'"),
            ("bash pkgs/foo-update.sh --force", "'bash pkgs/foo-update.sh --force'"),
        ):
            with self.subTest(entry=entry):
                self.write_task(f"      - bash pkgs/foo-update.sh\n      - {entry}\n")
                self.assert_faults(
                    f"the pkg:update task holds the entry {shown}, "
                    "want a string of the form `bash pkgs/<name>-update.sh`"
                )

    def test_reports_a_missing_task(self) -> None:
        self.write_task("      - bash pkgs/foo-update.sh\n", name="other")
        self.assert_faults(
            "taskfiles/nix/Taskfile.yaml does not define the pkg:update task with a cmds list"
        )

    def test_reports_the_missing_package_file_of_a_script(self) -> None:
        (self.root / "pkgs/foo.nix").unlink()
        self.assert_faults("pkgs/foo-update.sh updates pkgs/foo.nix, which the repository does not hold")

    def test_reports_each_missing_file_that_a_script_names(self) -> None:
        for path in ("$DIRNAME/extra.nix", "${DIRNAME}/extra.nix", '"$DIRNAME"/extra.nix'):
            with self.subTest(path=path):
                self.write("pkgs/foo-update.sh", f"sed -i s/a/b/ {path}\n")
                self.assert_faults(
                    "pkgs/foo-update.sh updates pkgs/extra.nix, which the repository does not hold"
                )

    def test_reports_a_pinned_version_without_a_script(self) -> None:
        self.write("pkgs/bar.nix", '{\n  pname = "bar";\n  version = "1.0.0";\n}\n')
        self.assert_faults("pkgs/bar.nix pins a version, but no update script updates it")

    def test_passes_when_a_script_updates_each_pinned_version(self) -> None:
        self.write("pkgs/foo.nix", 'let\n  version = "1.0.0";\nin\n{ }\n')
        self.write("pkgs/extra.nix", '{\n  version = "1.0.0";\n}\n')
        self.write("pkgs/foo-update.sh", 'EXTRA="$DIRNAME/extra.nix"\n')
        proc = self.run_script()
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_ignores_a_file_that_pins_no_version(self) -> None:
        for line in (
            "inherit version;",
            "version = src.version;",
            'version = "${src.version}-patched";',
            'pythonVersion = "3.11";',
        ):
            with self.subTest(line=line):
                self.write("pkgs/bar.nix", f"{{\n  {line}\n}}\n")
                proc = self.run_script()
                self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_ignores_other_paths_of_a_script(self) -> None:
        self.write("pkgs/foo-update.sh", "cat $DIRNAME/../flake.nix $DIRNAME/foo.nix.bak $DIRNAME/x.json\n")
        proc = self.run_script()
        self.assertEqual(proc.returncode, 0, proc.stderr)


if __name__ == "__main__":
    unittest.main()

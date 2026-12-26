"""Tests for the hosts task and its records.

Each test copies taskfiles/nix/Taskfile.yaml, flake_hosts.py, and
flake-check-key.sh into a git repository in a temporary directory, and it
runs the hosts task there. A fake `nix` first on PATH takes the hosts from
the directories of the tree and logs each evaluation. HOME names a
temporary directory, so no test reads or writes the records of the user.
The tests skip without `task` on PATH.

Run with: python3 test_flake_hosts.py.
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
    "taskfiles/nix/Taskfile.yaml",
    "taskfiles/nix/scripts/flake_hosts.py",
    "taskfiles/nix/scripts/flake-check-key.sh",
)
CACHE = "Library/Caches" if sys.platform == "darwin" else ".cache"

# A tree holds each host as the file hosts/<kind>/<name>. The derivation of
# a host is the text of that file, and the text "broken" fails the
# evaluation. Copying the tree runs the file $FAKE_DIR/during when it exists.
FAKE_NIX = f"""\
#!{sys.executable}
import json, os, re, shutil, subprocess, sys, tempfile
from pathlib import Path

fake = Path(os.environ["FAKE_DIR"])
args = sys.argv[1:]
if args == ["--version"]:
    print("nix (Lix, like Nix) 1")
elif args[:2] == ["flake", "metadata"]:
    copy = Path(tempfile.mkdtemp(dir=fake / "store"))
    if rev := re.search(r"[?]rev=(.*)", args[-1]):
        archive = subprocess.run(["git", "archive", rev[1]], check=True, capture_output=True).stdout
        subprocess.run(["tar", "-x", "-C", copy], input=archive, check=True)
    else:
        files = subprocess.run(["git", "ls-files", "-z"], check=True, capture_output=True, text=True).stdout
        for file in filter(os.path.exists, files.split("\\0")):
            (copy / file).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy(file, copy / file)
    if (fake / "during").exists():
        subprocess.run(["sh", fake / "during"], check=True)
    print(json.dumps({{"path": str(copy)}}))
elif "--expr" in args:
    source = Path(re.search(r'getFlake "(.*)"', args[-1])[1])
    hosts = sorted((source / "hosts").glob("*/*"))
    print(json.dumps([[path.parent.name, path.name] for path in hosts]))
else:
    source, kind, name, attr = re.fullmatch(r'(.*)#(\\w+)[.]"(.*?)"[.](.*)', args[-1]).groups()
    with open(fake / "evals", "a") as log:
        log.write(f"{{name}} {{attr}}\\n")
    text = (Path(source) / "hosts" / kind / name).read_text().strip()
    if text == "broken":
        sys.exit("error: assertion failed")
    print(f"/nix/store/{{text}}.drv", end="")
"""

MAC = "me@Mac"


@unittest.skipIf(shutil.which("task") is None, "task is not on PATH")
class HostsTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        (self.root / "store").mkdir()

        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        nix = bin_dir / "nix"
        nix.write_text(FAKE_NIX)
        nix.chmod(0o755)

        home = self.root / "home"
        home.mkdir()
        self.records = home / CACHE / "dotfiles-checks/hosts"

        # A commit hook sets GIT_DIR and GIT_INDEX_FILE.
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        for role in ("AUTHOR", "COMMITTER"):
            self.env.update({f"GIT_{role}_NAME": "t", f"GIT_{role}_EMAIL": "t@t"})
        self.env.update(
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_CONFIG_NOSYSTEM="1",
            FAKE_DIR=str(self.root),
            HOME=str(home),
            PATH=f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
            PYTHONDONTWRITEBYTECODE="1",
        )

        self.repo = self.root / "repo"
        for name in FILES:
            (self.repo / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(REPO_ROOT / name, self.repo / name)
        self.git("init", "-q", "-b", "master")
        # By default, a commit starts git maintenance in the background.
        self.git("config", "maintenance.auto", "false")
        self.mac = self.host("darwinConfigurations", MAC, "mac-1")
        self.vm = self.host("nixosConfigurations", "vm", "vm-1")
        self.dev = self.host("homeConfigurations", "dev", "dev-1")
        self.commit()
        self.git("checkout", "-q", "-b", "topic")

    def host(self, kind: str, name: str, drv: str) -> Path:
        path = self.repo / "hosts" / kind / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(f"{drv}\n")
        return path

    def git(self, *args: str, cwd: Path | None = None) -> str:
        return subprocess.run(
            ["git", *args], cwd=cwd or self.repo, env=self.env, check=True, stdout=subprocess.PIPE, text=True
        ).stdout.strip()

    def commit(self) -> str:
        self.git("add", ".")
        self.git("commit", "-q", "--no-verify", "--allow-empty", "-m", "c")
        return self.git("rev-parse", "HEAD")

    def hosts(
        self, *args: str, force: bool = False, tree: Path | None = None, ok: bool = True
    ) -> tuple[dict[str, tuple[str, ...]], str]:
        """Run the task and return the status and the derivation of each host, and stderr."""
        command = ["task", "--taskfile", "taskfiles/nix/Taskfile.yaml", "--dir", ".", "hosts"]
        command += ["--force"] if force else []
        proc = subprocess.run(
            [*command, "--", *args], check=False, cwd=tree or self.repo, env=self.env, capture_output=True, text=True
        )
        self.assertEqual(proc.returncode == 0, ok, proc.stdout + proc.stderr)
        rows = [line.split() for line in proc.stdout.splitlines()]
        return {name: (status, *drv) for status, name, *drv in rows}, proc.stderr

    def evals(self) -> list[str]:
        """Return the evaluations since the last call."""
        log = self.root / "evals"
        lines = log.read_text().splitlines() if log.exists() else []
        log.unlink(missing_ok=True)
        return lines

    def test_marks_the_hosts_that_differ_from_the_merge_base(self) -> None:
        self.vm.write_text("vm-2\n")
        self.commit()
        # An uncommitted change counts, and so does a new file that git tracks.
        self.dev.write_text("dev-2\n")
        self.host("nixosConfigurations", "nas", "nas-1")
        self.git("add", "-N", ".")
        # A later commit of master is not the merge base.
        other = self.root / "master"
        self.git("worktree", "add", "-q", str(other), "master")
        (other / "hosts/darwinConfigurations" / MAC).write_text("mac-2\n")
        self.git("commit", "-q", "--no-verify", "-a", "-m", "c", cwd=other)

        self.assertEqual(
            self.hosts()[0],
            {
                MAC: ("same", "/nix/store/mac-1.drv"),
                "vm": ("changed", "/nix/store/vm-2.drv"),
                "dev": ("changed", "/nix/store/dev-2.drv"),
                "nas": ("new", "/nix/store/nas-1.drv"),
            },
        )
        self.assertIn(f"{MAC} config.system.build.toplevel.drvPath", evals := self.evals())
        self.assertIn("vm config.system.build.toplevel.drvPath", evals)
        self.assertIn("dev activationPackage.drvPath", evals)

    def test_base_names_another_revision(self) -> None:
        self.vm.write_text("vm-2\n")
        head = self.commit()
        self.assertEqual(self.hosts("vm")[0]["vm"][0], "changed")
        rows, stderr = self.hosts("--base", "HEAD", "vm")
        self.assertEqual(rows["vm"][0], "same")
        self.assertIn(head, stderr)

    def test_a_host_that_only_the_base_has_is_removed(self) -> None:
        self.vm.unlink()
        self.assertEqual(self.hosts("vm")[0], {"vm": ("removed",)})

    def test_evaluates_only_the_named_hosts(self) -> None:
        self.assertEqual(list(self.hosts(MAC)[0]), [MAC])
        self.assertEqual({line.split()[0] for line in self.evals()}, {MAC})

    def test_an_unknown_host_fails_and_names_the_hosts(self) -> None:
        rows, stderr = self.hosts("Mac", "vm", ok=False)
        self.assertEqual(rows, {})
        self.assertIn("unknown host: Mac\n", stderr)
        self.assertIn(f"The hosts are: {MAC}, dev, vm", stderr)
        self.assertEqual(self.evals(), [])

    def test_an_equal_tree_reads_the_records(self) -> None:
        self.vm.write_text("vm-2\n")
        rows, _ = self.hosts()
        # The two trees hold three hosts each.
        self.assertEqual(len(self.evals()), 6)
        self.commit()
        other = self.root / "other"
        self.git("worktree", "add", "-q", "--detach", str(other))
        shutil.rmtree(self.root / "store")
        for tree in (self.repo, other):
            self.assertEqual(self.hosts(tree=tree)[0], rows)
            self.assertEqual(self.evals(), [])

    def test_a_tree_equal_to_the_base_evaluates_each_host_one_time(self) -> None:
        self.assertEqual({row[0] for row in self.hosts()[0].values()}, {"same"})
        self.assertEqual(len(self.evals()), 3)

    def test_a_change_of_the_tree_evaluates_only_the_working_tree(self) -> None:
        self.hosts("vm")
        self.evals()
        self.vm.write_text("vm-2\n")
        self.assertEqual(self.hosts("vm")[0]["vm"], ("changed", "/nix/store/vm-2.drv"))
        self.assertEqual(len(self.evals()), 1)

    def test_force_evaluates_again(self) -> None:
        self.hosts("vm")
        self.evals()
        self.hosts("vm", force=True)
        self.assertEqual(len(self.evals()), 2)

    def test_a_host_that_does_not_evaluate_fails_the_task(self) -> None:
        self.mac.write_text("broken\n")
        for _ in range(2):
            rows, stderr = self.hosts(ok=False)
            self.assertEqual(rows[MAC], ("failed",))
            # The other hosts still evaluate.
            self.assertEqual(rows["vm"], ("same", "/nix/store/vm-1.drv"))
            self.assertIn("error: assertion failed", stderr)
            # The task does not record a failure, so the second run repeats it.
            self.assertIn(MAC, {line.split()[0] for line in self.evals()})

    def test_a_host_that_does_not_evaluate_at_the_base_is_changed(self) -> None:
        self.vm.write_text("broken\n")
        base = self.commit()
        self.vm.write_text("vm-2\n")
        rows, stderr = self.hosts("--base", base, "vm")
        self.assertEqual(rows["vm"], ("changed", "/nix/store/vm-2.drv"))
        self.assertIn(f"vm does not evaluate at {base}", stderr)

    def test_a_change_during_the_copy_fails_without_a_record(self) -> None:
        self.vm.write_text("vm-2\n")
        (self.root / "during").write_text(f"echo vm-3 >'{self.vm}'\n")
        _, stderr = self.hosts("vm", ok=False)
        self.assertIn("the tree changed while Nix copied it", stderr)
        self.assertFalse(self.records.exists())

    def test_an_unknown_tree_evaluates_without_a_record(self) -> None:
        # The key script copies the index into TMPDIR.
        self.env["TMPDIR"] = str(self.root / "missing")
        for drv in ("vm-2", "vm-3"):
            self.vm.write_text(f"{drv}\n")
            rows, stderr = self.hosts("vm")
            self.assertEqual(rows["vm"], ("changed", f"/nix/store/{drv}.drv"))
            self.assertIn("cannot hash the worktree", stderr)
        # Only the base has a key, so every record lies in its directory.
        self.assertEqual([path.is_dir() for path in self.records.iterdir()], [True])

    def test_an_unknown_base_fails_with_the_error_of_git(self) -> None:
        rows, stderr = self.hosts("--base", "nope", ok=False)
        self.assertEqual(rows, {})
        self.assertIn("command failed: git rev-parse --verify nope^{commit}\nfatal: ", stderr)
        self.assertNotIn("Traceback", stderr)
        self.assertEqual(self.evals(), [])

    def test_a_record_that_cannot_be_written_does_not_fail_the_task(self) -> None:
        self.records.parent.mkdir(parents=True)
        self.records.touch()
        rows, stderr = self.hosts("vm")
        self.assertEqual(rows["vm"][0], "same")
        self.assertIn("cannot record the result", stderr)


if __name__ == "__main__":
    unittest.main()

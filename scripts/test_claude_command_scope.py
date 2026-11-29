"""Tests for claude-command-scope.sh and claude-command-daemon.sh.

Each test fills the placeholders of the scripts with the tools on PATH and
with small limits. It then runs the scripts under the systemd user manager
of the caller. The scopes of the tests sit in a slice of their own, and each
test stops that slice when it ends. The tests skip when the caller has no
user bus.

Run with: python3 test_claude_command_scope.py.
"""

import os
import pwd
import shlex
import shutil
import signal
import socket
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "claude-command-scope.sh"
DAEMON_SCRIPT = Path(__file__).resolve().parent / "claude-command-daemon.sh"
BASH = shutil.which("bash")
TOOLS = {
    "busctl": shutil.which("busctl"),
    "systemdRun": shutil.which("systemd-run"),
    "systemctl": shutil.which("systemctl"),
    "setsid": shutil.which("setsid"),
    "tail": shutil.which("tail"),
}
SLICE = f"commandscopetest{os.getpid()}.slice"
DAEMON_SLICE = SLICE.removesuffix(".slice") + "-daemons.slice"
TASKS_MAX = 64
MEMORY_MAX = 256 * 1024 * 1024

# writeShellApplication puts these lines before the text of the script.
HEADER = f"#!{BASH}\nset -o errexit\nset -o nounset\nset -o pipefail\n"


def has_user_bus() -> bool:
    if None in TOOLS.values():
        return False
    result = subprocess.run(
        [TOOLS["systemctl"], "--user", "is-system-running"],
        capture_output=True,
        text=True,
        check=False,
    )
    return result.stdout.strip() in ("running", "degraded")


def own_cgroup() -> str:
    return Path("/proc/self/cgroup").read_text().strip().split(":", 2)[2]


@unittest.skipUnless(has_user_bus(), "no systemd user bus")
class CommandScopeTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.addCleanup(self.stop_slice)

        self.script = self.fill(SCRIPT, "claude-command-scope")
        self.daemon = self.fill(DAEMON_SCRIPT, "claude-command-daemon")
        self.env = dict(os.environ, SHELL=BASH)

    def fill(self, source: Path, name: str) -> Path:
        text = source.read_text()
        values = dict(TOOLS)
        values.update(
            bash=BASH,
            slice=SLICE,
            daemonSlice=DAEMON_SLICE,
            tasksMax=str(TASKS_MAX),
            memoryMax=str(MEMORY_MAX),
        )
        for key, value in values.items():
            text = text.replace(f"@{key}@", value)
        path = self.root / name
        path.write_text(HEADER + text)
        path.chmod(0o755)
        return path

    def stale_bus_env(self) -> dict[str, str]:
        """Returns an environment whose user bus socket has no listener.

        The socket file stays behind in this way when the user manager
        exits, so a connection to it fails.
        """
        runtime_dir = self.root / "stale"
        runtime_dir.mkdir()
        bus = runtime_dir / "bus"
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.addCleanup(sock.close)
        sock.bind(str(bus))
        return dict(
            self.env,
            XDG_RUNTIME_DIR=str(runtime_dir),
            DBUS_SESSION_BUS_ADDRESS=f"unix:path={bus}",
        )

    def stop_slice(self) -> None:
        subprocess.run(
            [TOOLS["systemctl"], "--user", "stop", SLICE],
            capture_output=True,
            check=False,
        )

    def run_command(
        self, command: str, **kwargs: object
    ) -> subprocess.CompletedProcess[str]:
        kwargs.setdefault("env", self.env)
        return subprocess.run(
            [str(self.script), command],
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
            **kwargs,
        )

    def wait_for_exit(self, pid: int, seconds: float = 20) -> bool:
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline:
            try:
                state = (
                    Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[0]
                )
            except FileNotFoundError:
                return True
            if state == "Z":
                return True
            time.sleep(0.2)
        return False

    def test_placeholders_filled(self) -> None:
        for path in (self.script, self.daemon):
            text = path.read_text()
            names = (*TOOLS, "bash", "slice", "daemonSlice", "tasksMax", "memoryMax")
            for name in names:
                self.assertNotIn(f"@{name}@", text, path.name)

    def test_runs_command_in_capped_scope(self) -> None:
        result = self.run_command(
            'cg=$(cut -d: -f3 /proc/self/cgroup); echo "$cg";'
            ' cat "/sys/fs/cgroup$cg/pids.max" "/sys/fs/cgroup$cg/memory.max"'
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        cgroup, pids_max, memory_max = result.stdout.split()
        self.assertIn(f"/{SLICE}/claude-command-", cgroup)
        self.assertTrue(cgroup.endswith(".scope"), cgroup)
        self.assertEqual(int(pids_max), TASKS_MAX)
        self.assertEqual(int(memory_max), MEMORY_MAX)

    def test_passes_output_and_exit_status(self) -> None:
        result = self.run_command("echo out; echo err >&2; exit 7")
        self.assertEqual(result.returncode, 7)
        self.assertEqual(result.stdout, "out\n")
        self.assertEqual(result.stderr, "err\n")

    def test_keeps_shell_expansions(self) -> None:
        result = self.run_command(
            'x=/a/b; echo "${x##*/}" "${UNSET_PROBE:-fallback}";'
            ' [ "$$" -gt 1 ] && echo pid'
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines(), ["b fallback", "pid"])
        daemon = subprocess.run(
            [str(self.daemon), BASH, "-c", 'x=/a/b; echo "${x##*/}"'],
            env=self.env,
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )
        self.assertEqual(daemon.stdout, "b\n", daemon.stderr)

    def test_runs_bash_or_zsh_from_shell(self) -> None:
        # bash sets BASH to the path that started it, so a link named
        # bash shows which path the script ran.
        link = self.root / "bin" / "bash"
        link.parent.mkdir()
        link.symlink_to(BASH)
        result = self.run_command('echo "$BASH"', env=dict(self.env, SHELL=str(link)))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), str(link))

    def test_falls_back_to_bash_for_other_shell(self) -> None:
        # The fish program fails when the script runs it in place of bash.
        fish = self.root / "fish"
        fish.write_text("#!/bin/sh\necho wrong shell\nexit 9\n")
        fish.chmod(0o755)
        cases = {
            "fish": str(fish),
            "sh": "/bin/sh",
            "missing bash": str(self.root / "missing" / "bash"),
        }
        for name, shell in cases.items():
            with self.subTest(name):
                env = dict(self.env, SHELL=shell)
                result = self.run_command('echo "$BASH"', env=env)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout.strip(), BASH)

    def test_unset_shell_runs_login_shell_or_bash(self) -> None:
        # bash sets SHELL to the login shell of the user when the
        # environment does not hold it. So the script picks that shell
        # when it is bash or zsh.
        login_shell = pwd.getpwuid(os.getuid()).pw_shell
        expected = BASH
        if Path(login_shell).name in ("bash", "zsh") and os.access(
            login_shell, os.X_OK
        ):
            expected = login_shell
        env = dict(self.env)
        env.pop("SHELL")
        # Each shell sets $0 to the path that started it.
        result = self.run_command('echo "$0"', env=env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), expected)

    def test_daemon_without_arguments_prints_usage(self) -> None:
        result = subprocess.run(
            [str(self.daemon)],
            env=self.env,
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )
        self.assertEqual(result.returncode, 2)
        self.assertEqual(result.stdout, "")
        self.assertIn("usage: claude-command-daemon PROGRAM", result.stderr)

    def test_keeps_directory_environment_and_stdin(self) -> None:
        env = dict(self.env, COMMAND_SCOPE_PROBE="kept value")
        result = self.run_command(
            'pwd; printf "%s\\n" "$COMMAND_SCOPE_PROBE"; cat',
            env=env,
            cwd=self.root,
            input="from stdin\n",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(
            result.stdout.splitlines(),
            [str(self.root.resolve()), "kept value", "from stdin"],
        )

    def test_stops_leftover_process_after_exit(self) -> None:
        pid_file = self.root / "pid"
        result = self.run_command(
            f"sleep 300 </dev/null >/dev/null 2>&1 & echo $! >{pid_file}"
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        pid = int(pid_file.read_text())
        self.assertTrue(self.wait_for_exit(pid), f"sleep {pid} still runs")

    def test_stops_leftover_process_after_kill(self) -> None:
        pid_file = self.root / "pid"
        # The leftover sleep starts a session of its own, so the kill of
        # the process tree does not reach it.
        command = (
            "setsid sleep 300 </dev/null >/dev/null 2>&1 &"
            f" echo $! >{pid_file}.tmp; mv {pid_file}.tmp {pid_file}; sleep 300"
        )
        proc = subprocess.Popen(
            [str(self.script), command],
            env=self.env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        self.addCleanup(proc.wait)
        self.addCleanup(lambda: proc.poll() is None and proc.kill())
        deadline = time.monotonic() + 20
        while not pid_file.exists() and time.monotonic() < deadline:
            time.sleep(0.1)
        pid = int(pid_file.read_text())
        proc.kill()
        proc.wait()
        self.assertTrue(self.wait_for_exit(pid), f"sleep {pid} still runs")

    def test_task_cap_stops_fork_flood(self) -> None:
        python = shutil.which("python3")
        flood = (
            "import subprocess\n"
            "children = []\n"
            "try:\n"
            "    for _ in range(200):\n"
            "        children.append(subprocess.Popen(['sleep', '30']))\n"
            "except BlockingIOError:\n"
            "    print('capped', len(children))\n"
        )
        result = self.run_command(f"{python} -c {shlex.quote(flood)}")
        self.assertEqual(result.returncode, 0, result.stderr)
        word, count = result.stdout.split()
        self.assertEqual(word, "capped")
        self.assertLess(int(count), TASKS_MAX)

    def test_memory_cap_stops_scope(self) -> None:
        python = shutil.which("python3")
        result = self.run_command(
            f"sleep 300 & {python} -c 'b = bytearray({2 * MEMORY_MAX})'; wait"
        )
        self.assertIn(result.returncode, (-signal.SIGTERM, -signal.SIGKILL))

    def test_runs_without_scope_when_bus_is_missing(self) -> None:
        runtime_dir = self.root / "runtime"
        runtime_dir.mkdir()
        env = dict(self.env, XDG_RUNTIME_DIR=str(runtime_dir))
        env.pop("DBUS_SESSION_BUS_ADDRESS", None)
        result = self.run_command("cut -d: -f3 /proc/self/cgroup; exit 3", env=env)
        self.assertEqual(result.returncode, 3)
        self.assertEqual(result.stdout.strip(), own_cgroup())

    def test_runs_without_scope_when_bus_is_stale(self) -> None:
        env = self.stale_bus_env()
        result = self.run_command("cut -d: -f3 /proc/self/cgroup; exit 3", env=env)
        self.assertEqual(result.returncode, 3, result.stderr)
        self.assertEqual(result.stdout.strip(), own_cgroup())

    def test_description_omits_command(self) -> None:
        systemctl = TOOLS["systemctl"]
        result = self.run_command(
            "unit=$(cut -d: -f3 /proc/self/cgroup); unit=${unit##*/};"
            f' {systemctl} --user show -p Description --value "$unit"'
            " # secret-marker"
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), "Claude Code command")

    def test_daemon_outlives_command(self) -> None:
        pid_file = self.root / "pid"
        # The program forks a daemon and exits, as `playwright-cli open`
        # does.
        program = f"setsid sleep 300 </dev/null >/dev/null 2>&1 & echo $! >{pid_file}"
        result = self.run_command(
            "cut -d: -f3 /proc/self/cgroup;"
            f" {self.daemon} {BASH} -c {shlex.quote(program)}"
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        command_cgroup = Path("/sys/fs/cgroup" + result.stdout.strip())
        pid = int(pid_file.read_text())
        self.addCleanup(lambda: os.kill(pid, signal.SIGKILL))
        deadline = time.monotonic() + 20
        while command_cgroup.exists() and time.monotonic() < deadline:
            time.sleep(0.2)
        self.assertFalse(command_cgroup.exists(), "command scope still runs")

        self.assertFalse(self.wait_for_exit(pid, seconds=1), "daemon stopped")
        cgroup = Path(f"/proc/{pid}/cgroup").read_text().strip().split(":", 2)[2]
        self.assertIn(f"/{SLICE}/{DAEMON_SLICE}/claude-daemon-", cgroup)
        pids_max = Path(f"/sys/fs/cgroup{cgroup}/pids.max").read_text()
        self.assertEqual(int(pids_max), TASKS_MAX)

    def test_daemon_passes_status_and_output(self) -> None:
        result = subprocess.run(
            [str(self.daemon), BASH, "-c", "echo out; echo err >&2; exit 5"],
            env=self.env,
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )
        self.assertEqual(result.returncode, 5)
        self.assertEqual(result.stdout, "out\n")
        self.assertEqual(result.stderr, "err\n")

    def test_daemon_runs_without_scope_when_bus_is_stale(self) -> None:
        result = subprocess.run(
            [str(self.daemon), "cut", "-d:", "-f3", "/proc/self/cgroup"],
            env=self.stale_bus_env(),
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), own_cgroup())

    def test_nested_command_stays_in_outer_scope(self) -> None:
        result = self.run_command(
            "cut -d: -f3 /proc/self/cgroup;"
            f" {self.script} 'cut -d: -f3 /proc/self/cgroup'"
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        outer, inner = result.stdout.split()
        self.assertIn(f"/{SLICE}/", outer)
        self.assertEqual(inner, outer)


if __name__ == "__main__":
    unittest.main()

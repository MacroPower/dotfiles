"""Image thumbnails of Claude Code in a tmux pane of the workmux VM.

The flake check `claude-tmux-images` runs this probe. The probe starts a
tmux server and attaches a client in a pseudo-terminal, which answers
terminal queries as Ghostty does. Claude Code runs in the pane with the
environment of the workmux VM, where TMUX is unset. The probe pastes the
path of a PNG and sends the prompt. Then it looks for the image data in
the output that tmux writes to the outer terminal.

The first argument names the case:
    shim: run the wrapper of terrarium. Exits 1 when the image data does
        not reach the outer terminal.
    control: run the same wrapper without the shim, and with
        CLAUDE_CODE_FORCE_TERMINAL_IMAGES=1. Exits 1 when the image data
        reaches the outer terminal, because Claude Code then does not
        need the shim.

Environment:
    TMUX_BIN, CLAUDE_BIN: the tmux binary and the claude wrapper.
    TMUX_CONF: the tmux.conf to load.
"""

import fcntl
import json
import os
import pty
import re
import select
import shlex
import struct
import subprocess
import sys
import tempfile
import termios
import time
import zlib

TMUX_BIN = os.environ["TMUX_BIN"]
CLAUDE_BIN = os.environ["CLAUDE_BIN"]
CONF = os.environ["TMUX_CONF"]
WIDTH, HEIGHT = 120, 50
API_KEY = "sk-ant-api03-" + "x" * 40

# The start of a kitty graphics command that transmits image data.
TRANSMIT = re.compile(rb"\x1b_G[^;\x1b]*a=T[^;\x1b]*;")
QUERY = re.compile(
    rb"\x1b\[>0?q|\x1b\[>?0?c|\x1b\[1[46]t|\x1b_G[^;\x1b]*a=q[^\x1b]*\x1b\\"
)


def png(width, height):
    def chunk(kind, data):
        crc = zlib.crc32(kind + data)
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", crc)

    row = b"\0" + b"\xe0\x40\x40" * width
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
        + chunk(b"IDAT", zlib.compress(row * height))
        + chunk(b"IEND", b"")
    )


def reply(query):
    """Return what Ghostty answers to a terminal query."""
    if query.endswith(b"q"):
        return b"\x1bP>|ghostty 1.3.1\x1b\\"
    if query.startswith(b"\x1b[>"):
        return b"\x1b[>1;10;0c"
    if query.endswith(b"c"):
        return b"\x1b[?62;22;52c"
    if query == b"\x1b[14t":
        return b"\x1b[4;1000;1200t"
    if query == b"\x1b[16t":
        return b"\x1b[6;20;10t"
    image = re.search(rb"i=(\d+)", query)
    return b"\x1b_Gi=" + (image.group(1) if image else b"1") + b";OK\x1b\\"


class Session:
    """Claude Code in a pane of a tmux server of its own."""

    def __init__(self, home, extra_env):
        self.home = home
        self.out = bytearray()
        self.answered = 0
        work = os.path.join(home, "work")
        os.makedirs(work)
        self.image = os.path.join(work, "image.png")
        with open(self.image, "wb") as f:
            f.write(png(400, 300))
        # Skips the onboarding, the trust dialog, and the key prompt.
        with open(os.path.join(home, ".claude.json"), "w") as f:
            json.dump(
                {
                    "hasCompletedOnboarding": True,
                    "customApiKeyResponses": {"approved": [API_KEY[-20:]], "rejected": []},
                    "projects": {work: {"hasTrustDialogAccepted": True}},
                },
                f,
            )
        # The wrapper of terrarium allows bypass mode, which asks for
        # consent at the first start.
        os.makedirs(os.path.join(home, ".claude"))
        with open(os.path.join(home, ".claude", "settings.json"), "w") as f:
            json.dump({"skipDangerousModePermissionPrompt": True}, f)
        self.log = os.path.join(home, "debug.log")
        exports = {"ANTHROPIC_API_KEY": API_KEY, "WM_RPC_PORT": "12345", **extra_env}
        script = os.path.join(home, "run.sh")
        with open(script, "w") as f:
            f.write(f"cd {shlex.quote(work)}\nunset TMUX TMUX_PANE\n")
            for name, value in exports.items():
                f.write(f"export {name}={shlex.quote(value)}\n")
            f.write(f"exec {CLAUDE_BIN} --debug-file {shlex.quote(self.log)}\n")

        self.socket = os.path.join(home, "s")
        env = {
            "HOME": home,
            "XDG_RUNTIME_DIR": home,
            "PATH": os.environ["PATH"],
            "TERM": "xterm-256color",
            "COLORTERM": "truecolor",
            "LANG": "C.UTF-8",
            "SHELL": "/bin/sh",
        }
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            argv = [TMUX_BIN, "-S", self.socket, "-f", CONF, "new-session", f"sh {script}"]
            os.execve(TMUX_BIN, argv, env)
        fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack("HHHH", HEIGHT, WIDTH, 1200, 1000))

    def tmux(self, *args):
        argv = [TMUX_BIN, "-S", self.socket, *args]
        return subprocess.run(argv, capture_output=True, text=True).stdout

    def screen(self):
        return self.tmux("capture-pane", "-p")

    def pump(self, seconds):
        """Read the output for a time and answer the terminal queries."""
        end = time.monotonic() + seconds
        while (left := end - time.monotonic()) > 0:
            if not select.select([self.fd], [], [], left)[0]:
                return
            try:
                self.out.extend(os.read(self.fd, 65536))
            except OSError:
                return
            for query in QUERY.finditer(bytes(self.out), self.answered):
                os.write(self.fd, reply(query.group(0)))
                self.answered = query.end()

    def wait(self, pred, what, timeout=60):
        end = time.monotonic() + timeout
        while time.monotonic() < end:
            self.pump(0.2)
            if pred():
                return
        self.fail(f"timed out waiting for {what}")

    def transmitted(self):
        return TRANSMIT.search(bytes(self.out)) is not None

    def fail(self, message):
        print(f"FAIL: {message}\n{self.screen()}", file=sys.stderr)
        try:
            with open(self.log) as f:
                for line in f:
                    if re.search("XTVERSION|tmux images|kittyGraphics", line):
                        print(line.rstrip(), file=sys.stderr)
        except FileNotFoundError:
            print("claude did not write a debug log", file=sys.stderr)
        self.tmux("kill-server")
        sys.exit(1)

    def send_image(self):
        """Send a prompt with an image, and wait for it in the transcript."""
        self.wait(lambda: "❯" in self.screen(), "the prompt")
        # Claude Code logs the capabilities after the terminal queries.
        self.wait(self.probed, "the terminal capabilities")
        os.write(self.fd, b"\x1b[200~" + self.image.encode() + b"\x1b[201~")
        self.wait(lambda: "[Image #1]" in self.screen(), "the pasted image")
        os.write(self.fd, b" probe")
        self.wait(lambda: "[Image #1] probe" in self.screen(), "the prompt text")
        os.write(self.fd, b"\r")
        # The transcript shows the image a second time, below the prompt.
        self.wait(lambda: self.screen().count("[Image #1]") > 1, "the transcript")

    def probed(self):
        try:
            with open(self.log) as f:
                return "Terminal capabilities:" in f.read()
        except FileNotFoundError:
            return False


def main():
    case = sys.argv[1]
    env = {
        "shim": {"WM_SANDBOX_GUEST": "1"},
        "control": {"CLAUDE_CODE_FORCE_TERMINAL_IMAGES": "1"},
    }[case]
    # A Unix socket path holds at most 107 bytes, so the directory is short.
    with tempfile.TemporaryDirectory(prefix="p", dir="/tmp", ignore_cleanup_errors=True) as home:
        session = Session(home, env)
        session.send_image()
        if case == "shim":
            session.wait(session.transmitted, "the image data in the outer terminal", 20)
        else:
            # The placeholder cells show that Claude Code drew the image.
            session.wait(lambda: "\U0010eeee" in session.screen(), "the placeholder cells", 20)
            session.pump(3)
            if session.transmitted():
                session.fail(
                    "Claude Code draws images without the tmux shim, so replace "
                    "guestTmuxShim in home/claude.nix with CLAUDE_CODE_FORCE_TERMINAL_IMAGES=1"
                )
        session.tmux("kill-server")
    print(f"{case}: ok")


main()

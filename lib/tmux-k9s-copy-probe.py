"""Copy and paste through tmux in a k9s pane and in other apps.

The flake check `tmux-k9s-copy` runs this probe. The probe starts a tmux
server with the tmux.conf of terrarium and attaches a client in a
pseudo-terminal. The pseudo-terminal stands in for the outer terminal.
The probe writes mouse events, keys, and a paste to that terminal and
reads what tmux sends back. It exits 1 on the first case that fails.

Environment:
    TMUX_BIN, K9S_BIN: the tmux and k9s binaries.
    K9S_WRAPPED_BIN: the binary that the nix wrapper K9S_BIN runs. On
        macOS, tmux names a pane that runs k9s by this file name.
    TMUX_CONF: the tmux.conf to load.
    MOUSE_APP: a script that logs its input to the file that its first
        argument names. With "mouse" as its second argument, it turns on
        mouse reporting first.
    KUBECONFIG: a kubeconfig with the contexts alpha-ctx and beta-ctx.
"""

import base64
import fcntl
import os
import pty
import re
import select
import struct
import subprocess
import sys
import termios
import time

TMUX_BIN = os.environ["TMUX_BIN"]
K9S_BIN = os.environ["K9S_BIN"]
K9S_WRAPPED_BIN = os.environ["K9S_WRAPPED_BIN"]
CONF = os.environ["TMUX_CONF"]
MOUSE_APP = os.environ["MOUSE_APP"]
TMPDIR = os.environ.get("TMPDIR", "/tmp")
# Each case starts its own server on its own socket, so a new server
# never races the shutdown of the server of the case before.
SOCKET = None
WIDTH, HEIGHT = 120, 40

OSC52 = re.compile(rb"\x1b\]52;[^;]*;([A-Za-z0-9+/=]*)(?:\x07|\x1b\\)")


def fail(msg):
    print(f"FAIL: {msg}", file=sys.stderr)
    sys.exit(1)


def tmux(*args):
    r = subprocess.run([TMUX_BIN, "-S", SOCKET, *args], capture_output=True, text=True)
    return r.stdout


class Client:
    """A tmux client attached in a pseudo-terminal."""

    def __init__(self, session):
        self.out = bytearray()
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            os.execv(TMUX_BIN, [TMUX_BIN, "-S", SOCKET, "attach", "-t", session])
        # One more row than the pane, for the status line.
        fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack("HHHH", HEIGHT + 1, WIDTH, 0, 0))

    def pump(self):
        while select.select([self.fd], [], [], 0)[0]:
            try:
                data = os.read(self.fd, 65536)
            except OSError:
                return
            if not data:
                return
            self.out.extend(data)

    def write(self, data):
        os.write(self.fd, data)
        time.sleep(0.1)

    def mouse(self, button, x, y, release=False):
        """Write an SGR mouse event at the 0-based cell x, y of the pane."""
        self.write(b"\x1b[<%d;%d;%d%c" % (button, x + 1, y + 1, ord("m" if release else "M")))

    def drag(self, x0, x1, y):
        self.mouse(0, x0, y)
        for x in range(x0 + 1, x1 + 1):
            self.mouse(32, x, y)
        self.mouse(0, x1, y, release=True)

    def click(self, x, y):
        self.mouse(0, x, y)
        self.mouse(0, x, y, release=True)

    def osc52_since(self, start):
        """Return the text of the last OSC 52 write after offset start."""
        self.pump()
        found = OSC52.findall(bytes(self.out[start:]))
        return base64.b64decode(found[-1]).decode() if found else None

    def bracketed_paste(self):
        out = bytes(self.out)
        return out.rfind(b"\x1b[?2004h") > out.rfind(b"\x1b[?2004l")

    def close(self):
        os.close(self.fd)
        os.waitpid(self.pid, 0)


def wait_until(client, pred, what, timeout=60):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        client.pump()
        value = pred()
        if value:
            return value
        time.sleep(0.1)
    print(tmux("capture-pane", "-p"), file=sys.stderr)
    fail(f"timed out waiting for {what}")


def find(text):
    """Return the 0-based cell of text in the pane, or None."""
    for y, line in enumerate(tmux("capture-pane", "-p").splitlines()):
        x = line.find(text)
        if x >= 0:
            return x, y
    return None


def pane_format(fmt):
    return tmux("display-message", "-p", fmt).strip()


def start_k9s(name, binary):
    """Start k9s from binary in a server of its own, and wait for it."""
    global SOCKET
    SOCKET = os.path.join(TMPDIR, f"tmux-{name}")
    tmux("-f", CONF, "new-session", "-d", "-s", name, "-x", str(WIDTH), "-y", str(HEIGHT), binary, "--context", "alpha-ctx")
    client = Client(name)
    wait_until(client, lambda: find("beta-ctx"), "k9s to list the contexts")
    if pane_format("#{mouse_any_flag}") != "1":
        fail("k9s did not turn on mouse reporting, so the check does not cover a drag in a pane that reports the mouse")
    return client


def drag_row(client, text, where):
    """Drag across text in k9s, and require the release to copy it."""
    x, y = find(text)
    start = len(client.out)
    client.mouse(0, x, y)
    for cx in range(x + 1, x + len(text)):
        client.mouse(32, cx, y)
    if pane_format("#{pane_in_mode}") != "1":
        fail(f"a drag in {where} did not start a copy-mode selection")
    client.mouse(0, x + len(text) - 1, y, release=True)
    copied = wait_until(client, lambda: client.osc52_since(start), f"the drag in {where} to write OSC 52 to the outer terminal")
    if copied != text:
        fail(f"the drag in {where} copied {copied!r}, want {text!r}")
    if tmux("show-buffer") != text:
        fail(f"the drag in {where} left {tmux('show-buffer')!r} in the tmux buffer, want {text!r}")
    wait_until(client, lambda: pane_format("#{pane_in_mode}") == "0", "the pane to leave copy mode after the release")


def check_k9s():
    client = start_k9s("k9s", K9S_BIN)
    try:

        # A click selects a row in k9s, and the k9s copy key writes the
        # name of the row through tmux to the outer terminal.
        x, y = find("beta-ctx")
        client.click(x + 2, y)
        time.sleep(1)
        start = len(client.out)
        client.write(b"c")
        copied = wait_until(client, lambda: client.osc52_since(start), "the k9s copy key to write OSC 52 to the outer terminal")
        if copied != "beta-ctx":
            fail(f"the click and the k9s copy key copied {copied!r}, want 'beta-ctx'")

        # A drag across a row selects its text in copy mode, and the
        # release copies it to the outer terminal.
        drag_row(client, "alpha-ctx", "the k9s pane")

        # The drag leaves the beta-ctx row selected in k9s. Copy mode
        # takes the release of the drag, so the binding sends k9s a
        # release of its own. Without it, k9s drops the next click and
        # keeps beta-ctx.
        x, y = find("alpha-ctx")
        client.click(x + 2, y)
        time.sleep(1)
        start = len(client.out)
        client.write(b"c")
        copied = wait_until(client, lambda: client.osc52_since(start), "the k9s copy key after the drag to write OSC 52 to the outer terminal")
        if copied != "alpha-ctx":
            fail(f"a click after the drag and the k9s copy key copied {copied!r}, want 'alpha-ctx', so k9s dropped the click")

        # A paste into the k9s filter prompt filters the table.
        client.write(b"/")
        time.sleep(1)
        payload = b"beta"
        if client.bracketed_paste():
            payload = b"\x1b[200~" + payload + b"\x1b[201~"
        client.write(payload)
        wait_until(client, lambda: find("</beta>"), "the pasted text to filter the k9s table")
    finally:
        tmux("kill-server")
        client.close()


def check_k9s_wrapped():
    """Drag in k9s under the name that macOS reports for the nix wrapper.

    On Linux, tmux reads the pane name from argv[0], which the wrapper
    sets to the path of K9S_BIN. On macOS, tmux reads the name of the
    file that exec ran, so a pane that runs the wrapper reports
    .k9s-wrapped. Starting that file here gives the pane the same name.
    """
    client = start_k9s("k9s-wrapped", K9S_WRAPPED_BIN)
    try:
        name = pane_format("#{pane_current_command}")
        if name != ".k9s-wrapped":
            fail(f"tmux named the pane of the wrapped k9s binary {name!r}, want '.k9s-wrapped'")
        drag_row(client, "alpha-ctx", "the pane of the wrapped k9s binary")
    finally:
        tmux("kill-server")
        client.close()


def start_app(name, mode):
    """Start MOUSE_APP in mode "mouse" or "plain" in a server of its own."""
    global SOCKET
    SOCKET = os.path.join(TMPDIR, f"tmux-{name}")
    log = os.path.join(TMPDIR, f"{name}.log")
    open(log, "wb").close()
    tmux("-f", CONF, "new-session", "-d", "-s", name, "-x", str(WIDTH), "-y", str(HEIGHT), sys.executable, MOUSE_APP, log, mode)
    return Client(name), log


def read_log(log):
    with open(log, "rb") as f:
        return f.read()


def check_mouse_app():
    client, log = start_app("app", "mouse")
    try:
        wait_until(client, lambda: pane_format("#{mouse_any_flag}") == "1", "the mouse app to turn on mouse reporting")
        client.drag(5, 10, 3)
        time.sleep(1)
        if pane_format("#{pane_in_mode}") != "0":
            fail("a drag in another app that reports the mouse started copy mode")
        wait_until(client, lambda: b"\x1b[<32;" in read_log(log), "the mouse app to receive the drag")
    finally:
        tmux("kill-server")
        client.close()


def check_plain_app():
    client, log = start_app("plain", "plain")
    try:
        wait_until(client, lambda: find("plain app"), "the plain app to start")
        client.mouse(0, 5, 3)
        client.mouse(32, 6, 3)
        client.mouse(32, 7, 3)
        if pane_format("#{pane_in_mode}") != "1":
            fail("a drag in an app without mouse reporting did not start a copy-mode selection")
        client.mouse(0, 7, 3, release=True)
        time.sleep(1)
        if read_log(log):
            fail(f"a drag in an app without mouse reporting wrote {read_log(log)!r} to the app")
    finally:
        tmux("kill-server")
        client.close()


check_k9s()
check_k9s_wrapped()
check_mouse_app()
check_plain_app()
print("tmux-k9s-copy: all cases pass")

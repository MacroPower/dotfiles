"""Open aven:// links with the script that the macOS app and tmux call.

The flake check `aven-link` runs this probe. The probe starts a tmux
server with the tmux.conf of terrarium and attaches clients in
pseudo-terminals. It writes focus events to those terminals, runs the
script, and reads what tmux draws. For the bindings of tmux.conf, it
writes mouse events to the terminal instead of running the script. It
exits 1 on the first case that fails.

Environment:
    TMUX_BIN, AVEN_BIN: the tmux and aven binaries.
    TMUX_CONF: the tmux.conf to load.
    HANDLER: the script. Its tmux reads the socket from TMUX_SOCKET, and
        its `open` command appends one line per call to the file
        OPEN_LOG, which holds the arguments with a tab between them.
"""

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
AVEN_BIN = os.environ["AVEN_BIN"]
CONF = os.environ["TMUX_CONF"]
HANDLER = os.environ["HANDLER"]
TMPDIR = os.environ.get("TMPDIR", "/tmp")
OPEN_LOG = os.path.join(TMPDIR, "open.log")
# The directory of every pane. It differs from the one of the tmux session.
PANE_DIR = os.path.join(TMPDIR, "pane")
os.mkdir(PANE_DIR)

FOCUS_IN, FOCUS_OUT = b"\x1b[I", b"\x1b[O"
TITLE = "probe-task-title"
# A hook with the name and the command that the workmux sidebar uses.
HOOK = "after-kill-pane[98]"
HOOK_COMMAND = "run-shell -b 'true _sidebar-sync'"


def fail(msg):
    print(f"FAIL: {msg}", file=sys.stderr)
    sys.exit(1)


class Client:
    """A tmux client attached in a pseudo-terminal."""

    def __init__(self, server, session):
        self.out = bytearray()
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            os.execv(TMUX_BIN, [TMUX_BIN, "-S", server.socket, "attach", "-t", session])
        fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 120, 0, 0))
        wait_until(lambda: server.tmux("list-clients", "-t", session), f"the client of {session} to attach")

    def write(self, data):
        os.write(self.fd, data)
        time.sleep(0.2)

    def drain(self):
        while select.select([self.fd], [], [], 0)[0]:
            try:
                data = os.read(self.fd, 65536)
            except OSError:
                break
            if not data:
                break
            self.out.extend(data)

    def forget(self):
        """Drop what tmux drew so far."""
        self.drain()
        self.out.clear()

    def shows(self, text):
        """Report whether tmux drew text since the last call of forget."""
        self.drain()
        plain = re.sub(rb"\x1b\[[0-9;:?]*[A-Za-z]", b"", bytes(self.out))
        return text.encode() in plain

    def close(self):
        os.close(self.fd)
        os.waitpid(self.pid, 0)


class Server:
    """A tmux server with one client per name, none of which has the focus."""

    def __init__(self, name, *sessions):
        self.socket = os.path.join(TMPDIR, f"tmux-{name}")
        self.clients = {}
        for session in sessions:
            self.tmux("-f", CONF, "new-session", "-d", "-s", session, "-x", "120", "-y", "39", f"cd {PANE_DIR} && exec sleep 300")
        self.tmux("set-hook", "-g", HOOK, HOOK_COMMAND)
        for session in sessions:
            self.clients[session] = Client(self, session)
            self.clients[session].write(FOCUS_OUT)

    def tmux(self, *args):
        r = subprocess.run([TMUX_BIN, "-S", self.socket, *args], capture_output=True, text=True)
        return r.stdout

    def has_hook(self):
        return "_sidebar-sync" in self.tmux("show-hooks", "-g", HOOK)

    def close(self):
        self.tmux("kill-server")
        for client in self.clients.values():
            client.close()


def wait_until(pred, what, timeout=30):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        value = pred()
        if value:
            return value
        time.sleep(0.1)
    fail(f"timed out waiting for {what}")


def start(link, socket):
    """Run the script with an environment as small as that of a macOS app."""
    env = {"PATH": "/no-such-dir", "HOME": os.environ["HOME"], "OPEN_LOG": OPEN_LOG, "TMUX_SOCKET": socket}
    return subprocess.Popen([HANDLER, link], env=env, stdin=subprocess.DEVNULL)


def opened():
    """Return the calls of `open` since the last call of this function."""
    try:
        with open(OPEN_LOG) as f:
            calls = f.read().splitlines()
        os.remove(OPEN_LOG)
        return calls
    except FileNotFoundError:
        return []


def finish(proc, what):
    try:
        return proc.wait(timeout=30)
    except subprocess.TimeoutExpired:
        proc.kill()
        fail(f"the script did not exit after {what}")


def quit_aven(client, proc):
    """Quit aven in a popup, and return the exit status of the script."""
    # The first q leaves the task, and the next one leaves the list.
    for _ in range(10):
        client.write(b"q")
        if proc.poll() is not None:
            break
    return finish(proc, "aven quit")


def expect_window(ref, socket, case):
    finish(start(f"aven://{ref}", socket), case)
    calls = opened()
    if len(calls) != 1:
        fail(f"{case}: the script started Ghostty {len(calls)} times, want 1: {calls}")
    args = calls[0].split("\t")
    fish = args.pop(7) if len(args) > 7 else ""
    want = ["-n", "-F", "-a", "Ghostty", "--args", "--keybind=cmd+x=unbind", "-e", "--login", "--command", f"{AVEN_BIN} tui {ref}; or read --prompt-str 'Press Enter to close this window. '"]
    if args != want or not re.fullmatch(r"/nix/store/.*/bin/fish", fish):
        fail(f"{case}: the script called open with {calls[0]!r}, want {want} with the path of fish after -e")
    return [fish, *args[7:]]


def check_focused_client(ref):
    server = Server("focus", "left", "right")
    try:
        for name, other in (("left", "right"), ("right", "left")):
            client, idle = server.clients[name], server.clients[other]
            client.write(FOCUS_IN)
            proc = start(f"aven://{ref}", server.socket)
            wait_until(lambda: client.shows(TITLE), f"the popup in the {name} client")
            if idle.shows(TITLE):
                fail(f"the popup also opened in the {other} client, which does not have the focus")
            if server.has_hook():
                fail("the sidebar hooks of workmux run while the popup is open")
            if quit_aven(client, proc) != 0:
                fail("the script failed after aven quit")
            if not server.has_hook():
                fail("the sidebar hooks of workmux are missing after the popup closed")
            client.write(FOCUS_OUT)
            client.forget()
            idle.forget()
        if calls := opened():
            fail(f"the script started Ghostty next to the popup: {calls}")
    finally:
        server.close()


def popup_dir(ref):
    """Return the directory of the `aven tui` process that shows ref."""
    want = [AVEN_BIN, "tui", ref]
    for pid in filter(str.isdigit, os.listdir("/proc")):
        try:
            with open(f"/proc/{pid}/cmdline") as f:
                if f.read().split("\0")[:-1] == want:
                    return os.readlink(f"/proc/{pid}/cwd")
        except OSError:
            continue
    return None


def check_latest_client(ref):
    server = Server("latest", "left", "right")
    try:
        for name, other in (("left", "right"), ("right", "left")):
            client, idle = server.clients[name], server.clients[other]
            idle.write(FOCUS_IN)
            # client_activity counts whole seconds.
            time.sleep(1.1)
            client.write(FOCUS_IN)
            proc = start(f"aven://{ref}", server.socket)
            wait_until(lambda: client.shows(TITLE) or idle.shows(TITLE), "the popup with two focused clients")
            if idle.shows(TITLE):
                fail(f"the popup opened in the {other} client, although the {name} client has the latest activity")
            pane_dir = server.tmux("display-message", "-p", "-t", f"{name}:", "#{pane_current_path}").strip()
            if popup_dir(ref) != pane_dir:
                fail(f"aven runs in {popup_dir(ref)}, want the directory of the pane, {pane_dir}")
            quit_aven(client, proc)
            for c in (client, idle):
                c.write(FOCUS_OUT)
                c.forget()
    finally:
        server.close()


def check_late_focus(ref):
    server = Server("late", "only")
    try:
        client = server.clients["only"]
        proc = start(f"aven://{ref}", server.socket)
        time.sleep(0.4)
        client.write(FOCUS_IN)
        wait_until(lambda: client.shows(TITLE), "the popup after a late focus event")
        quit_aven(client, proc)
        if calls := opened():
            fail(f"the script started Ghostty although the focus returned: {calls}")
    finally:
        server.close()


def check_unknown_task():
    server = Server("unknown", "only")
    try:
        client = server.clients["only"]
        client.write(FOCUS_IN)
        proc = start("aven://ZZZ-ZZZZ", server.socket)
        wait_until(lambda: client.shows("unknown-ref"), "the error of aven in the popup")
        time.sleep(0.5)
        if proc.poll() is not None:
            fail("the popup closed after aven failed, so the user cannot read the error")
        client.write(b"\x1b")
        finish(proc, "Escape closed the popup")
    finally:
        server.close()


def check_window(ref):
    expect_window(ref, os.path.join(TMPDIR, "tmux-none"), "without a tmux server")

    server = Server("blurred", "outer", "inner")
    try:
        expect_window(ref, server.socket, "without a focused client")

        # A client in a popup never receives a focus event.
        server.clients.pop("inner").close()
        popup = subprocess.Popen(
            [TMUX_BIN, "-S", server.socket, "display-popup", "-E", "-t", "outer:", "-c", server.tmux("list-clients", "-F", "#{client_name}").strip()]
            + ["env", "-u", "TMUX", TMUX_BIN, "-S", server.socket, "attach", "-t", "inner"]
        )
        flags = wait_until(lambda: server.tmux("list-clients", "-t", "inner", "-F", "#{client_flags}"), "the client in the popup")
        if "focused" not in flags:
            fail("tmux does not mark a client in a popup as focused, so the script can drop its filter for such clients")
        expect_window(ref, server.socket, "with a client in a popup")
        server.tmux("kill-server")
        finish(popup, "the tmux server exited")
    finally:
        server.close()


def check_window_error():
    """Run the command of the window for an unknown task in a terminal."""
    command = expect_window("ZZZ-ZZZZ", os.path.join(TMPDIR, "tmux-none"), "with an unknown task")
    pid, fd = pty.fork()
    if pid == 0:
        os.execv(command[0], command)
    out = bytearray()

    def shows(text):
        while select.select([fd], [], [], 0)[0]:
            try:
                out.extend(os.read(fd, 65536))
            except OSError:
                break
        return text in out

    def ended():
        return os.waitpid(pid, os.WNOHANG)[0] == pid

    wait_until(lambda: shows(b"unknown-ref"), "the error of aven in the window")
    time.sleep(0.5)
    if ended():
        fail("the window closes after aven fails, so the user cannot read the error")
    wait_until(lambda: shows(b"Press Enter"), "the prompt after the error")
    os.write(fd, b"\r")
    # A program blocks on a full terminal, so read its output until it ends.
    wait_until(lambda: shows(b"") and ended(), "Enter to close the window")
    os.close(fd)


def check_bad_links(ref):
    server = Server("bad", "only")
    try:
        client = server.clients["only"]
        client.write(FOCUS_IN)
        for link in (
            "",
            ref,
            "aven://",
            f"https://{ref}",
            f"xaven://{ref}",
            f"aven:{ref}",
            f"aven://{ref.lower()}",
            f"aven://{ref}/",
            f"aven://{ref}?x=1",
            f"aven://{ref},{ref}",
            f"aven://{ref} {ref}",
            f"aven://{ref}\n",
            f"aven://{ref}\naven://{ref}",
            f"aven://{ref};touch {TMPDIR}/injected",
            f"aven://$(touch {TMPDIR}/injected)",
            "aven://--help",
            "aven://ISO8601",
        ):
            if finish(start(link, server.socket), f"the link {link!r}") == 0:
                fail(f"the script accepted the link {link!r}")
        client.write(b"")
        if client.shows(TITLE):
            fail("a link that is not exactly one ref opened a popup")
        if calls := opened():
            fail(f"a link that is not exactly one ref started Ghostty: {calls}")
        if os.path.exists(os.path.join(TMPDIR, "injected")):
            fail("a shell ran a part of a link")
    finally:
        server.close()


# Draws one link per row, then logs its input to the file that its first
# argument names. With "mouse" as its second argument, it reads the mouse.
LINK_APP = """
import os, sys, tty
tty.setraw(0)
out = "\\x1b[2J\\x1b[H"
for link in sys.argv[3:]:
    out += f"\\x1b]8;;{link}\\x1b\\\\click-here\\x1b]8;;\\x1b\\\\\\r\\n"
if sys.argv[2] == "mouse":
    out += "\\x1b[?1002h\\x1b[?1006h"
os.write(1, (out + "links-drawn").encode())
with open(sys.argv[1], "wb", buffering=0) as log:
    while data := os.read(0, 1024):
        log.write(data)
"""


def popup_open(ref):
    return popup_dir(ref) is not None


def check_click(ref, mode):
    """Click links in a pane whose app reads the mouse when mode is "mouse"."""
    injected = os.path.join(TMPDIR, "clicked")
    links = [f"aven://{ref}", "https://example.com/", f"aven://{ref};touch${{IFS}}{injected}"]
    log = os.path.join(TMPDIR, f"click-{mode}.log")
    server = Server(f"click-{mode}", "only")
    try:
        client = server.clients["only"]
        client.write(FOCUS_IN)
        client.forget()
        server.tmux("respawn-pane", "-k", "-t", "only:", sys.executable, "-c", LINK_APP, log, mode, *links)
        wait_until(lambda: client.shows("links-drawn"), "the app to draw the links")
        server.tmux("set-option", "-g", "status", "off")

        def read_log():
            with open(log, "rb") as f:
                return f.read()

        def cell(row):
            top, left = server.tmux("display-message", "-p", "-t", "only:", "#{pane_top} #{pane_left}").split()
            return f"{int(left) + 3};{int(top) + row + 1}".encode()

        def click(row):
            at = cell(row)
            client.write(b"\x1b[<0;" + at + b"M")
            client.write(b"\x1b[<0;" + at + b"m")

        for row in (1, 2):
            click(row)
            # The script waits up to one second for the focus.
            time.sleep(1.5)
            if popup_open(ref):
                fail(f"a click on the link {links[row]!r} opened the popup in a pane in mode {mode}")
            if os.path.exists(injected):
                fail("a click made a shell run a part of a link")
        presses = read_log().count(b"\x1b[<0;")
        if presses != (4 if mode == "mouse" else 0):
            fail(f"clicks on other links wrote {read_log()!r} to the app in mode {mode}")

        before = read_log()
        click(0)
        wait_until(lambda: client.shows(TITLE), f"the popup after a click on an aven link in a pane in mode {mode}")
        if read_log() != before:
            fail(f"a click on an aven link also reached the app: {read_log()[len(before):]!r}")
        for _ in range(10):
            client.write(b"q")
            if not popup_open(ref):
                break
        else:
            fail("aven did not quit after a click opened it")
        if server.tmux("display-message", "-p", "-t", "only:", "#{pane_in_mode}").strip() != "0":
            fail("the pane shows the output of the script after the popup closed")
    finally:
        server.close()


def add_task():
    subprocess.run([AVEN_BIN, "project", "create", "alpha"], check=True)
    added = subprocess.run([AVEN_BIN, "add", TITLE, "--project", "alpha"], check=True, capture_output=True, text=True)
    return added.stdout.split()[1]


task = add_task()
check_focused_client(task)
check_latest_client(task)
check_late_focus(task)
check_unknown_task()
check_window(task)
check_window_error()
check_bad_links(task)
check_click(task, "mouse")
check_click(task, "plain")
print("aven-link: all cases pass")

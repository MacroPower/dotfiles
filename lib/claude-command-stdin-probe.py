"""Standard input of the Bash commands that Claude Code runs.

The flake check `claude-command-stdin` runs this probe. The probe serves
a stub of the Anthropic API on the loopback interface and runs Claude
Code against the stub. The stub asks for one Bash call per turn and
collects the result of each call.

The first argument names the case:
    fixed: run Claude Code with the CLAUDE_ENV_FILE of its settings.
        Exits 1 when a program that reads standard input does not get
        the end of the input at once. Also exits 1 when a redirect or a
        pipe inside a command does not work, or when a hook does not get
        its input.
    control: run Claude Code without CLAUDE_ENV_FILE. Exits 1 when every
        command that reads standard input gets the end of the input at
        once, because Claude Code then does not need the variable.
        The variable is still necessary when one of them hangs.

Environment:
    CLAUDE_BIN: the claude wrapper.
    CLAUDE_ENV_FILE: the CLAUDE_ENV_FILE of the settings.
    SHELL: the shell in which Claude Code runs the commands.
"""

import http.server
import json
import os
import subprocess
import sys
import tempfile
import threading

CLAUDE_BIN = os.environ["CLAUDE_BIN"]
ENV_FILE = os.environ["CLAUDE_ENV_FILE"]

# Prints "cat exit 0" when the input ends and "cat exit 124" when it
# does not end within 3 seconds.
READ_INPUT = 'timeout 3 cat; echo "cat exit $?"'
# Each entry holds a command, the result with an input that ends, and the
# result with an input that never ends.
CALLS = [
    (
        f"{READ_INPUT}\ncat <<'E'\nheredoc text\nE",
        "cat exit 0\nheredoc text",
        "cat exit 124\nheredoc text",
    ),
    (
        f"{READ_INPUT}; echo 'x < y'",
        "cat exit 0\nx < y",
        "cat exit 124\nx < y",
    ),
    ("cat < input.txt", "file text", "file text"),
    ("echo piped | cat", "piped", "piped"),
]


def result_text(block):
    content = block.get("content", "")
    if isinstance(content, str):
        return content
    return "".join(part.get("text", "") for part in content)


class Api(http.server.BaseHTTPRequestHandler):
    """Streams the next Bash call, or a final text after the last call."""

    results = []

    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.path.split("?")[0] != "/v1/messages":
            self.send_error(404)
            return
        # Claude Code also sends requests without the Bash tool, such as
        # the one for the title of the session.
        done = len(CALLS)
        if any(tool.get("name") == "Bash" for tool in body.get("tools", [])):
            results = [
                result_text(block)
                for message in body["messages"]
                if isinstance(message["content"], list)
                for block in message["content"]
                if block.get("type") == "tool_result"
            ]
            Api.results = results
            done = len(results)
        if done < len(CALLS):
            block = {"type": "tool_use", "id": f"toolu_{done}", "name": "Bash", "input": {}}
            call = {"command": CALLS[done][0], "description": "Probe"}
            delta = {"type": "input_json_delta", "partial_json": json.dumps(call)}
            stop = "tool_use"
        else:
            block = {"type": "text", "text": ""}
            delta = {"type": "text_delta", "text": "done"}
            stop = "end_turn"
        message = {
            "id": f"msg_{done}",
            "type": "message",
            "role": "assistant",
            "model": body["model"],
            "content": [],
            "stop_reason": None,
            "stop_sequence": None,
            "usage": {"input_tokens": 1, "output_tokens": 1},
        }
        events = [
            {"type": "message_start", "message": message},
            {"type": "content_block_start", "index": 0, "content_block": block},
            {"type": "content_block_delta", "index": 0, "delta": delta},
            {"type": "content_block_stop", "index": 0},
            {
                "type": "message_delta",
                "delta": {"stop_reason": stop, "stop_sequence": None},
                "usage": {"output_tokens": 1},
            },
            {"type": "message_stop"},
        ]
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for event in events:
            self.wfile.write(f"event: {event['type']}\ndata: {json.dumps(event)}\n\n".encode())


def main():
    case = sys.argv[1]
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Api)
    threading.Thread(target=server.serve_forever, daemon=True).start()

    with tempfile.TemporaryDirectory(ignore_cleanup_errors=True) as home:
        work = os.path.join(home, "work")
        os.makedirs(work)
        with open(os.path.join(work, "input.txt"), "w") as f:
            f.write("file text\n")
        hook_input = os.path.join(home, "hook.json")
        hook = {"type": "command", "command": f"cat > {hook_input}"}
        settings = {
            "env": {"CLAUDE_ENV_FILE": ENV_FILE} if case == "fixed" else {},
            "permissions": {"allow": ["Bash"]},
            "hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [hook]}]},
        }
        os.makedirs(os.path.join(home, ".claude"))
        with open(os.path.join(home, ".claude", "settings.json"), "w") as f:
            json.dump(settings, f)

        run = subprocess.run(
            [CLAUDE_BIN, "--dangerously-skip-permissions", "-p", "probe"],
            cwd=work,
            env={
                "HOME": home,
                "XDG_RUNTIME_DIR": home,
                "PATH": os.environ["PATH"],
                "SHELL": os.environ["SHELL"],
                "LANG": "C.UTF-8",
                "ANTHROPIC_API_KEY": "unused",
                "ANTHROPIC_BASE_URL": f"http://127.0.0.1:{server.server_port}",
                "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
            },
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=120,
        )
        try:
            with open(hook_input) as f:
                hook_text = f.read()
        except FileNotFoundError:
            hook_text = ""

    label = f"{case} in {os.environ['SHELL']}"
    failures = []
    if len(Api.results) != len(CALLS):
        failures.append(
            f"Claude Code ran {len(Api.results)} of {len(CALLS)} commands"
            f" and exited with {run.returncode}:\n{run.stdout}{run.stderr}"
        )
    hangs = False
    for (command, ended, open_input), got in zip(CALLS, Api.results):
        want = {ended} if case == "fixed" else {ended, open_input}
        if got.strip() not in want:
            failures.append(
                f"{command!r} prints {got!r}, want {' or '.join(map(repr, sorted(want)))}"
            )
        if got.strip() != ended:
            hangs = True
    # A Claude Code release can fix one trigger of the bug and not the
    # other, and then the variable is still necessary.
    if case == "control" and len(Api.results) == len(CALLS) and not hangs:
        failures.append(
            "Claude Code ends the input of every command without CLAUDE_ENV_FILE, so"
            " remove the variable from home/claude.nix, and remove the"
            " claude-command-stdin check"
        )
    if '"tool_name":"Bash"' not in hook_text:
        failures.append(f"the PreToolUse hook reads {hook_text!r}, want the Bash call")
    for failure in failures:
        print(f"FAIL: {label}: {failure}", file=sys.stderr)
    if failures:
        sys.exit(1)
    print(f"{label}: ok")


main()

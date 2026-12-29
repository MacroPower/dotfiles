#!/usr/bin/env python3
"""Tests for ultrareview.py, review_task.py, and launch.py.

The tests also check SKILL.md and its reference files against the
scripts. SKILL.md tells the orchestrator to take the action that each
command prints, and it names each command of ultrareview.py.

Run with: python3 test_ultrareview.py. The tests of the loop in
review_task.py run it with scripted agents. No test starts an agent.
"""

import importlib.util
import json
import os
import re
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

SCRIPT = Path(__file__).with_name("ultrareview.py")
LOOP = Path(__file__).with_name("review_task.py")
LAUNCH = Path(__file__).with_name("launch.py")
SKILL = Path(__file__).parent.with_name("SKILL.md")
REFERENCES = SKILL.with_name("references")
# Claude Code keeps the first 5,000 tokens of a skill through a
# compaction. A token of this prose takes more than 3.2 bytes, so a
# SKILL.md of at most this many bytes survives whole.
SKILL_BYTES = 16_000
# The tests load the scripts as modules, and Python must not leave the
# compiled modules beside them.
sys.dont_write_bytecode = True
sys.path.insert(0, str(SCRIPT.parent))
from launch import AGENT_TYPE, STOPS, faults  # noqa: E402
from review_task import DECISION, ORCHESTRATOR, review_task  # noqa: E402

# Both skills run their tests with one module.
sys.path.append(str(Path(__file__).resolve().parents[2] / "aven-ultraclose/scripts"))
from parallel_tests import cached_python, main, script_command  # noqa: E402

# A program that runs a command of the script of its first argument with a
# loop that returns the result in the file of its second argument. So a
# test applies a result without the agents that lead to it.
CANNED = """
import json, runpy, sys
from pathlib import Path

script, result, *sys.argv[1:] = sys.argv[1:]
sys.path.insert(0, str(Path(script).parent))
sys.dont_write_bytecode = False
import review_task


def loop(given):
    return json.loads(Path(result).read_text())
    yield


review_task.review_task = loop
runpy.run_module(Path(script).stem, run_name="__main__", alter_sys=True)
"""

# The environment variable in which Claude Code names the session of each
# command that it runs.
SESSION = "CLAUDE_CODE_SESSION_ID"
# The variables that keep the git files of the developer and of the
# machine from the git commands of a test.
ISOLATION = {
    "GIT_CONFIG_NOSYSTEM": "1",
    "GIT_CONFIG_GLOBAL": os.devnull,
    "XDG_CONFIG_HOME": os.devnull,
    "GIT_ATTR_NOSYSTEM": "1",
    "PYTHONDONTWRITEBYTECODE": "1",
}
# The variable that names the directory in which ultrareview.py records
# the run of each repository.
RUNS_DIR = "DOTFILES_SKILL_RUNS_DIR"

# The stub for aven. It keeps its tasks in the JSON file that AVEN_DB
# names, and it answers the commands that ultrareview.py runs. The file
# that AVEN_FAIL names holds the name of one command, and the stub fails
# that command one time. A number after the name, such as `note 1`, lets
# that many calls of the command pass before the one that fails.
AVEN_STUB = r'''
import json, os, sys
from pathlib import Path

db_path = Path(os.environ["AVEN_DB"])
db = json.loads(db_path.read_text())
argv = sys.argv[1:]
db["log"].append(argv)


def save():
    db_path.write_text(json.dumps(db))


def fail(msg):
    save()
    sys.exit(f"Error: {msg}")


fail_file = Path(os.environ["AVEN_FAIL"])
if fail_file.exists() and argv:
    failing, _, passing = fail_file.read_text().strip().partition(" ")
    if failing == argv[0] and int(passing or 0):
        fail_file.write_text(f"{failing} {int(passing) - 1}")
    elif failing == argv[0]:
        fail_file.unlink()
        fail(f"the stub fails {argv[0]} one time")


def flag(name, default=None):
    return argv[argv.index(name) + 1] if name in argv else default


def flags(name):
    return [argv[i + 1] for i, x in enumerate(argv) if x == name]


def find(ref):
    # aven finds a task by the part of its ref after the prefix, so the
    # ref from before a project move still names the task.
    prefix, _, suffix = ref.upper().partition("-")
    for known in db["tasks"]:
        if prefix in db["projects"].values() and known.split("-", 1)[1] == suffix:
            return known
    fail(f"error unknown-ref input={ref}")


def row(ref):
    t = db["tasks"][ref]
    keys = ("title", "project", "status", "priority", "labels", "deleted", "is_epic")
    epic = t.get("epic")
    parent = {"ref": epic, "open": db["tasks"][epic]["status"] in OPEN} if epic else None
    return {"ref": ref, **{k: t[k] for k in keys}, "epic_parent": parent}


OPEN = ("inbox", "backlog", "todo", "active")
cmd = argv[0]
if cmd == "project":
    for key, prefix in db["projects"].items():
        print(f'{key} prefix={prefix} name="{key}"')
elif cmd == "label" and argv[1] == "create":
    db["labels"].append(argv[2])
elif cmd == "label":
    print("\n".join(db["labels"]))
elif cmd == "list":
    if "--open" in argv and "--status" in argv:
        fail("the argument '--open' cannot be used with '--status <STATUS>'")
    rows = []
    for ref, t in db["tasks"].items():
        if t["deleted"] or t["project"] != flag("--project"):
            continue
        if "--open" in argv and t["status"] not in OPEN:
            continue
        if flag("--status") and t["status"] != flag("--status"):
            continue
        if flag("--priority") and t["priority"] != flag("--priority"):
            continue
        if flag("--label") and flag("--label") not in t["labels"]:
            continue
        if "--epics" in argv and not t["is_epic"]:
            continue
        rows.append(row(ref))
    print(json.dumps(rows))
elif cmd == "show":
    ref = find(argv[1])
    t = db["tasks"][ref]
    print(json.dumps({
        "task": row(ref),
        "description": t["description"],
        "metadata": t["metadata"],
        "notes": [{"body": n} for n in t["notes"]],
        "related": t["related"],
        "dependencies": {
            "depends_on": [{"ref": r} for r in t.get("depends_on", [])],
            "blocks": [
                {"ref": r}
                for r, o in db["tasks"].items()
                if ref in o.get("depends_on", [])
            ],
        },
    }))
elif cmd == "context":
    ref = find(argv[1])
    print(f"context {ref}\n{db['tasks'][ref]['description']}")
elif cmd == "note":
    db["tasks"][find(argv[1])]["notes"].append(sys.stdin.read())
elif cmd == "related":
    a, b = find(argv[2]), find(argv[3])
    if b not in db["tasks"][a]["related"]:
        db["tasks"][a]["related"].append(b)
        db["tasks"][b]["related"].append(a)
elif cmd == "epic":
    child, epic = find(argv[2]), find(argv[3])
    if db["tasks"][child].get("epic") not in (None, epic):
        fail("error epic-child-already-linked")
    if db["tasks"][child]["project"] != db["tasks"][epic]["project"]:
        fail("error epic-cross-project")
    db["tasks"][child]["epic"] = epic
elif cmd == "add":
    # The stub takes the title only after --, so a test fails when the
    # script passes a title that aven can read as an option.
    title = argv[argv.index("--") + 1]
    for label in flags("--label"):
        if label not in db["labels"]:
            fail(f"error unknown-label input={label}")
    prefix = db["projects"][flag("--project")]
    ref = f"{prefix}-N{1 + sum('-N' in r for r in db['tasks']):03}"
    db["tasks"][ref] = {
        "title": title,
        "project": flag("--project"),
        "status": "inbox",
        "priority": "none",
        "labels": flags("--label"),
        "deleted": False,
        "is_epic": False,
        "description": sys.stdin.read(),
        "metadata": {},
        "notes": [],
        "related": [],
    }
    print(f'created {ref} ref={ref[4:]} project=app status=inbox priority=none title="{title}"')
elif cmd == "edit":
    ref = find(argv[1])
    t = db["tasks"][ref]
    for pair in flags("--metadata"):
        key, _, value = pair.partition("=")
        t["metadata"][key] = value
    for key in flags("--remove-metadata"):
        if key not in t["metadata"]:
            fail(f"error unknown-metadata key={key}")
        del t["metadata"][key]
    for field in ("status", "priority"):
        if flag(f"--{field}"):
            t[field] = flag(f"--{field}")
    if flag("--project"):
        # A task that changes its project also changes the prefix of
        # its ref.
        t["project"] = flag("--project")
        prefix = db["projects"][t["project"]]
        del db["tasks"][ref]
        db["tasks"][f"{prefix}-{ref.split('-', 1)[1]}"] = t
else:
    fail(f"the stub does not know the command {cmd}")
save()
'''


def git(*args, cwd, env):
    subprocess.run(
        ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", *args],
        cwd=cwd,
        env=env,
        check=True,
        capture_output=True,
    )


class Case(unittest.TestCase):
    """The base of each test that runs ultrareview.py.

    Each test gets a repository with one commit on main, a stub for
    aven, and the project app whose refs start with APP.
    """

    # The ultrareview.py that the test runs.
    script = SCRIPT

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(self.clean)
        kept = {
            k: v
            for k, v in os.environ.items()
            if not k.startswith("GIT_") and k != SESSION
        }
        # Each test records its runs in a directory of its own, so the
        # tests do not read the records of the developer.
        self.runs = self.tmp / "runs"
        self.env = {**kept, **ISOLATION, RUNS_DIR: str(self.runs)}
        bin_dir = self.tmp / "bin"
        bin_dir.mkdir()
        stub = bin_dir / "aven"
        stub.write_text(f"#!{sys.executable}\n{AVEN_STUB}")
        stub.chmod(0o755)
        self.env["PATH"] = f"{bin_dir}{os.pathsep}{self.env['PATH']}"
        self.db_path = self.tmp / "aven.json"
        self.env["AVEN_DB"] = str(self.db_path)
        self.fail_file = self.tmp / "aven.fail"
        self.env["AVEN_FAIL"] = str(self.fail_file)
        self.db_path.write_text(
            json.dumps(
                {
                    "projects": {"app": "APP", "other": "OTH"},
                    "labels": ["bug", "docs"],
                    "tasks": {},
                    "log": [],
                }
            )
        )
        self.repo = self.tmp / "repo"
        self.repo.mkdir()
        git("init", "-q", "-b", "main", ".", cwd=self.repo, env=self.env)
        (self.repo / "f").write_text("x\n")
        git("add", "f", cwd=self.repo, env=self.env)
        git("commit", "-q", "-m", "first", cwd=self.repo, env=self.env)
        self.run = self.tmp / "run"

    def clean(self):
        # A test can take the write permission from a directory.
        for root, dirs, _ in os.walk(self.tmp):
            for name in dirs:
                os.chmod(Path(root, name), stat.S_IRWXU)
        shutil.rmtree(self.tmp, ignore_errors=True)

    # aven

    def db(self):
        return json.loads(self.db_path.read_text())

    def task(self, ref, **fields):
        """Record one task of the stub, open and plain unless a field says otherwise."""
        db = self.db()
        db["tasks"][ref] = {
            "title": f"title of {ref}",
            "project": "app",
            "status": "todo",
            "priority": "none",
            "labels": [],
            "deleted": False,
            "is_epic": False,
            "description": f"description of {ref}",
            "metadata": {},
            "notes": [],
            "related": [],
            **fields,
        }
        self.db_path.write_text(json.dumps(db))

    def change(self, ref, **fields):
        db = self.db()
        db["tasks"][ref].update(fields)
        self.db_path.write_text(json.dumps(db))

    def move(self, ref):
        """Move a task to the project other, as `aven edit --project` does."""
        db = self.db()
        t = db["tasks"].pop(ref)
        db["tasks"][f"OTH-{ref.split('-', 1)[1]}"] = {**t, "project": "other"}
        self.db_path.write_text(json.dumps(db))

    def forget(self, ref):
        """Remove a task from the stub, so that aven does not know the ref."""
        db = self.db()
        del db["tasks"][ref]
        self.db_path.write_text(json.dumps(db))

    def aven(self, ref):
        return self.db()["tasks"][ref]

    def ran(self, command):
        """The arguments of each aven command of one name that the stub ran."""
        return [argv for argv in self.db()["log"] if argv and argv[0] == command]

    # ultrareview.py

    def call(self, *args):
        return subprocess.run(
            script_command(self.script, *args),
            cwd=self.repo,
            env=self.env,
            capture_output=True,
            text=True,
            check=False,
        )

    def cmd(self, *args):
        """Run one command that must pass, and return its standard output."""
        p = self.call(*args)
        self.assertEqual(p.returncode, 0, p.stderr)
        return p.stdout

    def refused(self, *args):
        """Run one command that must fail, and return its error."""
        p = self.call(*args)
        self.assertNotEqual(p.returncode, 0, p.stdout)
        return p.stderr

    def init(self, *flags):
        # Without a floor, a low disk of the host does not change an action.
        base = ("--run", str(self.run), "--project", "app", "--disk-floor-gb", "0")
        return self.cmd("init", *base, *flags)

    def state(self):
        return json.loads((self.run / "state.json").read_text())

    def record(self):
        """The file in which ultrareview.py records the run of the repository."""
        files = list((self.runs / "aven-ultrareview").glob("*.json"))
        self.assertEqual(len(files), 1, files)
        return files[0]

    def states(self):
        return {ref: t["state"] for ref, t in self.state()["tasks"].items()}

    def asks(self, *states):
        return [a for a in self.state()["asks"] if a["state"] in (states or ("open",))]

    def objects(self, text):
        """The JSON list and the action that asks printed."""
        body, _, action = text.rpartition("\nACTION ")
        return json.loads(body), action.strip()

    def launches(self, text):
        """The launch of each agent and the action that next or relaunch printed.

        Each launch is the input of the loop, which the directory of the
        task holds. The agent field of the launch adds the agent itself.
        """
        *lines, last = text.splitlines()
        self.assertTrue(last.startswith("ACTION "), text)
        inputs = []
        for line in lines:
            kind, _, agent = line.partition(" ")
            self.assertEqual(kind, "AGENT")
            agent = json.loads(agent)
            file = self.result_path(agent).parent.with_name("launch.json")
            inputs.append({**json.loads(file.read_text())["input"], "agent": agent})
            self.assertIn(inputs[-1]["task"]["ref"], agent["description"])
        return inputs, last.removeprefix("ACTION ")

    def launch(self):
        return self.launches(self.cmd("next"))[0]

    def result_path(self, agent):
        """The file to which an agent writes its result."""
        [assignment] = re.findall(r"/\S.*\.md(?=, and carry out)", agent["prompt"])
        return Path(assignment).with_suffix(".json")

    def write_result(self, ref, status, **fields):
        """The command that applies a result of the launch of a task."""
        res = {"ref": ref, "status": status, "rounds": 1, "summary": "s", **fields}
        handle, name = tempfile.mkstemp(dir=self.tmp, suffix=".json")
        os.close(handle)
        Path(name).write_text(json.dumps(res))
        return ref, name

    def apply(self, written):
        """Run step for a launch that ended with a result of write_result()."""
        ref, name = written
        return subprocess.run(
            cached_python(CANNED, str(self.script), name, "step", ref),
            cwd=self.repo,
            env=self.env,
            capture_output=True,
            text=True,
            check=False,
        )

    def applied(self, written):
        p = self.apply(written)
        self.assertEqual(p.returncode, 0, p.stderr)
        return p.stdout

    def not_applied(self, written):
        p = self.apply(written)
        self.assertNotEqual(p.returncode, 0, p.stdout)
        return p.stderr

    def result(self, ref, status, **fields):
        """End the launch of a task with a result, and apply it."""
        return self.applied(self.write_result(ref, status, **fields))

    def transcript(self, agent, error=None):
        """Write the transcript of an agent, and return its path.

        The error is the API error that ended the agent, or None for an
        agent that finished.
        """
        rows = [
            {"type": "user", "message": {"role": "user", "content": agent["prompt"]}},
            {"type": "assistant", "message": {"model": MODEL_ID, "content": []}},
        ]
        if error:
            content = [{"type": "text", "text": error}]
            message = {"model": "<synthetic>", "content": content}
            rows.append(
                {"type": "assistant", "isApiErrorMessage": True, "message": message}
            )
        handle, name = tempfile.mkstemp(dir=self.tmp, suffix=".output")
        os.close(handle)
        Path(name).write_text("".join(json.dumps(row) + "\n" for row in rows))
        return name

    def ended(self, ref, agent, result=None, error=None):
        """End an agent with a result or an error, and return what step printed."""
        if result is not None:
            self.result_path(agent).write_text(json.dumps(result))
        return self.cmd("step", ref, self.transcript(agent, error))

    def waiting(self, ref):
        """The agent that the launch of a task waits for."""
        (launch,), _ = self.launches(self.cmd("step", ref))
        return launch["agent"]

    def stopped(self, ref, error):
        """End the agent of a task with the error of a usage limit or a login."""
        files = self.run / "tasks" / ref / "agents"
        # A command writes the assignment of an agent before it prints it.
        assignment = max(
            files.glob("*.md"), key=lambda f: [int(n) for n in f.stem.split("-")]
        )
        prompt = f"Read the whole file {assignment}, and carry out the assignment."
        return self.cmd("step", ref, self.transcript({"prompt": prompt}, error))

    def started(self, *refs, flags=()):
        """A run that holds the given tasks as inflight."""
        for ref in refs:
            self.task(ref)
        self.init(*flags)
        self.launch()


# The model id that a transcript of a test names.
MODEL_ID = "claude-fable-5-2"
# The error of an agent that a usage limit stopped, as Claude Code 2.1
# writes it.
LIMIT = "You've hit your Fable limit \u00b7 resets Dec 24, 8am (America/New_York)"
# The error of an agent that an expired login stopped, as Claude Code 2.1
# writes it.
LOGIN = "Login expired \u00b7 Please run /login"


QUESTION = {
    "header": "Retry",
    "question": "Should the client retry?",
    "options": [
        {"label": "Retry", "description": "Retry three times.", "closes": []},
        {"label": "Fail", "description": "Fail at once.", "closes": []},
    ],
}
# The note of QUESTION when it ends without an answer.
UNANSWERED = (
    "Review decision: the review asked a question that the user has not answered."
    " Should the client retry? Options: Retry; Fail"
)
# A question about a second task that covers a part of the task under
# review. Its first option closes the second task.
OVERLAP = {
    "header": "Overlap",
    "question": "APP-0002 holds a part of APP-0001. Which task keeps it?",
    "options": [
        {
            "label": "Close APP-0002",
            "description": "APP-0001 covers every part of it.",
            "closes": [{"ref": "APP-0002", "kind": "duplicate", "duplicate_of": "APP-0001"}],
        },
        {"label": "Keep both", "description": "APP-0001 drops the part.", "closes": []},
    ],
}
ISSUE = {
    "title": "Docs name a removed flag",
    "type": "docs",
    "description": "## Observed\nx",
    "split": False,
}
FINDING = {
    "severity": "major",
    "location": "Proposed solution",
    "problem": "p",
    "evidence": "e",
    "fix": "f",
}
MINOR = {**FINDING, "severity": "minor"}


class InitTest(Case):
    def test_init_records_the_run_outside_the_git_config(self):
        # A sandboxed command cannot write the git config of the
        # repository. Git refuses each write of its config while its lock
        # file exists, so the lock file stands in for the sandbox.
        (self.repo / ".git" / "config.lock").touch()
        config = (self.repo / ".git" / "config").read_text()
        self.init()
        self.assertEqual((self.repo / ".git" / "config").read_text(), config)
        record = json.loads(self.record().read_text())
        self.assertEqual(record["run"], str(self.run))
        self.assertEqual(record["host"], socket.gethostname())
        self.assertEqual(self.state()["config"]["base"], "main")
        self.cmd("config", "--limit", "3")
        self.assertEqual(self.state()["config"]["limit"], 3)
        self.assertIn(f"run={self.run}", self.cmd("status"))

    def test_init_caps_each_launch_at_2_rounds_by_default(self):
        self.init()
        self.assertEqual(self.state()["config"]["rounds"], 2)
        self.cmd("config", "--rounds", "5")
        self.assertEqual(self.state()["config"]["rounds"], 5)

    def test_init_refuses_without_the_directory_of_records(self):
        del self.env[RUNS_DIR]
        err = self.refused("init", "--run", str(self.run), "--project", "app")
        self.assertIn(f"the variable {RUNS_DIR} names no directory", err)
        self.assertFalse(self.run.exists())

    def test_status_of_a_run_of_another_host(self):
        self.init()
        record = self.record()
        held = json.loads(record.read_text())
        record.write_text(json.dumps({**held, "host": "another-host"}))
        # The directory still exists on this host, so the commands take
        # the run.
        self.assertIn(f"run={self.run}", self.cmd("status"))
        shutil.rmtree(self.run)
        for command in (["status"], ["next"], ["config", "--limit", "3"]):
            with self.subTest(command=command):
                err = self.refused(*command)
                self.assertIn(
                    f"the host another-host recorded the run at {self.run} in"
                    f" {record}, and that directory does not exist on this host,"
                    " so the run belongs to another host. This host has no run"
                    " of this repository. Start one with init",
                    err,
                )
                self.assertNotIn("no run found", err)
        self.init()
        self.assertEqual(json.loads(record.read_text())["host"], socket.gethostname())

    def test_status_of_a_run_directory_that_is_gone(self):
        self.init()
        record = self.record()
        shutil.rmtree(self.run)
        err = self.refused("status")
        self.assertIn(
            f"no run found, because {record} names the run at {self.run}, which"
            " holds no state.json. Start one with init",
            err,
        )

    @unittest.skipIf(os.geteuid() == 0, "root writes to a read-only directory")
    def test_init_that_cannot_write_the_record_keeps_the_earlier_run(self):
        self.init()
        record = self.record()
        second = self.tmp / "second"
        record.parent.chmod(0o555)
        try:
            err = self.refused(
                "init", "--run", str(second), "--project", "app"
            )
            self.assertIn(f"init cannot record the run in {record}", err)
            self.assertNotIn("Traceback", err)
            self.assertEqual(json.loads(record.read_text())["run"], str(self.run))
            self.assertIn(f"run={self.run}", self.cmd("status"))
        finally:
            record.parent.chmod(0o755)

    def test_status_of_a_record_that_the_command_cannot_read(self):
        self.init()
        record = self.record()
        record.write_text('{"run": ')
        for command in (["status"], ["next"], ["config", "--limit", "3"]):
            with self.subTest(command=command):
                err = self.refused(*command)
                self.assertIn(
                    "no run found, because the command cannot read the record"
                    f" {record} (",
                    err,
                )
                self.assertNotIn("Traceback", err)
        second = self.tmp / "second"
        self.cmd("init", "--run", str(second), "--project", "app")
        self.assertEqual(json.loads(record.read_text())["run"], str(second))
        self.assertIn(f"run={second}", self.cmd("status"))

    def test_init_refuses_the_prefix_of_a_project(self):
        err = self.refused("init", "--run", str(self.run), "--project", "APP")
        self.assertIn("Pass --project app", err)

    def test_init_refuses_an_unknown_label(self):
        self.assertIn("does not know the label", self.refused(
            "init", "--run", str(self.run), "--project", "app", "--label", "nope"
        ))

    def test_init_refuses_an_epic_flag_without_an_epic(self):
        self.task("APP-0001")
        init = ("init", "--run", str(self.run), "--project", "app", "--epic")
        self.assertIn("APP-0001 is not an epic", self.refused(*init, "APP-0001"))
        self.assertIn("does not know the task", self.refused(*init, "APP-9999"))
        self.assertFalse(self.run.exists())

    def test_init_refuses_while_the_run_holds_an_unfinished_task(self):
        self.started("APP-0001")
        err = self.refused("init", "--run", str(self.run), "--project", "app")
        self.assertIn("1 unfinished task", err)
        self.assertIn("defer", err)

    def test_init_refuses_while_the_run_holds_an_open_ask(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[ISSUE])
        err = self.refused("init", "--run", str(self.run), "--project", "app")
        self.assertIn("1 unsettled ask", err)

    def test_a_new_run_takes_a_directory_beside_an_ended_run(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved")
        out = self.init("--pass", "2")
        self.assertIn(f"run={self.run}-2", out)

    def test_status_without_a_run_names_init(self):
        err = self.refused("status")
        self.assertIn(
            "no run found, because this host records no run of the repository in"
            f" {self.runs / 'aven-ultrareview'}/",
            err,
        )
        self.assertIn("Start one with init", err)


class QueueTest(Case):
    def test_next_takes_the_open_tasks_without_the_marker(self):
        self.task("APP-0001")
        self.task("APP-0002", is_epic=True)
        self.task("APP-0003", status="active")
        self.task("APP-0004", status="done")
        self.task("APP-0005", metadata={"review": "1"})
        self.task("APP-0006", deleted=True)
        self.task("OTH-0007", project="other")
        self.task("APP-0008", status="inbox")
        self.init()
        refs = [o["task"]["ref"] for o in self.launch()]
        self.assertEqual(sorted(refs), ["APP-0001", "APP-0008"])

    def test_a_status_filter_takes_active_tasks(self):
        self.task("APP-0001")
        self.task("APP-0003", status="active")
        self.init("--status", "active")
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0003"])

    def test_the_priority_and_label_filters_narrow_the_queue(self):
        self.task("APP-0001", priority="high", labels=["bug"])
        self.task("APP-0002", priority="high")
        self.task("APP-0003", labels=["bug"])
        self.init("--priority", "high", "--label", "bug")
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0001"])

    def test_the_epic_filter_takes_only_the_children_of_the_epics(self):
        for ref in ("APP-0001", "APP-0002", "APP-0003"):
            self.task(ref, is_epic=True)
        self.task("APP-0011", epic="APP-0001")
        self.task("APP-0012", epic="APP-0002")
        self.task("APP-0013", epic="APP-0003")
        self.task("APP-0014")
        self.task("APP-0015", epic="APP-0001", status="done")
        # aven takes a ref in lowercase, and it prints the ref in uppercase.
        out = self.init("--epic", "app-0001", "--epic", "APP-0002")
        self.assertIn("filters: --epic APP-0001 --epic APP-0002\n", out)
        self.assertEqual(
            [o["task"]["ref"] for o in self.launch()], ["APP-0011", "APP-0012"]
        )
        # A task that joins the epic during the run joins the queue.
        self.task("APP-0016", epic="APP-0001")
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0016"])

    def test_the_epic_filter_combines_with_the_other_filters(self):
        self.task("APP-0001", is_epic=True)
        self.task("APP-0011", epic="APP-0001", labels=["bug"])
        self.task("APP-0012", epic="APP-0001")
        self.task("APP-0013", labels=["bug"])
        self.init("--epic", "APP-0001", "--label", "bug")
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0011"])

    def test_pass_2_takes_a_task_that_passed_one_review(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.task("APP-0002", metadata={"review": "2"})
        self.init("--pass", "2")
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0001"])

    def test_a_marker_that_is_not_an_integer_counts_as_zero(self):
        self.task("APP-0001", metadata={"review": "pending"})
        self.init()
        self.launch()
        self.result("APP-0001", "approved")
        self.assertEqual(self.aven("APP-0001")["metadata"]["review"], "1")

    def test_next_starts_the_limit_by_priority(self):
        self.task("APP-0001", priority="low")
        self.task("APP-0002", priority="urgent")
        self.task("APP-0003", priority="high")
        self.init("--limit", "2")
        self.assertEqual(
            [o["task"]["ref"] for o in self.launch()], ["APP-0002", "APP-0003"]
        )
        self.assertEqual(self.states()["APP-0001"], "pending")
        objects, action = self.launches(self.cmd("next"))
        self.assertEqual(objects, [])
        self.assertIn("End the turn", action)

    def test_a_manual_run_holds_only_the_added_tasks(self):
        self.task("APP-0001")
        self.task("APP-0002", metadata={"review": "3"})
        self.init("--manual")
        self.assertEqual(self.launch(), [])
        self.cmd("add", "app-0002")
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0002"])

    def test_next_closes_a_task_that_someone_closed_outside_the_run(self):
        self.started("APP-0001")
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.change("APP-0001", status="done")
        self.cmd("next")
        self.assertEqual(self.states()["APP-0001"], "closed")
        self.assertEqual(self.asks(), [])
        self.assertIn("ended:", self.cmd("status"))

    def test_a_close_outside_the_run_reports_the_open_questions(self):
        for command in ("next", "asks"):
            with self.subTest(command):
                self.clean()
                self.setUp()
                self.started("APP-0001")
                self.result("APP-0001", "needs-user", questions=[QUESTION])
                self.change("APP-0001", status="done")
                p = self.call(command)
                self.assertEqual(p.returncode, 0, p.stderr)
                self.assertIn("ends the question A1 without an answer", p.stderr)
                self.assertIn(json.dumps(QUESTION["question"]), p.stderr)
                self.assertEqual(self.aven("APP-0001")["notes"], [UNANSWERED])


class DependencyTest(Case):
    """The stub records each dependency in the depends_on list of a task."""

    def refs(self, objects):
        return [o["task"]["ref"] for o in objects]

    def test_a_dependent_task_starts_after_its_dependency_settles(self):
        self.task("APP-0001", priority="low")
        self.task("APP-0002", priority="urgent", depends_on=["APP-0001"])
        self.task("APP-0003")
        self.init("--limit", "5")
        # APP-0002 comes first by priority, and it waits for APP-0001.
        self.assertEqual(self.refs(self.launch()), ["APP-0001", "APP-0003"])
        self.assertEqual(self.states()["APP-0002"], "pending")
        self.assertIn(
            'pending APP-0002 "title of APP-0002" (waits for APP-0001)',
            self.cmd("status"),
        )
        objects, action = self.launches(self.cmd("next"))
        self.assertEqual(objects, [])
        self.assertIn("End the turn. 2 agents run", action)
        self.result("APP-0003", "approved")
        self.assertIn("End the turn. 1 agent runs", self.cmd("status"))
        self.assertIn("ultrareview.py next", self.result("APP-0001", "approved"))
        self.assertEqual(self.refs(self.launch()), ["APP-0002"])

    def test_a_held_task_leaves_its_slot_to_a_task_of_lower_priority(self):
        self.task("APP-0001", priority="low")
        self.task("APP-0002", priority="urgent", depends_on=["APP-0001"])
        self.init("--limit", "1")
        # APP-0002 comes first by priority, so next gives the one slot
        # to APP-0001 only when next skips the held task before it
        # counts.
        self.assertEqual(self.refs(self.launch()), ["APP-0001"])
        self.assertIn("End the turn. 1 agent runs", self.cmd("status"))

    def test_a_dependency_that_waits_for_the_user_holds_back_its_dependent(self):
        self.task("APP-0001")
        self.task("APP-0002", depends_on=["APP-0001"])
        self.init()
        self.assertEqual(self.refs(self.launch()), ["APP-0001"])
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        objects, action = self.launches(self.cmd("next"))
        self.assertEqual(objects, [])
        self.assertTrue(action.startswith("ask:"), action)
        self.cmd("asks")
        self.assertIn("ultrareview.py next", self.cmd("answer", "A1", "Retry"))
        # The answer sends APP-0001 back to pending, and it starts first.
        self.assertEqual(self.refs(self.launch()), ["APP-0001"])
        self.result("APP-0001", "approved")
        self.assertEqual(self.refs(self.launch()), ["APP-0002"])

    def test_a_task_waits_while_a_task_that_depends_on_it_is_inflight(self):
        self.task("APP-0001")
        self.task("APP-0002")
        self.init("--manual")
        self.cmd("add", "APP-0002")
        self.assertEqual(self.refs(self.launch()), ["APP-0002"])
        # A reviser of APP-0002 links it to APP-0001.
        self.change("APP-0002", depends_on=["APP-0001"])
        self.cmd("add", "APP-0001")
        objects, action = self.launches(self.cmd("next"))
        self.assertEqual(objects, [])
        self.assertIn("End the turn", action)
        self.result("APP-0002", "approved")
        self.assertEqual(self.refs(self.launch()), ["APP-0001"])

    def test_a_dependency_outside_the_run_does_not_hold_a_task_back(self):
        self.task("APP-0001", status="active")
        self.task("APP-0002", depends_on=["APP-0001"])
        self.init()
        self.assertEqual(self.refs(self.launch()), ["APP-0002"])

    def test_a_settled_dependency_does_not_hold_a_task_back(self):
        self.task("APP-0001")
        self.task("APP-0002", depends_on=["APP-0001"])
        self.init("--manual")
        self.cmd("add", "APP-0001")
        self.launch()
        self.result("APP-0001", "approved")
        self.cmd("add", "APP-0002")
        self.assertEqual(self.refs(self.launch()), ["APP-0002"])


class AddTest(Case):
    def test_add_refuses_what_the_run_cannot_review(self):
        self.task("APP-0001", is_epic=True)
        self.task("APP-0002", status="canceled")
        self.task("OTH-0003", project="other")
        self.init("--manual")
        self.assertIn("is an epic", self.refused("add", "APP-0001"))
        self.assertIn("is canceled", self.refused("add", "APP-0002"))
        self.assertIn("belongs to the project other", self.refused("add", "OTH-0003"))
        self.assertIn("does not know the task", self.refused("add", "APP-9999"))
        self.assertEqual(self.states(), {})

    def test_add_sets_a_settled_task_back_to_pending(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved")
        self.assertIn("another review", self.cmd("add", "APP-0001"))
        self.assertEqual(self.states()["APP-0001"], "pending")
        self.launch()
        self.result("APP-0001", "approved")
        self.assertEqual(self.aven("APP-0001")["metadata"]["review"], "1")


class LaunchTest(Case):
    def test_next_prints_the_first_agent_of_each_launch(self):
        self.task("APP-0001", title='A "quoted" title')
        self.init("--rounds", "4", "--model", "reviewer=opus", "--model", "default=fable")
        (o,), action = self.launches(self.cmd("next"))
        self.assertEqual(o["rounds"], 4)
        self.assertEqual(o["base"], "main")
        self.assertEqual(o["task"]["title"], 'A "quoted" title')
        self.assertNotIn("resume", o["task"])
        self.assertIn("pass each field of its object to the Agent tool", action)
        agent = o["agent"]
        self.assertEqual(
            set(agent), {"description", "subagent_type", "model", "prompt"}
        )
        self.assertEqual(agent["description"], "review APP-0001 r1")
        self.assertEqual((agent["subagent_type"], agent["model"]), (AGENT_TYPE, "opus"))
        text = self.result_path(agent).with_suffix(".md").read_text()
        self.assertIn("You are an adversarial reviewer of one tracked task.", text)
        wt = Path(o["task"]["wt"])
        self.assertEqual(wt.name, "review-APP-0001")
        self.assertEqual((wt / "f").read_text(), "x\n")
        head = subprocess.run(
            ["git", "symbolic-ref", "-q", "HEAD"], cwd=wt, env=self.env, check=False
        )
        self.assertNotEqual(head.returncode, 0, "the worktree must have a detached HEAD")
        self.assertTrue((Path(o["task"]["dir"]) / "before.md").is_file())

    def test_the_output_of_a_launch_holds_no_task_text(self):
        # The orchestrator reads this output, and the texts of the fixes
        # of one task can take many kilobytes.
        self.task("APP-0001")
        self.task("APP-0002")
        self.init()
        self.launch()
        fix = {"ref": "APP-0002", "problem": "p" * 5000, "fix": "f" * 5000}
        self.result("APP-0001", "approved", fixes=[fix])
        self.result("APP-0002", "approved")
        for command in (("next",), ("relaunch", "APP-0002")):
            with self.subTest(command=command):
                out = self.cmd(*command)
                self.assertLess(len(out.replace(str(self.tmp), "")), 500, out)
                self.assertNotIn("title of", out)
                (o,), action = self.launches(out)
                self.assertEqual(o["task"]["resume"]["fixes"][0]["fix"], "f" * 5000)
                self.assertIn("to the Agent tool as it stands", action)

    def test_a_launch_writes_no_status(self):
        self.started("APP-0001")
        self.assertEqual(self.ran("edit"), [])
        self.assertEqual(self.aven("APP-0001")["status"], "todo")

    def test_the_worktree_belongs_to_the_work_clone(self):
        # A sandboxed command cannot write the worktree records of the
        # main checkout, so the worktree belongs to a clone of its own.
        self.started("APP-0001")
        listed = subprocess.run(
            ["git", "worktree", "list", "--porcelain"],
            cwd=self.repo,
            env=self.env,
            check=True,
            capture_output=True,
            text=True,
        ).stdout
        self.assertEqual(listed.count("worktree "), 1, listed)
        self.assertFalse((self.repo / ".git" / "worktrees").exists())

    def test_each_launch_cuts_a_new_worktree_from_the_base(self):
        self.started("APP-0001")
        wt = self.run / "tasks" / "APP-0001" / "review-APP-0001"
        (wt / "left").write_text("an agent left this file\n")
        (self.repo / "g").write_text("y\n")
        git("add", "g", cwd=self.repo, env=self.env)
        git("commit", "-q", "-m", "second", cwd=self.repo, env=self.env)
        self.cmd("relaunch", "APP-0001")
        self.assertFalse((wt / "left").exists())
        self.assertTrue((wt / "g").exists())

    def test_status_in_another_session_says_to_continue_the_inflight_tasks(self):
        # The agents of the first session ended with it, so its inflight
        # tasks never wake the second session.
        self.task("APP-0001")
        self.env[SESSION] = "first"
        self.init()
        (first,) = self.launch()
        self.assertNotIn("Another session", self.cmd("status"))
        self.env[SESSION] = "second"
        action = self.cmd("status").rpartition("\nACTION ")[2]
        self.assertIn("Another session started the inflight tasks.", action)
        self.assertIn("run `ultrareview.py step <ref>` for each of them", action)
        self.assertIn(str(REFERENCES / "resume.md"), action)
        self.assertEqual(self.waiting("APP-0001"), first["agent"])
        self.assertNotIn("Another session", self.cmd("status"))

    def test_another_session_checks_a_stop_before_it_continues_the_tasks(self):
        # An agent fails at a recorded limit and with an expired login. So
        # the session first waits for the end of each of them.
        for errors, flags in (
            ((LIMIT,), ["--usage-reset"]),
            ((LOGIN,), ["--signed-in"]),
            ((LIMIT, LOGIN), ["--signed-in", "--usage-reset"]),
        ):
            for paused in (False, True):
                with self.subTest(errors=errors, paused=paused):
                    self.setUp()
                    self.env[SESSION] = "first"
                    refs = ("APP-0001", "APP-0002")
                    self.started(*refs, flags=("--limit", "2"))
                    for error in errors:
                        self.stopped("APP-0001", error)
                    if paused:
                        self.cmd("pause")
                    self.env[SESSION] = "second"
                    # A next command without a flag does not change the steps.
                    for command in ("status", "next", "status"):
                        action = self.cmd(command).rpartition("ACTION ")[2]
                        self.assertIn("Do not start an agent", action)
                        self.assertNotIn("ultrareview.py step", action)
                    for flag in flags:
                        self.assertEqual(self.state()["session"], "first")
                        launched, action = self.launches(self.cmd("next", flag))
                    # The stopped agent starts again, and the action names the
                    # other task, because no notification comes for it.
                    self.assertEqual([o["task"]["ref"] for o in launched], ["APP-0001"])
                    self.assertIn("Another session started APP-0002.", action)
                    self.assertIn("`ultrareview.py step <ref>`", action)
                    self.assertEqual(self.state()["session"], "second")
                    self.waiting("APP-0002")

    def test_next_in_another_session_records_that_session(self):
        # Without the record, status in the second session asks for a
        # second agent of each task that the session started.
        for flags in ((), ("--signed-in",)):
            with self.subTest(flags=flags):
                self.setUp()
                self.env[SESSION] = "first"
                self.started("APP-0001")
                if flags:
                    self.stopped("APP-0001", LOGIN)
                else:
                    self.result("APP-0001", "approved")
                    self.task("APP-0002")
                self.env[SESSION] = "second"
                launched, _ = self.launches(self.cmd("next", *flags))
                self.assertEqual(len(launched), 1)
                self.assertEqual(self.state()["session"], "second")
                self.assertNotIn("Another session started", self.cmd("status"))

    def test_relaunch_refuses_a_settled_task(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved")
        self.assertIn("is reviewed", self.refused("relaunch", "APP-0001"))

    def test_relaunch_starts_over_and_refuses_during_a_stop(self):
        self.started("APP-0001")
        self.stopped("APP-0001", LIMIT)
        self.assertIn("a usage limit stopped", self.refused("relaunch", "APP-0001"))
        ((again,), _) = self.launches(self.cmd("next", "--usage-reset"))
        ((over,), _) = self.launches(self.cmd("relaunch", "APP-0001"))
        self.assertIn("/1-1.md", again["agent"]["prompt"])
        self.assertIn("/2-1.md", over["agent"]["prompt"])


class StepTest(Case):
    """The step command takes a launch from one agent to its result."""

    def test_a_launch_runs_from_its_first_agent_to_its_result(self):
        self.task("APP-0001")
        self.init("--model", "reviser=opus")
        (launch,) = self.launch()
        (o,), action = self.launches(self.ended("APP-0001", launch["agent"], CHANGES))
        self.assertTrue(action.startswith("Start the agent of the AGENT line"), action)
        self.assertTrue(action.endswith("Then end the turn."), action)
        self.assertEqual(o["agent"]["description"], "revise APP-0001 r1")
        self.assertEqual(o["agent"]["model"], "opus")
        out = self.ended("APP-0001", o["agent"], revised(1, summary="It holds."))
        (o,), _ = self.launches(out)
        self.assertNotIn("model", o["agent"])
        out = self.ended("APP-0001", o["agent"], APPROVE)
        self.assertIn("RESULT APP-0001 reviewed review=1", out)
        self.assertIn("ACTION The run has ended.", out)
        self.assertEqual(self.aven("APP-0001")["notes"], ["Review 1 passed. It holds."])
        d = self.run / "tasks" / "APP-0001"
        res = json.loads((d / "result-1.json").read_text())
        self.assertEqual((res["status"], res["rounds"]), ("approved", 2))
        # The task has settled, so another notification changes nothing.
        file = self.transcript(o["agent"])
        self.assertIn("takes only an inflight task", self.refused("step", "APP-0001", file))
        self.assertEqual(len(self.aven("APP-0001")["notes"]), 1)

    def test_an_agent_without_a_valid_result_gets_one_retry(self):
        # name: (the result that the agent wrote, the error that ended it)
        cases = {
            "no result": (None, None),
            "an API error": (None, "API Error: Connection error."),
            "a result that does not match the schema": ({"verdict": "approve"}, None),
        }
        for name, (result, error) in cases.items():
            with self.subTest(name):
                self.setUp()
                self.started("APP-0001")
                agent = self.waiting("APP-0001")
                (o,), _ = self.launches(self.ended("APP-0001", agent, result, error))
                self.assertEqual(o["agent"]["description"], "review APP-0001 r1 retry")
                out = self.ended("APP-0001", o["agent"], result, error)
                self.assertIn("RESULT APP-0001 pending, for one relaunch", out)
                self.assertEqual(self.aven("APP-0001")["notes"], [])

    def test_the_notification_of_an_earlier_launch_changes_nothing(self):
        self.started("APP-0001")
        earlier = self.waiting("APP-0001")
        self.cmd("relaunch", "APP-0001")
        out = self.ended("APP-0001", earlier, APPROVE, LIMIT)
        self.assertIn("does not wait for that agent", out)
        self.assertIn("ACTION End the turn. 1 agent runs", out)
        self.assertNotIn("usage limit", self.cmd("status"))

    def test_step_refuses_a_missing_file_and_a_launch_it_cannot_continue(self):
        self.started("APP-0001")
        missing = self.tmp / "missing.output"
        err = self.refused("step", "APP-0001", str(missing))
        self.assertIn(f"{missing} does not exist", err)
        self.assertIn("<output-file> tag", err)
        record = self.run / "tasks" / "APP-0001" / "launch.json"
        held = json.loads(record.read_text())
        held["results"] = [{"label": "plan", "result": {}}]
        record.write_text(json.dumps(held))
        err = self.refused("step", "APP-0001")
        self.assertIn("another version of the skill started the launch", err)
        self.assertIn("`ultrareview.py relaunch APP-0001`", err)
        self.assertEqual(self.states()["APP-0001"], "inflight")


class ResultTest(Case):
    def test_an_approval_sets_the_marker_and_adds_a_note(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        fields = {"rounds": 1, "summary": "The fix holds."}
        out = self.result("APP-0001", "approved", **fields)
        self.assertIn("RESULT APP-0001 reviewed review=2", out)
        task = self.aven("APP-0001")
        self.assertEqual(task["metadata"]["review"], "2")
        self.assertEqual(task["notes"], ["Review 2 passed. The fix holds."])
        self.assertEqual(task["status"], "todo")
        d = self.run / "tasks" / "APP-0001"
        self.assertFalse((d / "review-APP-0001").exists())
        self.assertIn("ended:", self.cmd("status"))

    def test_a_second_approval_in_a_run_keeps_the_count(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.cmd("answer", "A1", "Create and review")
        self.cmd("add", "APP-0001", "--issue", "A1")
        self.launch()
        out = self.result("APP-0001", "approved", summary="The issue is covered.")
        self.assertIn("RESULT APP-0001 reviewed review=2", out)
        task = self.aven("APP-0001")
        self.assertEqual(task["metadata"]["review"], "2")
        self.assertEqual(task["notes"][-1], "Review 2 passed. The issue is covered.")

    def test_an_approval_after_a_removed_marker_counts_from_the_first_launch(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.assertNotIn("review", self.aven("APP-0001")["metadata"])
        self.cmd("answer", "A1", "Retry")
        self.launch()
        out = self.result("APP-0001", "approved")
        self.assertIn("RESULT APP-0001 reviewed review=2", out)
        self.assertEqual(self.aven("APP-0001")["metadata"]["review"], "2")

    def test_a_result_without_an_approval_removes_the_marker_of_the_run(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved")
        self.cmd("add", "APP-0001")
        self.launch()
        self.result("APP-0001", "unconverged", findings=[FINDING])
        self.assertNotIn("review", self.aven("APP-0001")["metadata"])

    def test_a_second_call_after_a_failed_write_repeats_no_write(self):
        self.started("APP-0001")
        output = self.write_result("APP-0001", "approved")
        self.fail_file.write_text("note")
        self.assertIn("aven note", self.not_applied(output))
        self.assertEqual(self.states()["APP-0001"], "inflight")
        self.applied(output)
        marker = [argv for argv in self.ran("edit") if "--metadata" in argv]
        self.assertEqual(len(marker), 1)
        self.assertEqual(len(self.aven("APP-0001")["notes"]), 1)
        self.assertEqual(self.states()["APP-0001"], "reviewed")

    def test_questions_make_the_task_wait_and_remove_the_marker(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        out = self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.assertIn("waiting for the user", out)
        self.assertIn("ACTION ask:", out)
        self.assertNotIn("review", self.aven("APP-0001")["metadata"])
        (ask,) = self.asks()
        self.assertEqual((ask["kind"], ask["ref"]), ("question", "APP-0001"))
        self.assertNotIn("ended:", self.cmd("status"))

    def test_a_task_without_the_marker_needs_no_removal(self):
        self.started("APP-0001")
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.assertEqual(self.ran("edit"), [])

    def test_an_approval_with_minor_findings_keeps_them_in_its_note(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        self.result("APP-0001", "approved", summary="The fix holds.", findings=[MINOR])
        (note,) = self.aven("APP-0001")["notes"]
        self.assertTrue(note.startswith("Review 2 passed. The fix holds."), note)
        self.assertIn("1. [minor] Proposed solution: p", note)
        self.assertEqual(self.aven("APP-0001")["metadata"]["review"], "2")

    def test_an_unconverged_task_gets_its_findings_as_a_note(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        out = self.result("APP-0001", "unconverged", findings=[FINDING])
        self.assertIn("noted", out)
        (note,) = self.aven("APP-0001")["notes"]
        self.assertIn("1. [major] Proposed solution: p", note)
        self.assertNotIn("review", self.aven("APP-0001")["metadata"])
        self.assertEqual(self.asks(), [])
        self.assertIn("ended:", self.cmd("status"))

    def test_an_unconverged_task_asks_its_questions(self):
        self.started("APP-0001")
        out = self.result(
            "APP-0001", "unconverged", findings=[FINDING], questions=[QUESTION]
        )
        self.assertIn("waiting for the user", out)
        self.assertIn("ACTION ask:", out)
        (note,) = self.aven("APP-0001")["notes"]
        self.assertIn("1. [major] Proposed solution: p", note)
        self.assertNotIn("Should the client retry?", note)
        batch, _ = self.objects(self.cmd("asks"))
        (question,) = batch["asks"]
        self.assertEqual("Should the client retry?", question["question"])
        self.cmd("answer", "A1", "Retry")
        (o,) = self.launch()
        self.assertEqual(
            o["task"]["resume"],
            {
                "round": 2,
                "answers": [{"question": "Should the client retry?", "answer": "Retry"}],
                "orchestrated": [],
                "fixes": [],
                "asked": ["Should the client retry?"],
                "reported": [],
                "light": False,
            },
        )

    def test_an_unconverged_question_keeps_the_answers_that_no_launch_applied(self):
        self.started("APP-0001", "APP-0002")
        fix = {"ref": "APP-0001", "problem": "The title is stale.", "fix": "Retitle it."}
        self.result("APP-0002", "approved", fixes=[fix])
        out = self.result(
            "APP-0001", "unconverged", findings=[FINDING], questions=[QUESTION]
        )
        self.assertIn("RESULT APP-0001 waiting for the user", out)
        self.assertEqual(len(self.aven("APP-0001")["notes"]), 1)
        self.cmd("answer", "A1", "Retry")
        (o,) = self.launch()
        self.assertEqual(
            o["task"]["resume"]["answers"],
            [{"question": "Should the client retry?", "answer": "Retry"}],
        )
        self.assertEqual(
            o["task"]["resume"]["fixes"],
            [{"from": "APP-0002", "problem": "The title is stale.", "fix": "Retitle it."}],
        )

    def test_one_error_relaunches_and_two_errors_note_the_task(self):
        self.started("APP-0001")
        out = self.result("APP-0001", "error", notes="the reviewer returned nothing")
        self.assertIn("pending, for one relaunch", out)
        self.assertEqual(self.aven("APP-0001")["notes"], [])
        self.launch()
        self.result("APP-0001", "error", notes="the reviewer returned nothing")
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.assertIn("two launches in a row", self.aven("APP-0001")["notes"][0])

    def test_a_stop_does_not_count_as_an_error(self):
        for error, flag in ((LIMIT, "--usage-reset"), (LOGIN, "--signed-in")):
            with self.subTest(error=error):
                self.setUp()
                self.started("APP-0001")
                agent = self.waiting("APP-0001")
                for _ in range(3):
                    out = self.stopped("APP-0001", error)
                    self.assertIn(
                        "APP-0001 remains inflight, and it waits for the agent review", out
                    )
                    self.assertIn("(waits for next)", self.cmd("status"))
                    (o,), _ = self.launches(self.cmd("next", flag))
                    self.assertEqual(o["agent"], agent)
                self.assertEqual(self.state()["tasks"]["APP-0001"]["errors"], 0)
                self.assertNotIn("(waits for next)", self.cmd("status"))
                self.assertEqual(self.aven("APP-0001")["notes"], [])

    def test_texts_that_stop_a_run(self):
        # Each text of an error, with the cause that the script finds.
        texts = {
            LIMIT: "usageLimit",
            "You've hit your weekly limit \u00b7 resets Nov 26, 8am \u00b7 out of usage credits": "usageLimit",
            "You've hit your limit": "usageLimit",
            "You're out of usage credits. Run /usage-credits to keep using Fable": "usageLimit",
            "Usage limit reached": "usageLimit",
            LOGIN: "expiredLogin",
            "Login reached its time limit \u00b7 Please run /login": "expiredLogin",
            "Failed to authenticate: this login reached its time limit": "expiredLogin",
            "Failed to authenticate: OAuth session expired and could not be refreshed": "expiredLogin",
            "Failed to authenticate: your claude.ai login expired. Claude Code tried to renew it": "expiredLogin",
            "Failed to authenticate: OAuth token revoked. Log in again.": "expiredLogin",
            "Failed to authenticate. API Error: 401 OAuth access token has expired": "expiredLogin",
            "Failed to authenticate. API Error: 401 OAuth token has expired. Please obtain a new token": "expiredLogin",
            "OAuth token revoked \u00b7 Please run /login": "expiredLogin",
            "Context limit reached": None,
        }
        for text, cause in texts.items():
            with self.subTest(text=text):
                found = [key for key, pattern in STOPS.items() if pattern.search(text)]
                self.assertEqual(found[:1], [cause] if cause else [])

    def test_a_usage_limit_stops_the_launches_until_its_reset(self):
        self.started("APP-0001", "APP-0002", flags=("--limit", "2"))
        self.task("APP-0003")
        out = self.stopped("APP-0001", LIMIT)
        action = out.rpartition("\nACTION ")[2]
        self.assertTrue(action.startswith("Do not start an agent"), action)
        for part in (LIMIT, "on the model claude-fable-5-2", "`ultrareview.py next --usage-reset`"):
            self.assertIn(part, action)
        # The result of another launch and a plain next change nothing.
        self.assertIn(action, self.result("APP-0002", "approved"))
        self.assertEqual(self.launches(self.cmd("next")), ([], action.strip()))
        status = self.cmd("status")
        self.assertIn(f"usage limit: {LIMIT} model=claude-fable-5-2\n", status)
        self.assertIn(action, status)
        launched, _ = self.launches(self.cmd("next", "--usage-reset"))
        self.assertEqual([o["task"]["ref"] for o in launched], ["APP-0001", "APP-0003"])
        self.assertNotIn("usage limit:", self.cmd("status"))

    def test_an_expired_login_stops_the_launches_until_the_user_signs_in(self):
        self.started("APP-0001", "APP-0002", flags=("--limit", "2"))
        self.task("APP-0003")
        out = self.stopped("APP-0001", LOGIN)
        action = out.rpartition("\nACTION ")[2]
        self.assertTrue(action.startswith("Do not start an agent"), action)
        for part in (LOGIN, "ask the user to run `/login`", "`ultrareview.py next --signed-in`"):
            self.assertIn(part, action)
        self.assertIn(str(REFERENCES / "resume.md"), action)
        self.assertIn(action, self.stopped("APP-0002", LOGIN))
        # The reset of a usage limit does not renew the login.
        for flags in ([], ["--usage-reset"]):
            self.assertEqual(self.launches(self.cmd("next", *flags)), ([], action.strip()))
        status = self.cmd("status")
        self.assertIn(f"\nexpired login: {LOGIN}\n", status)
        self.assertIn(action, status)
        launched, _ = self.launches(self.cmd("next", "--signed-in"))
        self.assertEqual([o["task"]["ref"] for o in launched], ["APP-0001", "APP-0002"])
        self.assertNotIn("expired login:", self.cmd("status"))

    def test_a_usage_limit_outlasts_an_expired_login(self):
        # The check of the limit needs a login, so the login comes first,
        # whichever error the run recorded last.
        for first, second in ((LIMIT, LOGIN), (LOGIN, LIMIT)):
            with self.subTest(first=first):
                self.setUp()
                self.started("APP-0001", "APP-0002", flags=("--limit", "2"))
                self.stopped("APP-0001", first)
                out = self.stopped("APP-0002", second)
                self.assertIn("`ultrareview.py next --signed-in`", out)
                launched, action = self.launches(self.cmd("next", "--signed-in"))
                self.assertEqual(launched, [])
                self.assertIn("`ultrareview.py next --usage-reset`", action)
                launched, _ = self.launches(self.cmd("next", "--usage-reset"))
                self.assertEqual(len(launched), 2)

    def test_the_user_answers_the_rest_of_a_batch_during_a_usage_limit(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=[QUESTION], issues=[ISSUE])
        self.cmd("asks")
        self.assertIn("ultrareview.py asks", self.stopped("APP-0002", LIMIT))
        self.cmd("answer", "A1", "Retry")
        self.assertIn("ACTION Do not start", self.cmd("answer", "A2", "Skip"))

    def test_an_error_stores_what_the_finished_agents_returned(self):
        fix = {"ref": "APP-0002", "problem": "The title is stale.", "fix": "Retitle it."}
        self.started("APP-0001", "APP-0002")
        self.change("APP-0001", description="rewritten")
        out = self.result(
            "APP-0001",
            "error",
            rounds=2,
            questions=[QUESTION],
            issues=[ISSUE],
            fixes=[fix],
            proposal={"status": "", "priority": "high", "project": "", "reason": "r"},
        )
        self.assertIn("RESULT APP-0001 waiting for the user", out)
        self.assertIn("FIX APP-0002 gets the fix from APP-0001", out)
        self.assertEqual([a["kind"] for a in self.asks()], ["question", "proposal", "issue"])
        (note,) = self.aven("APP-0001")["notes"]
        self.assertIn("description before the review", note)
        self.cmd("answer", "A1", "Retry")
        self.assertEqual(self.states()["APP-0001"], "pending")
        (o,), _ = self.launches(self.cmd("next"))
        resume = o["task"]["resume"]
        self.assertEqual(resume["round"], 2)
        self.assertEqual(len(resume["answers"]), 1)
        self.assertEqual(resume["reported"], [ISSUE["title"]])
        self.assertEqual(o["rounds"], 2)

    PROPOSAL = {"status": "", "priority": "high", "project": "", "reason": "r"}

    def test_the_proposal_of_an_error_outlives_a_relaunch_without_one(self):
        self.started("APP-0001")
        self.result("APP-0001", "error", rounds=2, proposal=self.PROPOSAL)
        self.launch()
        out = self.result("APP-0001", "approved", rounds=2)
        self.assertEqual([(a["id"], a["kind"]) for a in self.asks()], [("A1", "proposal")])
        self.assertIn("ultrareview.py asks", out.rpartition("\nACTION ")[2])

    def test_a_later_proposal_replaces_the_proposal_of_an_error(self):
        self.started("APP-0001")
        self.result("APP-0001", "error", rounds=2, proposal=self.PROPOSAL)
        self.launch()
        self.result("APP-0001", "approved", proposal={**self.PROPOSAL, "priority": "low"})
        (ask,) = self.asks()
        self.assertEqual((ask["id"], ask["data"]["priority"]), ("A2", "low"))
        # A finished review made that proposal, so a later review without
        # a proposal settles it.
        self.cmd("add", "APP-0001")
        self.launch()
        self.result("APP-0001", "approved")
        self.assertEqual(self.asks(), [])

    def test_an_error_keeps_the_open_proposal_of_an_earlier_review(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", proposal=self.PROPOSAL)
        self.cmd("add", "APP-0001")
        self.launch()
        self.result("APP-0001", "error")
        self.assertEqual([(a["id"], a["kind"]) for a in self.asks()], [("A1", "proposal")])

    def test_an_error_of_a_task_that_aven_does_not_know_does_not_edit_aven(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        db = self.db()
        del db["tasks"]["APP-0001"]
        db["log"] = []
        self.db_path.write_text(json.dumps(db))
        out = self.result(
            "APP-0001", "error", rounds=2, issues=[ISSUE], proposal=self.PROPOSAL
        )
        self.assertIn("RESULT APP-0001 pending", out)
        self.assertEqual(self.states()["APP-0001"], "pending")
        self.assertEqual([a["kind"] for a in self.asks()], ["issue"])
        self.assertEqual(self.ran("edit") + self.ran("note"), [])

    def test_a_second_error_with_a_question_waits_for_the_user(self):
        self.started("APP-0001")
        self.result("APP-0001", "error")
        self.launch()
        self.assertIn("waiting for the user", self.result("APP-0001", "error", questions=[QUESTION]))
        self.cmd("answer", "A1", "Retry")
        self.launch()
        self.result("APP-0001", "error")
        self.assertEqual(self.states()["APP-0001"], "noted")

    def test_an_error_after_a_change_removes_the_marker(self):
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        self.result("APP-0001", "error", rounds=1)
        self.assertEqual(self.aven("APP-0001")["metadata"], {"review": "1"})
        self.setUp()
        self.task("APP-0001", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        self.result("APP-0001", "error", rounds=2)
        self.assertEqual(self.aven("APP-0001")["metadata"], {})
        self.launch()
        self.result("APP-0001", "approved", rounds=2)
        self.assertEqual(self.aven("APP-0001")["metadata"], {"review": "2"})

    def test_a_usage_limit_in_the_final_review_keeps_the_review_open(self):
        # A final reviewer that returned nothing ends a launch as
        # unconverged. A limit does not end the launch.
        self.task("APP-0001")
        self.init("--rounds", "1")
        (o,) = self.launch()
        (o,), _ = self.launches(self.ended("APP-0001", o["agent"], CHANGES))
        (o,), _ = self.launches(self.ended("APP-0001", o["agent"], revised(1)))
        self.assertEqual(o["agent"]["description"], "review APP-0001 final")
        self.stopped("APP-0001", LIMIT)
        self.assertEqual(self.aven("APP-0001")["notes"], [])
        (again,), _ = self.launches(self.cmd("next", "--usage-reset"))
        self.assertEqual(again["agent"], o["agent"])

    def test_two_errors_note_a_fix_that_no_launch_applied(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "error")
        self.result(
            "APP-0002",
            "approved",
            fixes=[{"ref": "APP-0001", "problem": "The title is stale.", "fix": "Retitle it."}],
        )
        self.launch()
        self.result("APP-0001", "error")
        self.assertEqual(self.states()["APP-0001"], "noted")
        notes = self.aven("APP-0001")["notes"]
        self.assertEqual(len(notes), 2, notes)
        self.assertIn("two launches in a row", notes[0])
        self.assertIn("Apply this fix: Retitle it.", notes[1])

    def test_an_error_after_a_result_counts_from_zero(self):
        self.started("APP-0001")
        self.result("APP-0001", "error")
        self.launch()
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.cmd("answer", "A1", "Retry")
        self.launch()
        self.result("APP-0001", "error")
        self.assertEqual(self.states()["APP-0001"], "pending")

    def test_a_rewritten_description_keeps_the_original_in_one_note(self):
        self.started("APP-0001")
        self.change("APP-0001", description="rewritten")
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        (note,) = self.aven("APP-0001")["notes"]
        self.assertIn("description of APP-0001", note)
        self.cmd("answer", "A1", "Retry")
        self.launch()
        self.change("APP-0001", description="rewritten again")
        self.result("APP-0001", "approved")
        originals = [n for n in self.aven("APP-0001")["notes"] if "before the review" in n]
        self.assertEqual(len(originals), 1)

    def test_a_result_stores_its_proposal_and_its_issues(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "approved",
            proposal={"status": "todo", "priority": "high", "project": "", "reason": "r"},
            issues=[ISSUE, {**ISSUE, "title": "docs name a removed flag"}],
        )
        proposal, issue = self.asks()
        # The task already has the status todo, so the proposal leaves it out.
        self.assertEqual(proposal["data"], {"priority": "high", "reason": "r"})
        self.assertEqual(Path(issue["data"]["file"]).read_text(), "## Observed\nx\n")
        self.assertEqual(self.aven("APP-0001")["priority"], "none")
        self.assertNotIn("ended:", self.cmd("status"))

    def test_a_relaunch_replaces_the_asks_of_the_earlier_launch(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "needs-user",
            questions=[QUESTION],
            proposal={"status": "", "priority": "high", "project": "", "reason": "r"},
            issues=[ISSUE],
        )
        self.cmd("answer", "A1", "Retry")
        self.launch()
        self.result(
            "APP-0001",
            "approved",
            proposal={"status": "", "priority": "low", "project": "", "reason": "r"},
            issues=[ISSUE],
        )
        kinds = [(a["kind"], a["data"].get("priority")) for a in self.asks()]
        self.assertEqual(sorted(kinds, key=str), [("issue", None), ("proposal", "low")])

    def add_scratch(self):
        """Fill the scratch directory of APP-0001.

        Return the small files and the large files of the directory. A
        symbolic link in the directory points to a large file outside the
        directory, which counts as a small file.
        """
        scratch = self.run / "tasks" / "APP-0001" / "scratch"
        limit = 100 * 1024
        outside = self.tmp / "outside.bin"
        outside.write_bytes(bytes(limit + 1))
        (scratch / "link.bin").symlink_to(outside)
        small = [scratch / "patches" / "fix.patch", scratch / "limit.bin"]
        large = [scratch / name / "large.bin" for name in (".", "555", "000")]
        for file, size in [*((f, limit) for f in small), *((f, limit + 1) for f in large)]:
            file.parent.mkdir(exist_ok=True)
            file.write_bytes(bytes(size))
        (scratch / "555").chmod(0o555)
        (scratch / "000").chmod(0o000)
        before = self.run / "tasks" / "APP-0001" / "before.md"
        return [*small, outside, scratch / "link.bin", before], large

    def test_an_approval_deletes_the_large_scratch_files(self):
        self.started("APP-0001")
        small, large = self.add_scratch()
        self.result("APP-0001", "approved")
        self.assertEqual(self.states()["APP-0001"], "reviewed")
        self.assertEqual([f for f in small if not f.exists()], [])
        self.assertEqual([f for f in large if f.exists()], [])

    def test_a_result_without_an_approval_keeps_the_scratch_files(self):
        cases = {
            "noted": ("unconverged", {"findings": [FINDING]}),
            "waiting": ("needs-user", {"questions": [QUESTION]}),
        }
        for state, (status, fields) in cases.items():
            with self.subTest(state=state):
                self.setUp()
                self.started("APP-0001")
                small, large = self.add_scratch()
                self.result("APP-0001", status, **fields)
                self.assertEqual(self.states()["APP-0001"], state)
                # The test cannot look into the directory without a mode.
                (self.run / "tasks" / "APP-0001" / "scratch" / "000").chmod(0o755)
                self.assertEqual([f for f in small + large if not f.exists()], [])

    def test_a_failed_deletion_of_scratch_files_does_not_fail_the_result(self):
        self.started("APP-0001")
        find = self.tmp / "bin" / "find"
        find.write_text("#!/bin/sh\necho 'find: a: busy' >&2\necho b >&2\nexit 1\n")
        find.chmod(0o755)
        p = self.apply(self.write_result("APP-0001", "approved"))
        self.assertEqual(p.returncode, 0, p.stderr)
        scratch = self.run / "tasks" / "APP-0001" / "scratch"
        self.assertEqual(
            p.stderr,
            "ultrareview: warning: cannot delete the large files of the directory"
            f" {scratch}: find: a: busy\n",
        )
        self.assertEqual(self.states()["APP-0001"], "reviewed")

    def test_a_failed_worktree_removal_does_not_fail_the_result(self):
        self.started("APP-0001")
        # A read-only directory in the worktree holds a file, so neither
        # git nor the script can remove the worktree.
        stuck = self.run / "tasks" / "APP-0001" / "review-APP-0001" / "stuck"
        stuck.mkdir()
        (stuck / "f").write_text("x\n")
        os.chmod(stuck, stat.S_IRUSR | stat.S_IXUSR)
        output = self.write_result("APP-0001", "approved")
        p = self.apply(output)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("cannot remove the worktree", p.stderr)
        self.assertEqual(self.states()["APP-0001"], "reviewed")
        self.assertEqual(self.aven("APP-0001")["metadata"]["review"], "1")


class AskTest(Case):
    # The action of a command that runs while an ask of the batch is open.
    REST = (
        "Record the answer to each other question of the dialog. After the last"
        " one, run `ultrareview.py status`, and take its action."
    )

    def waiting(self, **fields):
        self.started("APP-0001")
        return self.result("APP-0001", "needs-user", questions=[QUESTION], **fields)

    def test_asks_prints_the_questions_of_one_call(self):
        self.started("APP-0001")
        long = {**QUESTION, "header": "A header that is far too long"}
        self.result("APP-0001", "needs-user", questions=[QUESTION, long], issues=[
            {**ISSUE, "title": f"issue {n}"} for n in range(3)
        ])
        body, _, action = self.cmd("asks").rpartition("\nACTION ")
        batch = json.loads(body)
        # asks prints every open ask, so the orchestrator can compare them.
        self.assertEqual(batch["ids"], ["A1", "A2", "A3", "A4", "A5"])
        self.assertIn("Compare the other asks", action)
        self.assertIn("--orchestrator", action)
        self.assertIn("(Recommended)", action)
        self.assertNotIn("verbatim", action)
        self.assertEqual([x["id"] for x in batch["asks"]], batch["ids"])
        for x in batch["asks"]:
            self.assertEqual(x["ref"], "APP-0001")
            self.assertEqual(x["title"], "title of APP-0001")
            self.assertTrue(2 <= len(x["options"]) <= 4)
        first, second, issue = batch["asks"][:3]
        self.assertEqual(first["kind"], "question")
        self.assertEqual(first["question"], QUESTION["question"])
        # The view leaves out the empty closes of an option.
        self.assertEqual(
            [{**o, "closes": []} for o in first["options"]], QUESTION["options"]
        )
        # The view keeps the header of the agents, and the orchestrator
        # writes a header that fits the dialog.
        self.assertEqual(second["header"], long["header"])
        self.assertEqual(issue["kind"], "issue")
        self.assertEqual(issue["issue"], "issue 0")
        self.assertEqual(issue["type"], "docs")
        self.assertEqual(
            [o["label"] for o in issue["options"]], ["Create and review", "Skip"]
        )

    def test_asks_short_prints_one_line_per_ask(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=[QUESTION], issues=[
            ISSUE, {**ISSUE, "title": "A second change", "split": True}
        ])
        self.result(
            "APP-0002",
            "close",
            close={"kind": "invalid", "evidence": "No fault."},
            proposal={"priority": "high", "reason": "r"},
        )
        lines, _, action = self.cmd("asks", "--short").rpartition("\nACTION ")
        self.assertEqual(
            lines.splitlines(),
            [
                'A1 question APP-0001 "title of APP-0001": "Should the client retry?"',
                'A2 issue APP-0001 "title of APP-0001": "Docs name a removed flag" type=docs',
                'A3 issue APP-0001 "title of APP-0001": "A second change" type=docs split',
                'A4 close APP-0002 "title of APP-0002": close as invalid',
                'A5 proposal APP-0002 "title of APP-0002": priority high',
            ],
        )
        self.assertIn("`ultrareview.py asks <id>...`", action)
        # The user is answering from here, as after the full form.
        self.assertEqual(self.state()["batch"], ["A1", "A2", "A3", "A4", "A5"])

    def test_the_action_names_the_short_form_for_many_asks(self):
        self.started("APP-0001", "APP-0002")
        self.result(
            "APP-0001",
            "needs-user",
            questions=[QUESTION],
            issues=[{**ISSUE, "title": f"issue {n}"} for n in range(10)],
        )
        self.result("APP-0002", "approved")
        # The last ask of the batch is open, so the line comes from status.
        many = self.cmd("status").rpartition("\nACTION ")[2]
        self.assertIn("ask: run `ultrareview.py asks --short`", many)
        self.assertIn("take the action that it prints", many)
        self.assertNotIn("AskUserQuestion", many)
        self.cmd("asks", "--short")
        # A task that can start makes the action name the asks after it.
        self.task("APP-0003")
        many = self.cmd("status").rpartition("\nACTION ")[2]
        self.assertIn("Then run `ultrareview.py asks --short` again", many)
        self.cmd("answer", "A11", "Skip")
        few = self.cmd("status").rpartition("\nACTION ")[2]
        self.assertIn("Then run `ultrareview.py asks` again", few)
        self.cmd("next")
        few = self.cmd("status").rpartition("\nACTION ")[2]
        self.assertIn("ask: run `ultrareview.py asks`, and pass its questions", few)

    def test_asks_prints_the_named_asks(self):
        self.started("APP-0001")
        self.result("APP-0001", "needs-user", questions=[QUESTION], issues=[
            {**ISSUE, "title": f"issue {n}"} for n in range(3)
        ])
        batch, action = self.objects(self.cmd("asks", "A3", "a1", "A3"))
        self.assertEqual(batch["ids"], ["A3", "A1"])
        self.assertEqual([x["id"] for x in batch["asks"]], ["A3", "A1"])
        self.assertIn("AskUserQuestion", action)
        # The batch still holds every open ask of the run.
        self.assertEqual(self.state()["batch"], ["A1", "A2", "A3", "A4"])
        self.cmd("answer", "A2", "Skip")
        self.assertIn("the ask A2 is settled", self.refused("asks", "A2"))

    def test_asks_prints_the_labels_that_answer_acts_on(self):
        self.started("APP-0001", "APP-0002")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "duplicate", "evidence": "Same fault.", "duplicate_of": "APP-0002"},
            proposal={"priority": "high", "reason": "It blocks a release."},
        )
        batch, _ = self.objects(self.cmd("asks"))
        close, proposal = batch["asks"]
        self.assertEqual(close["close"], "duplicate")
        self.assertEqual(close["duplicate_of"], "APP-0002")
        self.assertEqual(close["evidence"], "Same fault.")
        self.assertEqual([o["label"] for o in close["options"]], ["Close", "Keep open"])
        self.assertEqual(proposal["proposal"], "priority high")
        self.assertEqual(proposal["reason"], "It blocks a release.")
        self.assertEqual([o["label"] for o in proposal["options"]], ["Apply", "Keep"])

    def test_one_answer_settles_each_ask_of_its_question(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        other = {**QUESTION, "question": "Should the server retry?"}
        self.result("APP-0002", "needs-user", questions=[other])
        self.cmd("asks")
        asked = "APP-0001 and APP-0002 share the client. Should both retry?"
        out = self.cmd("answer", "A1", "A2", "Retry", "--asked", asked)
        self.assertIn("ANSWER A1 settled", out)
        self.assertIn("ANSWER A2 settled", out)
        self.assertIn("ultrareview.py next", out)
        self.assertEqual(self.asks(), [])
        for ref, question in (("APP-0001", QUESTION["question"]), ("APP-0002", other["question"])):
            (note,) = self.aven(ref)["notes"]
            self.assertIn(question, note)
            self.assertIn(f"The user saw the question: {asked}", note)
            self.assertTrue(note.endswith("The user answered: Retry"), note)
            self.assertEqual(self.states()[ref], "pending")
            (answer,) = self.state()["tasks"][ref]["answers"]
            self.assertIn(asked, answer["question"])

    def test_one_answer_takes_asks_of_one_kind(self):
        self.started("APP-0001")
        self.result("APP-0001", "needs-user", questions=[QUESTION], issues=[ISSUE])
        self.assertIn(
            "one answer takes asks of one kind", self.refused("answer", "A1", "A2", "Skip")
        )
        self.assertIn("names the ask A1 twice", self.refused("answer", "A1", "a1", "Retry"))
        self.assertEqual(len(self.asks()), 2)

    def test_one_task_files_an_issue_that_two_reviews_reported(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.result("APP-0002", "approved", issues=[{**ISSUE, "title": "The docs name a removed flag"}])
        out = self.cmd("answer", "A1", "A2", "Create and review")
        self.assertEqual([x["id"] for x in self.asks("accepted")], ["A1", "A2"])
        self.assertIn("`ultrareview.py file A1 A2`", out)
        self.assertIn("`ultrareview.py file <id>... --merge`", out)
        self.task("APP-0003")
        self.cmd("add", "APP-0003", "--issue", "A1", "A2")
        self.assertEqual(self.asks("open", "accepted"), [])
        self.assertEqual(
            [x["created"] for x in self.state()["asks"]], ["APP-0003", "APP-0003"]
        )

    def test_two_duplicates_of_each_other_are_not_both_closed(self):
        self.started("APP-0001", "APP-0002")
        for ref, other in (("APP-0001", "APP-0002"), ("APP-0002", "APP-0001")):
            self.result(
                ref,
                "close",
                close={"kind": "duplicate", "evidence": "Same.", "duplicate_of": other},
            )
        self.assertIn("is not an open task", self.refused("answer", "A1", "A2", "Close"))
        self.assertEqual(self.aven("APP-0001")["status"], "todo")
        self.assertEqual(self.aven("APP-0002")["status"], "todo")
        self.assertEqual(len(self.asks()), 2)

    def test_the_orchestrator_answers_a_question_in_its_own_name(self):
        self.waiting()
        self.cmd("asks")
        out = self.cmd(
            "answer", "A1", "Retry", "--orchestrator", "The user chose retries for APP-0002."
        )
        self.assertIn("ANSWER A1 settled by the orchestrator", out)
        self.assertIn("list each ask that you settled", out)
        self.assertIn("ultrareview.py next", out)
        (note,) = self.aven("APP-0001")["notes"]
        self.assertTrue(note.startswith("Orchestrator answer:"), note)
        self.assertNotIn("Review decision:", note)
        self.assertNotIn("The user answered", note)
        self.assertIn("The reason: The user chose retries for APP-0002.", note)
        self.assertIn('answered by the orchestrator APP-0001: "Should the client retry?"', self.cmd("status"))
        (o,) = self.launch()
        self.assertEqual(o["task"]["resume"]["answers"], [])
        self.assertEqual(
            o["task"]["resume"]["orchestrated"],
            [
                {
                    "question": "Should the client retry?",
                    "answer": "Retry",
                    "reason": "The user chose retries for APP-0002.",
                }
            ],
        )

    def test_the_orchestrator_leaves_the_other_kinds_to_the_user(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "invalid", "evidence": "No fault."},
            issues=[ISSUE],
        )
        for ask_id, text in (("A1", "Close"), ("A2", "Skip")):
            self.assertIn(
                "answers only questions of the agents",
                self.refused("answer", ask_id, text, "--orchestrator", "known"),
            )
        self.assertEqual(len(self.asks()), 2)
        self.assertEqual(self.aven("APP-0001")["notes"], [])

    def test_the_user_overturns_an_answer_of_the_orchestrator(self):
        self.waiting()
        self.cmd("answer", "A1", "Retry", "--orchestrator", "The session settled it.")
        self.launch()
        self.result("APP-0001", "approved")
        self.assertEqual(self.states()["APP-0001"], "reviewed")
        out = self.cmd("answer", "A1", "Fail")
        self.assertIn("ANSWER A1 settled again by the user", out)
        note = self.aven("APP-0001")["notes"][-1]
        self.assertTrue(note.startswith("Review decision:"), note)
        self.assertIn("had answered: Retry", note)
        self.assertIn("The user overturned that answer, and answered: Fail", note)
        self.assertEqual(self.states()["APP-0001"], "pending")
        self.assertNotIn("answered by the orchestrator", self.cmd("status"))
        (o,) = self.launch()
        (answer,) = o["task"]["resume"]["answers"]
        self.assertTrue(answer["answer"].startswith("Fail"), answer)
        self.assertEqual(o["task"]["resume"]["orchestrated"], [])
        # The user's answer settles the ask for good.
        self.assertIn("is settled", self.refused("answer", "A1", "Retry"))

    def test_an_overturn_before_the_launch_drops_the_answer_of_the_orchestrator(self):
        self.waiting()
        self.cmd("answer", "A1", "Retry", "--orchestrator", "The session settled it.")
        self.cmd("answer", "A1", "Fail")
        (o,) = self.launch()
        self.assertEqual(o["task"]["resume"]["orchestrated"], [])
        (answer,) = o["task"]["resume"]["answers"]
        self.assertTrue(answer["answer"].startswith("Fail"), answer)

    def test_answer_drops_the_recommended_mark(self):
        self.waiting()
        self.cmd("asks")
        self.cmd("answer", "A1", "retry (Recommended)")
        (note,) = self.aven("APP-0001")["notes"]
        self.assertTrue(note.endswith("The user answered: Retry"), note)
        self.assertEqual(self.state()["tasks"]["APP-0001"]["answers"][0]["answer"], "Retry")

    def test_a_recommended_label_acts_as_its_label(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.cmd("answer", "A1", "Create and review (Recommended)")
        self.assertEqual(self.asks("accepted")[0]["id"], "A1")

    def test_a_close_answered_in_other_words_reaches_the_orchestrator(self):
        self.started("APP-0001")
        self.result(
            "APP-0001", "close", close={"kind": "invalid", "evidence": "No fault."}
        )
        out = self.cmd("answer", "A1", "Close it as fixed instead")
        self.assertIn("answered in their own words", out)
        self.assertEqual(self.states()["APP-0001"], "pending")

    def test_the_last_answer_returns_the_task_to_pending(self):
        self.started("APP-0001")
        other = {**QUESTION, "question": "Which timeout?"}
        self.result("APP-0001", "needs-user", questions=[QUESTION, other])
        self.cmd("asks")
        out = self.cmd("answer", "A1", "retry")
        self.assertIn(self.REST, out)
        self.assertEqual(self.states()["APP-0001"], "waiting")
        out = self.cmd("answer", "A2", "thirty seconds")
        self.assertIn("ultrareview.py next", out)
        self.assertEqual(self.states()["APP-0001"], "pending")
        notes = self.aven("APP-0001")["notes"]
        self.assertTrue(all(n.startswith("Review decision:") for n in notes))
        self.assertIn("thirty seconds", notes[1])
        (o,) = self.launch()
        self.assertEqual(
            o["task"]["resume"],
            {
                "round": 2,
                "answers": [
                    # The answer names the option as the agents wrote it.
                    {"question": "Should the client retry?", "answer": "Retry"},
                    {"question": "Which timeout?", "answer": "thirty seconds"},
                ],
                "orchestrated": [],
                "fixes": [],
                "asked": ["Should the client retry?", "Which timeout?"],
                "reported": [],
                "light": False,
            },
        )

    def asked(self, inflight=()):
        """A run that has printed 5 open asks.

        A1 is the question of APP-0001, and A2 to A5 are its issues. The
        tasks of inflight remain inflight.
        """
        self.started("APP-0001", *inflight)
        self.result(
            "APP-0001",
            "needs-user",
            questions=[QUESTION],
            issues=[{**ISSUE, "title": f"issue {n}"} for n in range(4)],
        )
        batch, _ = self.objects(self.cmd("asks"))
        self.assertEqual(batch["ids"], ["A1", "A2", "A3", "A4", "A5"])

    def answers(self, *pairs):
        """Answer the asks in order, and return the action of the last answer."""
        for ask_id, text in pairs:
            out = self.cmd("answer", ask_id, text)
        return out.rpartition("\nACTION ")[2]

    def test_the_action_after_a_batch_starts_the_tasks_and_asks_again(self):
        self.asked()
        action = self.answers(("A1", "Retry"))
        self.assertEqual(action.strip(), self.REST)
        # The dialog held 4 questions, so A5 waits for the next one.
        action = self.answers(("A2", "Skip"), ("A3", "Skip"), ("A4", "Skip"))
        self.assertEqual(action.strip(), self.REST)
        action = self.cmd("status").rpartition("\nACTION ")[2]
        self.assertIn("ultrareview.py next", action)
        self.assertIn("ultrareview.py asks` again in the same turn", action)
        (o,), action = self.launches(self.cmd("next"))
        self.assertEqual(o["task"]["ref"], "APP-0001")
        self.assertIn("ultrareview.py asks` again in the same turn", action)
        self.assertNotIn("end the turn", action)
        batch, _ = self.objects(self.cmd("asks"))
        self.assertEqual(batch["ids"], ["A5"])
        action = self.answers(("A5", "Skip"))
        self.assertIn("End the turn. 1 agent runs", action)
        self.assertNotIn("ultrareview.py asks", action)

    def test_the_action_after_a_batch_asks_again_while_agents_run(self):
        self.asked(inflight=["APP-0002"])
        action = self.answers(*((f"A{n}", "Skip") for n in (2, 3, 4)))
        self.assertEqual(action.strip(), self.REST)
        action = self.answers(("A1", "Retry"))
        self.assertEqual(action.strip(), self.REST)
        self.assertIn("ultrareview.py next", self.cmd("status"))
        self.cmd("next")
        # No task can start now, and two agents run.
        self.assertIn("ACTION ask:", self.cmd("status"))

    def test_a_full_limit_does_not_stop_the_questions(self):
        self.asked(inflight=["APP-0002"])
        self.cmd("config", "--limit", "1")
        self.answers(("A1", "Retry"), ("A2", "Skip"), ("A3", "Skip"), ("A4", "Skip"))
        action = self.cmd("status").rpartition("\nACTION ")[2]
        self.assertTrue(action.startswith("ask:"), action)

    def test_the_action_of_a_filed_issue_leads_back_to_the_asks(self):
        self.asked(inflight=["APP-0003"])
        # A6 arrives during the dialog, so the batch does not hold it.
        self.result("APP-0003", "approved", issues=[{**ISSUE, "title": "another"}])
        self.answers(
            ("A1", "Retry"),
            ("A2", "Skip"),
            ("A3", "Skip"),
            ("A4", "Create and review"),
            ("A5", "Skip"),
        )
        self.task("APP-0002")
        out = self.cmd("add", "APP-0002", "--issue", "A4")
        self.assertIn("ultrareview.py next", out)
        self.assertIn("ultrareview.py asks` again in the same turn", out)

    def test_a_filed_issue_in_mid_batch_leads_to_the_rest_of_the_batch(self):
        self.asked()
        self.answers(("A2", "Create and review"))
        self.task("APP-0002")
        out = self.cmd("add", "APP-0002", "--issue", "A2")
        self.assertIn(f"ACTION {self.REST}\n", out)

    def test_a_deferred_ask_in_mid_batch_leads_to_the_rest_of_the_batch(self):
        self.asked(inflight=["APP-0003"])
        # A6 arrives during the dialog, so the batch does not hold it.
        self.result("APP-0003", "approved", issues=[{**ISSUE, "title": "another"}])
        out = self.cmd("defer", "A2")
        self.assertIn(f"ACTION {self.REST}\n", out)
        self.answers(("A1", "Retry"), ("A3", "Skip"), ("A4", "Skip"))
        # The defer of the last open ask of the batch ends the batch.
        out = self.cmd("defer", "A5")
        self.assertIn("ultrareview.py next", out)
        self.assertIn("ultrareview.py asks` again in the same turn", out)

    def test_a_set_task_in_mid_batch_leads_to_the_rest_of_the_batch(self):
        self.asked(inflight=["APP-0002"])
        out = self.cmd("set", "APP-0002", "noted", "--note", "dropped")
        self.assertIn(f"ACTION {self.REST}\n", out)

    def test_an_added_task_in_mid_batch_leads_to_the_rest_of_the_batch(self):
        self.asked()
        self.task("APP-0002")
        out = self.cmd("add", "APP-0002")
        self.assertIn(f"ACTION {self.REST}\n", out)

    def test_a_question_left_unanswered_has_a_next_step(self):
        self.asked()
        action = self.answers(("A1", "Retry"), ("A2", "Skip"), ("A3", "Skip"))
        self.assertEqual(action.strip(), self.REST)
        action = self.cmd("status").rpartition("\nACTION ")[2]
        self.assertIn("ultrareview.py next", action)
        self.assertIn("ultrareview.py asks` again in the same turn", action)

    def test_a_new_ask_in_mid_questions_does_not_stop_them(self):
        self.asked(inflight=["APP-0002", "APP-0003"])
        out = self.result(
            "APP-0002", "approved", issues=[{**ISSUE, "title": "another"}]
        )
        self.assertIn("ACTION ask:", out)

    def test_a_relaunch_while_the_user_answers_asks_again(self):
        self.asked(inflight=["APP-0002"])
        out = self.cmd("relaunch", "APP-0002")
        self.assertIn("ultrareview.py asks` again in the same turn", out)

    def test_an_ask_after_the_last_answer_waits_for_the_agents(self):
        self.started("APP-0001", "APP-0002", "APP-0003")
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.cmd("asks")
        self.answers(("A1", "Skip"))
        out = self.result(
            "APP-0002", "approved", issues=[{**ISSUE, "title": "another"}]
        )
        self.assertIn("ACTION End the turn. 1 agent runs", out)

    def test_an_ask_after_a_dismissed_dialog_waits_for_the_agents(self):
        self.asked(inflight=["APP-0002", "APP-0003"])
        self.cmd("defer")
        out = self.result(
            "APP-0002", "approved", issues=[{**ISSUE, "title": "another"}]
        )
        self.assertIn("ACTION End the turn. 1 agent runs", out)

    def test_a_run_that_has_not_asked_does_not_ask_again(self):
        self.task("APP-0001")
        self.task("APP-0002")
        self.init("--limit", "1")
        _, action = self.launches(self.cmd("next"))
        self.assertIn("Then end the turn.", action)
        self.assertNotIn("ultrareview.py asks", action)
        _, action = self.launches(self.cmd("relaunch", "APP-0001"))
        self.assertNotIn("ultrareview.py asks", action)
        out = self.result("APP-0001", "approved", issues=[ISSUE])
        self.assertIn("ultrareview.py next", out)
        self.assertNotIn("ultrareview.py asks", out)

    def test_a_relaunch_after_an_error_passes_the_answers_again(self):
        self.waiting()
        self.cmd("answer", "A1", "Retry")
        self.launch()
        self.result("APP-0001", "error")
        (o,) = self.launch()
        self.assertEqual(len(o["task"]["resume"]["answers"]), 1)
        (o,), _ = self.launches(self.cmd("relaunch", "APP-0001"))
        self.assertEqual(len(o["task"]["resume"]["answers"]), 1)
        self.result("APP-0001", "approved", rounds=3)
        self.assertEqual(self.state()["tasks"]["APP-0001"]["answers"], [])

    def test_an_answer_during_a_launch_gets_a_launch_of_its_own(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[{**ISSUE, "split": True}])
        self.cmd("add", "APP-0001")
        self.launch()
        self.cmd("answer", "A1", "Create and review")
        self.task("APP-0002")
        self.cmd("add", "APP-0002", "--issue", "A1")
        out = self.result("APP-0001", "approved")
        self.assertIn("pending, for the new answers", out)
        self.assertNotIn("review", self.aven("APP-0001")["metadata"])

    def test_close_closes_the_task_and_settles_its_asks(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "fixed", "evidence": "Commit abc fixed it.", "duplicate_of": ""},
            proposal={"status": "", "priority": "high", "project": "", "reason": "r"},
            issues=[ISSUE],
        )
        self.assertEqual(self.states()["APP-0001"], "waiting")
        out = self.cmd("answer", "A1", "Close")
        task = self.aven("APP-0001")
        self.assertEqual(task["status"], "done")
        # The proposal decides only a field of the closed task, so the
        # close ends it without a note.
        self.assertNotIn("ENDED", out)
        (note,) = task["notes"]
        self.assertIn("Commit abc fixed it.", note)
        self.assertEqual(self.states()["APP-0001"], "closed")
        # The issue ask outlives the task, and the proposal ask does not.
        self.assertEqual([a["kind"] for a in self.asks()], ["issue"])

    def test_a_duplicate_close_needs_an_open_surviving_task(self):
        self.task("APP-0002", status="canceled")
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "duplicate", "evidence": "e", "duplicate_of": "APP-0002"},
        )
        self.assertIn("is not an open task", self.refused("answer", "A1", "Close"))
        self.assertEqual(self.aven("APP-0001")["status"], "todo")
        self.change("APP-0002", status="todo")
        self.cmd("answer", "A1", "Close")
        self.assertEqual(self.aven("APP-0001")["status"], "canceled")
        self.assertEqual(self.aven("APP-0001")["related"], ["APP-0002"])

    def answered_duplicate(self, answer, kind="duplicate"):
        """The note of APP-0001 after an answer to a Close ask that names APP-0002."""
        self.started("APP-0001", "APP-0002")
        close = {"kind": kind, "evidence": "Same fault.", "duplicate_of": "APP-0002"}
        self.result("APP-0001", "close", close=close)
        self.cmd("answer", "A1", answer)
        (note,) = self.aven("APP-0001")["notes"]
        return note

    def test_the_note_of_a_duplicate_close_names_the_surviving_task(self):
        self.assertEqual(
            self.answered_duplicate("Close"),
            "Review decision: the user closed this task as duplicate of APP-0002."
            " Same fault.",
        )

    def test_a_refused_duplicate_close_names_the_surviving_task(self):
        proposed = "review proposed to close this task as duplicate of APP-0002. Same fault."
        self.assertEqual(
            self.answered_duplicate("Keep open"),
            f"Review decision: the {proposed} The user answered: Keep open",
        )
        (o,) = [x for x in self.launch() if x["task"]["ref"] == "APP-0001"]
        (answer,) = o["task"]["resume"]["answers"]
        self.assertEqual(answer["question"], f"The {proposed}")

    def test_the_note_of_another_close_names_no_surviving_task(self):
        self.assertEqual(
            self.answered_duplicate("Close", kind="fixed"),
            "Review decision: the user closed this task as fixed. Same fault.",
        )

    def test_only_a_duplicate_names_a_surviving_task_in_a_view(self):
        script = load_script()
        st = {"tasks": {"APP-0001": {"title": "t"}}}
        ask = {"id": "A1", "ref": "APP-0001"}
        for kind, survivor in (("duplicate", "APP-0002"), ("fixed", "")):
            with self.subTest(kind=kind):
                close = {"kind": kind, "evidence": "e", "duplicate_of": "APP-0002"}
                view = script.ask_view(st, {**ask, "kind": "close", "data": close})
                self.assertEqual(view["close"], kind)
                self.assertEqual(view.get("duplicate_of", ""), survivor)
                closes = [{"ref": "APP-0003", "kind": kind, "duplicate_of": "APP-0002"}]
                option = {"label": "Close", "description": "d", "closes": closes}
                question = {**QUESTION, "options": [option, QUESTION["options"][1]]}
                view = script.ask_view(st, {**ask, "kind": "question", "data": question})
                (shown,) = view["options"][0]["closes"]
                self.assertEqual(shown, {**closes[0], "duplicate_of": survivor})

    def overlap(self, *others, question=OVERLAP):
        """A run whose review of APP-0001 asks about APP-0002."""
        self.started("APP-0001", *others)
        self.result("APP-0001", "needs-user", questions=[question])

    def test_an_option_closes_the_task_that_it_names(self):
        # A run does not take an active task, so the option closes a task
        # outside the run.
        self.task("APP-0002", status="active")
        self.overlap()
        self.assertNotIn("APP-0002", self.states())
        batch, _ = self.objects(self.cmd("asks"))
        close, keep = batch["asks"][0]["options"]
        self.assertEqual(close["closes"], OVERLAP["options"][0]["closes"])
        self.assertNotIn("closes", keep)
        out = self.cmd("answer", "A1", "close app-0002 (Recommended)")
        self.assertIn("CLOSE APP-0002 canceled\n", out)
        self.assertIn("ANSWER A1 settled\n", out)
        self.assertNotIn("not the label", out)
        closed = self.aven("APP-0002")
        self.assertEqual(closed["status"], "canceled")
        self.assertEqual(closed["related"], ["APP-0001"])
        self.assertEqual(
            closed["notes"][-1],
            "Review decision: the user closed this task as duplicate of APP-0001."
            f" The review of APP-0001 asked: {OVERLAP['question']} The user answered:"
            " Close APP-0002: APP-0001 covers every part of it.",
        )
        self.assertEqual(self.states()["APP-0001"], "pending")
        self.assertEqual(self.aven("APP-0001")["status"], "todo")
        (o,) = self.launch()
        (answer,) = o["task"]["resume"]["answers"]
        self.assertEqual(answer["answer"], "Close APP-0002")

    def marked_overlap(self):
        """An overlap whose agent marked the closing option as recommended."""
        close, keep = OVERLAP["options"]
        close = {**close, "label": "Close APP-0002 (Recommended)"}
        self.task("APP-0002", status="active")
        self.overlap(question={**OVERLAP, "options": [close, keep]})

    def test_a_marked_label_of_an_agent_closes_its_task(self):
        self.marked_overlap()
        batch, _ = self.objects(self.cmd("asks"))
        self.assertEqual(batch["asks"][0]["options"][0]["label"], "Close APP-0002")
        reason = ("--orchestrator", "The session read both tasks.")
        self.assertIn(
            "only the user closes a task",
            self.refused("answer", "A1", "Close APP-0002 (Recommended)", *reason),
        )
        self.cmd("answer", "A1", "Close APP-0002 (Recommended)")
        self.assertEqual(self.aven("APP-0002")["status"], "canceled")

    def test_the_label_without_the_mark_of_an_agent_closes_its_task(self):
        self.marked_overlap()
        self.cmd("answer", "A1", "Close APP-0002")
        self.assertEqual(self.aven("APP-0002")["status"], "canceled")

    def test_a_duplicate_without_a_survivor_is_one_of_the_task_under_review(self):
        self.task("APP-0002", status="active")
        close, keep = OVERLAP["options"]
        close = {**close, "closes": [{**close["closes"][0], "duplicate_of": ""}]}
        self.overlap(question={**OVERLAP, "options": [close, keep]})
        self.cmd("answer", "A1", "Close APP-0002")
        closed = self.aven("APP-0002")
        self.assertEqual(closed["status"], "canceled")
        self.assertEqual(closed["related"], ["APP-0001"])
        self.assertIn("closed this task as duplicate of APP-0001.", closed["notes"][-1])

    def test_the_note_of_a_close_records_the_question_that_the_user_saw(self):
        self.task("APP-0002", status="active")
        self.overlap()
        asked = "Which task keeps the part?"
        self.cmd("answer", "A1", "Close APP-0002", "--asked", asked)
        self.assertIn(f"The user saw the question: {asked}", self.aven("APP-0002")["notes"][-1])

    def test_another_option_closes_no_task(self):
        self.task("APP-0002", status="active")
        self.overlap()
        out = self.cmd("answer", "A1", "Keep both")
        self.assertNotIn("CLOSE", out)
        self.assertNotIn("not the label", out)
        self.assertEqual(self.aven("APP-0002")["status"], "active")
        self.assertEqual(self.aven("APP-0002")["notes"], [])

    def test_an_answer_in_other_words_leaves_the_close_to_the_orchestrator(self):
        self.task("APP-0002", status="active")
        self.overlap()
        out = self.cmd("answer", "A1", "Close APP-0002, but keep its label")
        self.assertIn("An option of the question closes APP-0002", out)
        self.assertIn("questions.md says", out)
        self.assertEqual(self.aven("APP-0002")["status"], "active")

    def test_a_task_that_the_answer_closed_is_not_left_to_the_orchestrator(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=[OVERLAP])
        # The answer is not the label of an option of the second question,
        # whose own option closes the same task.
        close, keep = OVERLAP["options"]
        other = {**OVERLAP, "options": [{**close, "label": "Drop this"}, keep]}
        self.result("APP-0002", "needs-user", questions=[other])
        out = self.cmd("answer", "A1", "A2", "Close APP-0002")
        self.assertIn("CLOSE APP-0002", out)
        self.assertNotIn("not the label", out)

    def test_an_option_ends_the_review_of_the_task_that_it_closes(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=[OVERLAP])
        # The review of the second task asks the same question, so one
        # answer covers the asks of both.
        self.result("APP-0002", "needs-user", questions=[OVERLAP, QUESTION])
        out = self.cmd("answer", "A1", "A2", "Close APP-0002")
        self.assertEqual(out.count("CLOSE APP-0002"), 1)
        self.assertIn("ANSWER A2 settled\n", out)
        self.assertEqual(self.states(), {"APP-0001": "pending", "APP-0002": "closed"})
        self.assertEqual(self.asks(), [])
        # The answer covers A2, so the close ends only A3 without an answer.
        self.assertEqual(re.findall(r"^ENDED (\S+)", out, re.M), ["A3"])
        self.assertIn("The close ended A3 without an answer.", out)
        self.assertEqual(self.aven("APP-0002")["notes"].count(UNANSWERED), 1)

    def test_an_option_closes_an_inflight_task(self):
        self.overlap("APP-0002")
        output = self.write_result("APP-0002", "approved")
        wt = self.run / "tasks" / "APP-0002" / "review-APP-0002"
        self.assertTrue(wt.exists())
        out = self.cmd("answer", "A1", "Close APP-0002")
        self.assertFalse(wt.exists())
        self.assertIn("do not run `ultrareview.py step` for it", out)
        self.assertEqual(self.states()["APP-0002"], "closed")
        self.assertIn("ended its review", self.not_applied(output))
        self.assertEqual(self.aven("APP-0002")["metadata"], {})

    def test_an_option_closes_the_task_under_review(self):
        option = {
            "label": "Drop it",
            "description": "Nobody uses it.",
            "closes": [{"ref": "APP-0001", "kind": "invalid", "duplicate_of": ""}],
        }
        self.overlap(question={**QUESTION, "options": [option, QUESTION["options"][0]]})
        out = self.cmd("answer", "A1", "Drop it")
        self.assertEqual(self.aven("APP-0001")["status"], "canceled")
        self.assertEqual(self.states()["APP-0001"], "closed")
        self.assertNotIn("ENDED", out)
        self.assertNotIn("without an answer", out)

    def two_questions(self):
        """A run with two questions of APP-0001, and an option of A1 closes it."""
        option = {
            "label": "Drop it",
            "description": "Nobody uses it.",
            "closes": [{"ref": "APP-0001", "kind": "invalid", "duplicate_of": ""}],
        }
        first = {
            **QUESTION,
            "question": "Does anyone use it?",
            "options": [option, QUESTION["options"][0]],
        }
        self.started("APP-0001")
        self.result("APP-0001", "needs-user", questions=[first, QUESTION])

    def test_a_close_reports_the_other_questions_of_the_task(self):
        self.two_questions()
        out = self.cmd("answer", "A1", "Drop it")
        self.assertIn(f"ENDED A2 APP-0001 {json.dumps(QUESTION['question'])}\n", out)
        self.assertIn("The close ended A2 without an answer. Tell the user", out)
        self.assertIn("Then: The run has ended.", out)
        self.assertEqual(self.aven("APP-0001")["status"], "canceled")
        self.assertIn(UNANSWERED, self.aven("APP-0001")["notes"])
        self.assertEqual(self.asks(), [])

    def test_a_question_answered_before_the_close_does_not_end(self):
        self.two_questions()
        self.cmd("answer", "A2", "Retry")
        out = self.cmd("answer", "A1", "Drop it")
        self.assertNotIn("ENDED", out)
        self.assertNotIn("without an answer", out)
        self.assertNotIn(UNANSWERED, self.aven("APP-0001")["notes"])

    def test_a_failed_close_does_not_end_the_other_questions(self):
        self.two_questions()
        self.fail_file.write_text("edit")
        self.assertIn("aven edit", self.refused("answer", "A1", "Drop it"))
        self.assertEqual([a["id"] for a in self.asks()], ["A1", "A2"])
        self.assertIn("ENDED A2", self.cmd("answer", "A1", "Drop it"))
        self.assertEqual(self.aven("APP-0001")["notes"].count(UNANSWERED), 1)

    def test_a_failed_close_leaves_one_note_of_the_decision(self):
        self.two_questions()
        self.fail_file.write_text("edit")
        self.refused("answer", "A1", "Drop it")
        self.cmd("answer", "A1", "Drop it")
        notes = "\n".join(self.aven("APP-0001")["notes"])
        self.assertEqual(notes.count("the user closed this task as invalid."), 1)

    def test_a_failed_close_writes_the_decision_into_each_task_of_the_option(self):
        refs = ("APP-0002", "APP-0003")
        for ref in refs:
            self.task(ref, status="active")
        close, keep = OVERLAP["options"]
        closes = [{"ref": ref, "kind": "invalid", "duplicate_of": ""} for ref in refs]
        self.overlap(question={**OVERLAP, "options": [{**close, "closes": closes}, keep]})
        self.fail_file.write_text("edit")
        self.refused("answer", "A1", "Close APP-0002")
        self.cmd("answer", "A1", "Close APP-0002")
        for ref in refs:
            with self.subTest(ref):
                self.assertEqual(self.aven(ref)["status"], "canceled")
                self.assertEqual(len(self.aven(ref)["notes"]), 1)

    def test_a_failed_close_of_a_close_ask_leaves_one_note_of_the_decision(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "invalid", "evidence": "No fault.", "duplicate_of": ""},
        )
        self.fail_file.write_text("edit")
        self.assertIn("aven edit", self.refused("answer", "A1", "Close"))
        self.cmd("answer", "A1", "Close")
        self.assertEqual(self.aven("APP-0001")["status"], "canceled")
        notes = "\n".join(self.aven("APP-0001")["notes"])
        self.assertEqual(notes.count("the user closed this task as invalid."), 1)

    def test_a_failed_close_leaves_one_note_of_an_unanswered_question(self):
        for command in ("next", "defer"):
            with self.subTest(command):
                self.clean()
                self.setUp()
                self.two_questions()
                self.fail_file.write_text("edit")
                self.refused("answer", "A1", "Drop it")
                if command == "next":
                    self.change("APP-0001", status="canceled")
                self.cmd(command)
                self.assertEqual(self.asks(), [])
                self.assertEqual(self.aven("APP-0001")["notes"].count(UNANSWERED), 1)

    def test_an_option_keeps_the_surviving_task_open(self):
        self.task("APP-0002", status="active")
        self.overlap()
        self.change("APP-0001", status="done")
        self.assertIn("is not an open task", self.refused("answer", "A1", "Close APP-0002"))
        self.assertEqual(self.aven("APP-0002")["status"], "active")
        self.assertEqual(len(self.asks()), 1)

    def test_an_option_does_not_close_a_duplicate_with_its_survivor(self):
        self.task("APP-0002", status="active")
        close, keep = OVERLAP["options"]
        invalid = {"ref": "APP-0001", "kind": "invalid", "duplicate_of": ""}
        both = {**close, "label": "Close both", "closes": [*close["closes"], invalid]}
        self.overlap(question={**OVERLAP, "options": [both, keep]})
        self.assertIn("Closing both loses", self.refused("answer", "A1", "Close both"))
        self.assertEqual(self.aven("APP-0002")["status"], "active")
        self.assertEqual(self.aven("APP-0001")["status"], "todo")

    def test_an_option_skips_a_task_that_aven_does_not_know(self):
        close, keep = OVERLAP["options"]
        unknown = {"ref": "APP-0099", "kind": "invalid", "duplicate_of": ""}
        self.overlap(question={**OVERLAP, "options": [{**close, "closes": [unknown]}, keep]})
        out = self.cmd("answer", "A1", "Close APP-0002")
        self.assertIn("ANSWER A1 settled\n", out)
        self.assertNotIn("CLOSE", out)

    def test_an_option_skips_a_task_that_is_not_open(self):
        self.task("APP-0002", status="done")
        self.overlap()
        self.assertNotIn("CLOSE", self.cmd("answer", "A1", "Close APP-0002"))
        self.assertEqual(self.aven("APP-0002")["status"], "done")
        self.assertEqual(self.aven("APP-0002")["notes"], [])

    def test_a_failed_close_keeps_the_ask_open(self):
        self.task("APP-0002", status="active")
        self.overlap()
        self.fail_file.write_text("edit")
        self.assertIn("aven edit", self.refused("answer", "A1", "Close APP-0002"))
        self.assertEqual(len(self.asks()), 1)
        self.cmd("answer", "A1", "Close APP-0002")
        self.assertEqual(self.aven("APP-0002")["status"], "canceled")

    def test_only_the_user_picks_an_option_that_closes_a_task(self):
        self.task("APP-0002", status="active")
        self.overlap()
        reason = ("--orchestrator", "The session read both tasks.")
        self.assertIn(
            "only the user closes a task",
            self.refused("answer", "A1", "Close APP-0002", *reason),
        )
        self.cmd("answer", "A1", "Keep both", *reason)
        # The user can overturn the answer with the option that closes.
        self.assertIn("CLOSE APP-0002", self.cmd("answer", "A1", "Close APP-0002"))
        self.assertEqual(self.aven("APP-0002")["status"], "canceled")

    def test_keep_open_relaunches_the_task_with_the_decision(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "invalid", "evidence": "No fault.", "duplicate_of": ""},
        )
        out = self.cmd("answer", "A1", "Keep open")
        self.assertNotIn("own words", out)
        self.assertEqual(self.aven("APP-0001")["status"], "todo")
        self.assertIn("Review decision:", self.aven("APP-0001")["notes"][0])
        (o,) = self.launch()
        (answer,) = o["task"]["resume"]["answers"]
        self.assertIn("close this task as invalid", answer["question"])
        self.assertEqual(answer["answer"], "Keep open")

    def test_apply_sets_the_proposed_fields(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "approved",
            proposal={"status": "backlog", "priority": "low", "project": "", "reason": "r"},
        )
        self.cmd("answer", "A1", "apply")
        task = self.aven("APP-0001")
        self.assertEqual((task["status"], task["priority"]), ("backlog", "low"))
        self.assertEqual(self.states()["APP-0001"], "reviewed")
        self.assertIn("ended:", self.cmd("status"))

    def test_a_failed_apply_leaves_one_note_of_the_decision(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "approved",
            proposal={"status": "", "priority": "low", "project": "", "reason": "r"},
        )
        self.fail_file.write_text("edit")
        self.assertIn("aven edit", self.refused("answer", "A1", "Apply"))
        self.cmd("answer", "A1", "Apply")
        self.assertEqual(self.aven("APP-0001")["priority"], "low")
        notes = "\n".join(self.aven("APP-0001")["notes"])
        self.assertEqual(notes.count("Review decision: the user set"), 1)

    def test_keep_leaves_the_fields_and_records_the_decision(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "approved",
            proposal={"status": "", "priority": "low", "project": "", "reason": "r"},
        )
        out = self.cmd("answer", "A1", "ask me next week")
        self.assertIn("Act on that answer yourself", out)
        self.assertEqual(self.aven("APP-0001")["priority"], "none")
        self.assertIn("ask me next week", self.aven("APP-0001")["notes"][-1])

    def test_a_project_move_ends_the_review_of_the_task(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "needs-user",
            questions=[QUESTION],
            proposal={"status": "", "priority": "", "project": "other", "reason": "r"},
        )
        out = self.cmd("answer", "A2", "Apply")
        self.assertIn("moved to the project other", out)
        self.assertEqual(self.aven("OTH-0001")["project"], "other")
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.assertEqual(self.asks(), [])
        self.assertIn(f"ENDED A1 APP-0001 {json.dumps(QUESTION['question'])}\n", out)
        self.assertIn("The move ended A1 without an answer. Tell the user", out)
        self.assertEqual(self.aven("OTH-0001")["notes"].count(UNANSWERED), 1)

    MOVE = {"status": "", "priority": "", "project": "other", "reason": "r"}
    INVALID = {"kind": "invalid", "evidence": "No fault.", "duplicate_of": ""}
    # The note of the Close ask of INVALID when it ends without an answer.
    UNDECIDED = (
        "Review decision: the review proposed to close this task as invalid, and the"
        " user has not decided. No fault."
    )
    # The question of that ask, as the output gives it.
    ASKED = json.dumps("Close this task as invalid? No fault.")

    def test_a_project_move_reports_the_close_ask_of_the_task(self):
        self.started("APP-0001")
        self.result("APP-0001", "close", close=self.INVALID, proposal=self.MOVE)
        out = self.cmd("answer", "A2", "Apply")
        self.assertIn(f"ENDED A1 APP-0001 {self.ASKED}\n", out)
        self.assertIn("The move ended A1 without an answer.", out)
        # The user can have picked Close in the same dialog.
        self.assertIn("with `aven note`, and do what the answer asks.", out)
        self.assertIn(self.UNDECIDED, self.aven("OTH-0001")["notes"])
        self.assertEqual(self.asks(), [])

    def test_a_project_move_ends_the_launch_of_an_inflight_task(self):
        self.started("APP-0001")
        # The proposal of a failed launch remains open during the relaunch.
        self.result("APP-0001", "error", proposal=self.MOVE)
        self.launch()
        self.assertEqual(self.states()["APP-0001"], "inflight")
        output = self.write_result("APP-0001", "approved")
        wt = self.run / "tasks" / "APP-0001" / "review-APP-0001"
        self.assertTrue(wt.exists())
        # A move that fails leaves the launch as it is.
        self.fail_file.write_text("edit")
        self.assertIn("aven edit", self.refused("answer", "A1", "Apply"))
        self.assertTrue(wt.exists())
        out = self.cmd("answer", "A1", "Apply")
        self.assertFalse(wt.exists())
        self.assertIn("The agent of APP-0001 can still run.", out)
        self.assertIn("do not run `ultrareview.py step` for it", out)
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.assertIn("ended its review", self.not_applied(output))
        self.assertEqual(self.aven("OTH-0001")["metadata"], {})

    def test_a_project_move_of_a_waiting_task_names_no_agent(self):
        self.waiting(proposal=self.MOVE)
        self.assertNotIn("can still run", self.cmd("answer", "A2", "Apply"))

    def test_an_ended_close_ask_names_the_surviving_task(self):
        ends = {
            "answer": ("answer", "A2", "Apply"),
            "set": ("set", "APP-0001", "noted", "--note", "x"),
        }
        for name, command in ends.items():
            with self.subTest(name):
                self.clean()
                self.setUp()
                self.started("APP-0001")
                close = {"kind": "duplicate", "evidence": "e", "duplicate_of": "APP-0009"}
                self.result("APP-0001", "close", close=close, proposal=self.MOVE)
                out = self.cmd(*command)
                self.assertIn(
                    'ENDED A1 APP-0001 "Close this task as duplicate of APP-0009? e"\n', out
                )
                ref = "OTH-0001" if name == "answer" else "APP-0001"
                self.assertIn(
                    "Review decision: the review proposed to close this task as duplicate"
                    " of APP-0009, and the user has not decided. e",
                    self.aven(ref)["notes"],
                )

    def test_a_close_ends_the_close_ask_of_the_task_without_a_report(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=[OVERLAP])
        self.result("APP-0002", "close", close=self.INVALID)
        out = self.cmd("answer", "A1", "Close APP-0002")
        self.assertIn("CLOSE APP-0002 canceled\n", out)
        self.assertNotIn("ENDED", out)
        self.assertNotIn("without an answer", out)
        self.assertNotIn(self.UNDECIDED, self.aven("APP-0002")["notes"])
        self.assertEqual(self.asks(), [])

    def test_a_question_answered_before_the_move_does_not_end(self):
        self.waiting(proposal=self.MOVE)
        self.cmd("answer", "A1", "Retry")
        out = self.cmd("answer", "A2", "Apply")
        self.assertNotIn("ENDED", out)
        self.assertNotIn("without an answer", out)
        self.assertNotIn(UNANSWERED, self.aven("OTH-0001")["notes"])

    def test_a_failed_move_leaves_one_note_of_an_unanswered_question(self):
        self.waiting(proposal=self.MOVE)
        self.fail_file.write_text("edit")
        self.assertIn("aven edit", self.refused("answer", "A2", "Apply"))
        self.assertEqual([a["id"] for a in self.asks()], ["A1", "A2"])
        self.assertIn("ENDED A1", self.cmd("answer", "A2", "Apply"))
        self.assertEqual(self.aven("OTH-0001")["notes"].count(UNANSWERED), 1)

    def test_a_move_outside_the_run_reports_the_open_asks(self):
        ends = {
            "needs-user": ({"questions": [QUESTION]}, QUESTION["question"], UNANSWERED),
            "close": ({"close": self.INVALID}, json.loads(self.ASKED), self.UNDECIDED),
        }
        for status, (fields, question, note) in ends.items():
            for command in ("next", "asks"):
                with self.subTest(status=status, command=command):
                    self.clean()
                    self.setUp()
                    self.started("APP-0001")
                    self.result("APP-0001", status, **fields)
                    self.move("APP-0001")
                    p = self.call(command)
                    self.assertEqual(p.returncode, 0, p.stderr)
                    self.assertIn("ends the question A1 without an answer", p.stderr)
                    self.assertIn(json.dumps(question), p.stderr)
                    self.assertEqual(self.aven("OTH-0001")["notes"], [note])
                    self.assertEqual(self.asks(), [])

    def test_a_split_does_not_relaunch_a_task_that_moved(self):
        self.started("APP-0001")
        self.result(
            "APP-0001", "approved", proposal=self.MOVE, issues=[{**ISSUE, "split": True}]
        )
        self.cmd("answer", "A1", "Apply")
        self.cmd("answer", "A2", "Create and review")
        self.task("APP-0002")
        # A note that fails leaves the ask for a second call.
        self.fail_file.write_text("note")
        self.refused("add", "APP-0002", "--issue", "A2")
        self.assertEqual([a["id"] for a in self.asks("accepted")], ["A2"])
        self.assertNotIn("APP-0002", self.states())
        out = self.cmd("add", "APP-0002", "--issue", "A2")
        self.assertIn("SPLIT APP-0001 got the split of APP-0002 as a note", out)
        self.assertEqual(self.states(), {"APP-0001": "reviewed", "APP-0002": "pending"})
        note = self.aven("OTH-0001")["notes"][-1]
        self.assertIn(f'a second change in this task: "{ISSUE["title"]}"', note)
        self.assertIn("the new task APP-0002. Remove its content from this task", note)
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0002"])

    def test_a_fix_to_a_task_that_moved_becomes_a_note(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved", proposal=self.MOVE)
        self.cmd("answer", "A1", "Apply")
        out = self.result(
            "APP-0002",
            "approved",
            fixes=[{"ref": "APP-0001", "problem": "The title is stale.", "fix": "Retitle it."}],
        )
        self.assertIn("FIX APP-0001 got the fix from APP-0002 as a note", out)
        self.assertEqual(self.states()["APP-0001"], "reviewed")
        self.assertEqual(self.aven("OTH-0001")["notes"][-1], self.FIX_NOTE)
        self.assertIn("No fix is queued", (self.run / "fixes.md").read_text())
        self.assertEqual(self.launch(), [])

    def test_an_overturned_answer_does_not_relaunch_a_task_that_moved(self):
        self.started("APP-0001")
        self.result("APP-0001", "needs-user", questions=[QUESTION], proposal=self.MOVE)
        self.cmd("answer", "A1", "Retry", "--orchestrator", "The session settled it.")
        self.cmd("answer", "A2", "Apply")
        out = self.cmd("answer", "A1", "Fail")
        self.assertIn("this run does not review it again", out)
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.assertIn("and answered: Fail", self.aven("OTH-0001")["notes"][-1])
        self.assertEqual(self.launch(), [])

    def test_next_notes_a_task_that_someone_moved_outside_the_run(self):
        self.fixed()
        self.move("APP-0001")
        p = self.call("next")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("APP-0001 moved to the project other", p.stderr)
        self.assertEqual(self.launches(p.stdout)[0], [])
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.assertEqual(self.asks(), [])
        self.assertEqual(self.aven("OTH-0001")["notes"], [self.FIX_NOTE, UNANSWERED])

    def test_relaunch_refuses_a_task_that_moved(self):
        self.started("APP-0001")
        self.move("APP-0001")
        err = self.refused("relaunch", "APP-0001")
        self.assertIn("APP-0001 moved to the project other", err)
        self.assertIn("set APP-0001 noted", err)
        self.cmd("set", "APP-0001", "noted", "--note", "the task moved")
        self.assertEqual(self.states()["APP-0001"], "noted")

    def test_an_accepted_issue_waits_for_its_task(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[ISSUE])
        out = self.cmd("answer", "A1", "Create and review")
        self.assertIn(f'a duplicate of "{ISSUE["title"]}"', out)
        self.assertIn("`ultrareview.py file A1`", out)
        self.assertNotIn("--merge", out)
        self.assertNotIn("--type", out)
        self.assertIn("Then: File the task of each accepted issue ask", out)
        self.assertEqual([a["id"] for a in self.asks("accepted")], ["A1"])
        status = self.cmd("status")
        self.assertNotIn("ended:", status)
        self.assertIn("File the task of each accepted issue ask (A1)", status)
        self.assertIn(f'{json.dumps(ISSUE["title"])} type=docs description=', status)
        self.task("APP-0002")
        self.cmd("add", "APP-0002", "--issue", "A1")
        self.assertEqual(self.asks("open", "accepted"), [])
        self.assertEqual(self.states()["APP-0002"], "pending")
        self.assertEqual(self.states()["APP-0001"], "reviewed")

    def test_an_issue_stored_without_a_type_still_reaches_its_task(self):
        # A run that stored its issues before issues carried a type
        # holds asks without one.
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[ISSUE])
        st = self.state()
        for ask in st["asks"]:
            del ask["data"]["type"]
        (self.run / "state.json").write_text(json.dumps(st))
        status = self.cmd("status")
        self.assertIn(f'{json.dumps(ISSUE["title"])} description=', status)
        self.assertNotIn("type=", status)
        out = self.cmd("answer", "A1", "Create and review")
        self.assertIn("did not give a type for A1, so pass --type", out)
        self.assertIn(f'{json.dumps(ISSUE["title"])} description=', self.cmd("status"))

    def test_a_split_returns_the_first_task_to_pending(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[{**ISSUE, "split": True}])
        self.cmd("answer", "A1", "Create and review")
        self.task("APP-0002")
        self.cmd("add", "APP-0002", "--issue", "A1")
        self.assertEqual(self.states()["APP-0001"], "pending")
        answers = self.state()["tasks"]["APP-0001"]["answers"]
        self.assertIn("APP-0002", answers[0]["answer"])

    def test_an_issue_sent_to_a_task_of_the_run_reaches_its_next_reviser(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0002", "approved")
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.cmd("answer", "A1", "Create and review")
        self.cmd("add", "APP-0002", "--issue", "A1")
        self.assertEqual(self.states()["APP-0002"], "pending")
        (answer,) = self.state()["tasks"]["APP-0002"]["answers"]
        self.assertIn(ISSUE["title"], answer["question"])
        self.assertIn("## Observed", answer["question"])

    def test_an_issue_sent_to_a_task_outside_the_run_reaches_its_reviser(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.cmd("answer", "A1", "Create and review")
        # The marker of an earlier pass keeps the task out of the queue.
        self.task("APP-0002", metadata={"review": "1"})
        self.assertNotIn("APP-0002", self.states())
        self.cmd("add", "APP-0002", "--issue", "A1")
        (o,) = self.launch()
        self.assertEqual(o["task"]["ref"], "APP-0002")
        (answer,) = o["task"]["resume"]["answers"]
        self.assertIn(ISSUE["title"], answer["question"])
        self.assertIn(ISSUE["description"], answer["question"])

    def test_a_fix_to_a_task_of_the_run_reaches_its_next_reviser(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0002", "approved")
        out = self.result(
            "APP-0001",
            "approved",
            fixes=[{"ref": "app-0002", "problem": "The title names the fix.", "fix": "Retitle it."}],
        )
        self.assertIn("FIX APP-0002", out)
        self.assertEqual(self.asks(), [])
        self.assertEqual(self.states()["APP-0002"], "pending")
        (answer,) = self.state()["tasks"]["APP-0002"]["answers"]
        self.assertIn("APP-0001", answer["question"])
        self.assertIn("The title names the fix.", answer["question"])
        self.assertEqual(answer["answer"], "Apply this fix: Retitle it.")
        # The launch passes the fix apart from the answers of the user,
        # so its agents do not credit the user with it.
        (o,) = self.launch()
        self.assertEqual(o["task"]["resume"]["answers"], [])
        self.assertEqual(
            o["task"]["resume"]["fixes"],
            [{"from": "APP-0001", "problem": "The title names the fix.", "fix": "Retitle it."}],
        )

    def test_a_fix_to_a_task_outside_the_run_becomes_a_note(self):
        self.started("APP-0001")
        self.task("APP-0009", status="done")
        self.result(
            "APP-0001",
            "approved",
            fixes=[{"ref": "APP-0009", "problem": "The epic misses a child.", "fix": "Name it."}],
        )
        self.assertEqual(self.asks(), [])
        self.assertNotIn("APP-0009", self.states())
        self.assertIn("Apply this fix: Name it.", self.aven("APP-0009")["notes"][-1])

    def test_an_issue_takes_its_type_from_the_title_or_the_scope(self):
        untyped = {k: v for k, v in ISSUE.items() if k != "type"}
        cases = (
            # A Conventional Commits title gives its type, and the title
            # loses the prefix.
            ({**untyped, "title": "fix(scan): a header is accepted"}, "A header is accepted", "fix"),
            ({**untyped, "title": "feat!: add a flag"}, "Add a flag", "feat"),
            # A type with a scope drops the scope.
            ({**ISSUE, "type": "docs(claude)"}, ISSUE["title"], "docs"),
            # A valid type wins over the prefix of the title.
            ({**ISSUE, "title": "fix: x is wrong"}, "X is wrong", "docs"),
            # No type at all: the orchestrator picks it when it files.
            (untyped, ISSUE["title"], None),
            ({**ISSUE, "type": "style"}, ISSUE["title"], None),
        )
        for issue, title, kind in cases:
            with self.subTest(issue=issue):
                self.clean()
                self.setUp()
                self.started("APP-0001")
                self.result("APP-0001", "approved", issues=[issue])
                (ask,) = self.asks()
                self.assertEqual(ask["data"]["title"], title)
                self.assertEqual(ask["data"].get("type"), kind)
                self.assertEqual(self.states()["APP-0001"], "reviewed")

    def test_skip_records_the_issue_in_a_note(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.cmd("answer", "A1", "Skip")
        self.assertIn("## Observed", self.aven("APP-0001")["notes"][-1])
        self.assertIn("ended:", self.cmd("status"))

    def test_defer_writes_each_ask_into_its_task(self):
        self.waiting(issues=[ISSUE])
        self.cmd("answer", "A2", "Create and review")
        out = self.cmd("defer")
        self.assertIn("deferred A1", out)
        self.assertIn("deferred A2", out)
        self.assertIn("The run has ended", out)
        notes = self.aven("APP-0001")["notes"]
        self.assertIn("Should the client retry? Options: Retry; Fail", notes[0])
        self.assertIn("Docs name a removed flag", notes[1])
        self.assertEqual(self.states()["APP-0001"], "noted")

    def test_defer_notes_whether_the_user_accepted_an_issue(self):
        self.started("APP-0001")
        other = {**ISSUE, "title": "Help text omits a flag"}
        self.result("APP-0001", "approved", issues=[ISSUE, other])
        self.cmd("answer", "A1", "Create and review")
        self.cmd("defer")
        accepted, undecided = self.aven("APP-0001")["notes"][-2:]
        self.assertIn(
            f'the review reported "{ISSUE["title"]}", and the user accepted the issue'
            " for a task of its own. The run ended the question before anyone filed"
            " that task.",
            accepted,
        )
        self.assertNotIn("has not decided", accepted)
        self.assertIn(
            'the review reported "Help text omits a flag", and the user has not decided'
            " whether to file it.",
            undecided,
        )
        for note in (accepted, undecided):
            self.assertTrue(note.startswith("Review decision:"), note)
            self.assertIn("## Observed", note)

    def test_defer_writes_a_close_ask_into_its_task(self):
        self.started("APP-0001")
        self.result("APP-0001", "close", close=self.INVALID)
        self.assertIn("deferred A1\n", self.cmd("defer"))
        self.assertEqual(self.aven("APP-0001")["notes"], [self.UNDECIDED])
        self.assertEqual(self.states()["APP-0001"], "noted")

    def test_defer_takes_one_ask(self):
        self.waiting(issues=[ISSUE])
        self.cmd("defer", "a2")
        self.assertEqual([a["id"] for a in self.asks()], ["A1"])
        self.assertEqual(self.states()["APP-0001"], "waiting")

    def test_answer_refuses_a_settled_ask_and_an_empty_answer(self):
        self.waiting()
        self.assertIn("the answer is empty", self.refused("answer", "A1", " "))
        self.cmd("answer", "A1", "Retry")
        self.assertIn("is settled", self.refused("answer", "A1", "Retry"))
        self.assertIn("does not hold the ask", self.refused("answer", "A9", "x"))

    def test_set_noted_ends_the_asks_of_the_task(self):
        self.waiting()
        out = self.cmd("set", "APP-0001", "noted", "--note", "the user dropped the review")
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.assertEqual(self.asks(), [])
        self.assertIn(f"ENDED A1 APP-0001 {json.dumps(QUESTION['question'])}\n", out)
        self.assertIn("The set command ended A1 without an answer. Tell the user", out)
        self.assertIn("Then: The run has ended.", out)
        self.assertEqual(
            self.aven("APP-0001")["notes"], [UNANSWERED, "the user dropped the review"]
        )

    # The note of the fix that the review of APP-0002 hands to APP-0001.
    FIX_NOTE = (
        "The review of APP-0002 found a fault in the text of this task: The"
        " title is stale.\n\nApply this fix: Retitle it."
    )

    def fixed(self, *questions, **fields):
        """A run in which APP-0001 holds a fix from APP-0002 that no launch applied.

        APP-0001 ends with the given result before APP-0002 hands it the
        fix, so it waits for the user when the result asks questions.
        """
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=list(questions or [QUESTION]), **fields)
        out = self.result(
            "APP-0002",
            "approved",
            fixes=[{"ref": "APP-0001", "problem": "The title is stale.", "fix": "Retitle it."}],
        )
        self.assertIn("FIX APP-0001 gets the fix from APP-0002 in its next launch", out)

    def test_defer_notes_a_fix_that_no_launch_applied(self):
        self.fixed()
        out = self.cmd("defer")
        self.assertIn("noted APP-0001", out)
        self.assertIn("The run has ended", out)
        notes = self.aven("APP-0001")["notes"]
        self.assertEqual(len(notes), 2, notes)
        self.assertIn("Should the client retry?", notes[0])
        self.assertEqual(notes[1], self.FIX_NOTE)

    def test_defer_does_not_note_an_answer_of_the_user_again(self):
        other = {**QUESTION, "question": "Which timeout?"}
        self.fixed(QUESTION, other)
        self.cmd("answer", "A1", "Retry")
        self.cmd("defer")
        notes = self.aven("APP-0001")["notes"]
        self.assertEqual(len(notes), 3, notes)
        self.assertIn("The user answered: Retry", notes[0])
        self.assertIn("Which timeout?", notes[1])
        self.assertEqual(notes[2], self.FIX_NOTE)
        # A later launch of the task still applies each answer.
        self.cmd("add", "APP-0001")
        (o,) = self.launch()
        self.assertEqual(
            [x["answer"] for x in o["task"]["resume"]["answers"]], ["Retry"]
        )
        self.assertEqual(
            [x["fix"] for x in o["task"]["resume"]["fixes"]], ["Retitle it."]
        )

    def test_defer_notes_an_issue_sent_to_a_waiting_task(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0002", "needs-user", questions=[QUESTION])
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.cmd("answer", "A2", "Create and review")
        self.cmd("add", "APP-0002", "--issue", "A2")
        self.cmd("defer")
        self.assertEqual(self.states()["APP-0002"], "noted")
        notes = self.aven("APP-0002")["notes"]
        self.assertIn("Docs name a removed flag", notes[-1])
        self.assertIn("The user sent this issue to this task", notes[-1])

    def test_set_noted_notes_a_fix_that_no_launch_applied(self):
        self.fixed()
        self.cmd("set", "APP-0001", "noted", "--note", "the user dropped the review")
        self.assertEqual(
            self.aven("APP-0001")["notes"],
            [self.FIX_NOTE, UNANSWERED, "the user dropped the review"],
        )

    def test_a_failed_set_noted_leaves_one_note_of_each_text(self):
        self.fixed()
        args = ("set", "APP-0001", "noted", "--note", "the user dropped the review")
        # The first two notes pass, and the third note fails.
        self.fail_file.write_text("note 2")
        self.assertIn("aven note", self.refused(*args))
        self.assertEqual(self.states()["APP-0001"], "waiting")
        self.assertEqual(self.aven("APP-0001")["notes"], [self.FIX_NOTE, UNANSWERED])
        self.cmd(*args)
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.assertCountEqual(
            self.aven("APP-0001")["notes"],
            ["the user dropped the review", self.FIX_NOTE, UNANSWERED],
        )

    def test_close_notes_a_fix_that_no_launch_applied(self):
        self.started("APP-0001", "APP-0002")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "fixed", "evidence": "Commit abc fixed it.", "duplicate_of": ""},
        )
        self.result(
            "APP-0002",
            "approved",
            fixes=[{"ref": "APP-0001", "problem": "The title is stale.", "fix": "Retitle it."}],
        )
        self.cmd("answer", "A1", "Close")
        self.assertEqual(self.states()["APP-0001"], "closed")
        self.assertEqual(self.aven("APP-0001")["notes"][-1], self.FIX_NOTE)

    def test_a_project_move_notes_a_fix_before_the_ref_changes(self):
        self.fixed(proposal={"status": "", "priority": "", "project": "other", "reason": "r"})
        self.cmd("answer", "A2", "Apply")
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.assertIn(self.FIX_NOTE, self.aven("OTH-0001")["notes"])

    def test_a_project_move_is_not_reported_as_a_close(self):
        self.waiting(proposal={"status": "", "priority": "", "project": "other", "reason": "r"})
        self.assertNotIn("The close ended", self.cmd("answer", "A2", "Apply"))

    def test_a_task_closed_outside_the_run_keeps_its_fix_as_a_note(self):
        self.fixed()
        self.change("APP-0001", status="done")
        self.cmd("next")
        self.assertEqual(self.states()["APP-0001"], "closed")
        self.assertEqual(self.aven("APP-0001")["notes"], [self.FIX_NOTE, UNANSWERED])

    def test_a_deleted_task_gets_no_note_of_its_fix(self):
        self.fixed()
        self.change("APP-0001", deleted=True)
        self.cmd("next")
        self.assertEqual(self.states()["APP-0001"], "closed")
        self.assertEqual(self.aven("APP-0001")["notes"], [])

    def test_a_task_that_aven_no_longer_shows_closes_without_a_note(self):
        self.fixed()
        db = self.db()
        db["tasks"]["APP-0009"] = db["tasks"].pop("APP-0001")
        self.db_path.write_text(json.dumps(db))
        self.cmd("next")
        self.assertEqual(self.states()["APP-0001"], "closed")
        self.assertEqual(self.aven("APP-0009")["notes"], [])

    def test_keep_open_does_not_note_its_decision_again(self):
        self.started("APP-0001", "APP-0002")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "invalid", "evidence": "No fault.", "duplicate_of": ""},
        )
        self.result(
            "APP-0002",
            "approved",
            fixes=[{"ref": "APP-0001", "problem": "The title is stale.", "fix": "Retitle it."}],
        )
        self.cmd("answer", "A1", "Keep open")
        self.cmd("set", "APP-0001", "noted", "--note", "x")
        notes = self.aven("APP-0001")["notes"]
        self.assertEqual(len(notes), 3, notes)
        self.assertIn("The user answered: Keep open", notes[0])
        self.assertEqual(notes[1:], [self.FIX_NOTE, "x"])


class FileTest(Case):
    """The file command, which turns accepted issue asks into tasks."""

    MISC = "APP-0100"

    def accepted(self, *reports, epic=True):
        """A run whose user accepted issues, each given as a ref and its fields."""
        if epic:
            self.task(self.MISC, title="Miscellaneous", is_epic=True)
        refs = list(dict.fromkeys(ref for ref, _ in reports))
        self.started(*refs)
        for ref in refs:
            issues = [{**ISSUE, **fields} for r, fields in reports if r == ref]
            self.result(ref, "approved", issues=issues)
        self.cmd("answer", *(a["id"] for a in self.asks()), "Create and review")

    def filed(self):
        """The tasks that the script created, by ref."""
        return {r: t for r, t in self.db()["tasks"].items() if "-N" in r}

    def notes(self):
        return (self.run / "notes.md").read_text()

    def test_file_creates_one_linked_task_per_ask(self):
        self.accepted(
            ("APP-0001", {}),
            ("APP-0002", {"title": "--force deletes a file", "type": "fix"}),
        )
        out = self.cmd("file", "A1", "a2")
        self.assertIn('FILED APP-N001 for A1 type=docs epic=APP-0100 "Docs name', out)
        self.assertIn("ACTION ", out)
        first, second = self.filed().values()
        self.assertEqual(first["title"], ISSUE["title"])
        self.assertEqual(first["description"].strip(), ISSUE["description"])
        self.assertEqual(first["labels"], ["docs"])
        self.assertEqual(first["epic"], self.MISC)
        self.assertEqual(first["related"], ["APP-0001"])
        self.assertEqual(second["title"], "--force deletes a file")
        # file created the label, because aven did not know it.
        self.assertEqual(second["labels"], ["fix"])
        self.assertEqual(second["related"], ["APP-0002"])
        self.assertEqual(self.states()["APP-N001"], "pending")
        self.assertEqual(self.states()["APP-N002"], "pending")
        self.assertEqual(self.states()["APP-0001"], "reviewed")
        self.assertEqual([a["created"] for a in self.asks("settled")], ["APP-N001", "APP-N002"])
        self.assertEqual(
            self.notes().splitlines(),
            [
                "- Filed APP-N001 (docs, epic APP-0100) for A1 from the review of"
                " APP-0001: Docs name a removed flag",
                "- Filed APP-N002 (fix, epic APP-0100) for A2 from the review of"
                " APP-0002: --force deletes a file",
            ],
        )

    def test_merge_files_one_task_for_several_reports(self):
        report = "Summary.\n\n## Observed\ny\n\n```sh\n# a comment\n```\n\n### Detail\nz"
        self.accepted(
            ("APP-0001", {}),
            ("APP-0002", {"title": "A flag of the docs is gone", "description": report}),
        )
        self.cmd("file", "A1", "A2", "--merge")
        (task,) = self.filed().values()
        self.assertEqual(task["title"], ISSUE["title"])
        self.assertEqual(task["related"], ["APP-0001", "APP-0002"])
        body = task["description"]
        self.assertTrue(body.startswith("## Observed\nx\n\n## Additional reports\n"), body)
        self.assertIn(
            "### Report from the review of APP-0002\n\nTitle: A flag of the docs is gone\n",
            body,
        )
        # The headings of the second report lie under its own heading, and
        # the comment in its code block is not a heading.
        self.assertIn("\n#### Observed\ny\n", body)
        self.assertIn("\n# a comment\n", body)
        self.assertIn("\n##### Detail\nz\n", body)
        self.assertEqual([a["created"] for a in self.asks("settled")], ["APP-N001"] * 2)
        self.assertIn("for A1, A2 from the review of APP-0001, APP-0002", self.notes())

    def test_a_second_change_takes_the_epic_of_its_task(self):
        split = {"split": True}
        self.task("APP-0200", is_epic=True)
        self.task("APP-0201", is_epic=True, status="done")
        self.accepted(
            ("APP-0001", {**split, "title": "one"}),
            ("APP-0002", {**split, "title": "two"}),
            ("APP-0003", {**split, "title": "three"}),
            ("APP-0004", {"title": "four"}),
        )
        self.change("APP-0001", epic="APP-0200")
        # The user turned the second task into an epic after its review.
        self.change("APP-0002", is_epic=True)
        self.change("APP-0003", epic="APP-0201")
        # Only a second change takes the epic of the reviewed task.
        self.change("APP-0004", epic="APP-0200")
        self.cmd("file", "A1", "A2", "A3", "A4")
        filed = self.filed()
        self.assertEqual(
            [t["epic"] for t in filed.values()],
            ["APP-0200", "APP-0002", self.MISC, self.MISC],
        )
        # The epic link already ties the second task to its epic.
        self.assertEqual(filed["APP-N002"]["related"], [])
        # The next reviser of the first task removes the moved change.
        self.assertEqual(self.states()["APP-0001"], "pending")
        (answer,) = self.state()["tasks"]["APP-0001"]["answers"]
        self.assertIn("APP-N001", answer["answer"])

    def test_a_merge_takes_the_epic_of_a_later_second_change(self):
        self.task("APP-0200", is_epic=True)
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b", "split": True}))
        self.change("APP-0002", epic="APP-0200")
        self.cmd("file", "A1", "A2", "--merge")
        self.assertEqual(self.filed()["APP-N001"]["epic"], "APP-0200")

    def test_a_second_change_does_not_take_an_epic_of_another_project(self):
        split = {"split": True}
        self.task("OTH-0200", project="other", is_epic=True)
        self.accepted(
            ("APP-0001", {**split, "title": "one"}),
            ("APP-0002", {**split, "title": "two"}),
            ("APP-0003", {**split, "title": "three"}),
        )
        # The first task moved to the other project and joined its epic.
        self.move("APP-0001")
        self.change("OTH-0001", epic="OTH-0200")
        # The epic of the second task moved, and aven kept the link.
        self.change("APP-0002", epic="OTH-0200")
        # The third task is an epic that moved.
        self.change("APP-0003", is_epic=True, project="other")
        self.cmd("file", "A1", "A2", "A3")
        self.assertEqual(
            [t["epic"] for t in self.filed().values()], [self.MISC] * 3
        )
        self.assertEqual(self.filed()["APP-N001"]["related"], ["OTH-0001"])

    def test_epic_of_another_project_files_nothing(self):
        self.accepted(("APP-0001", {}))
        self.task("OTH-0200", project="other", is_epic=True)
        self.assertIn(
            "the epic OTH-0200 belongs to the project other, and this run files"
            " tasks in the project app",
            self.refused("file", "A1", "--epic", "OTH-0200"),
        )
        self.assertEqual(self.filed(), {})

    def test_epic_names_the_epic_of_each_task(self):
        self.accepted(("APP-0001", {}), epic=False)
        self.task("APP-0200", is_epic=True)
        self.assertIn("APP-0001 is not an open epic", self.refused("file", "A1", "--epic", "APP-0001"))
        self.cmd("file", "A1", "--epic", "app-0200")
        self.assertEqual(self.filed()["APP-N001"]["epic"], "APP-0200")

    def test_file_refuses_before_its_first_write(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}), epic=False)
        self.assertIn("File it with `aven add", self.refused("file", "A1", "A2"))
        self.task(self.MISC, title="Miscellaneous", is_epic=True, status="done")
        self.assertIn(f"aven edit {self.MISC} --status inbox", self.refused("file", "A1"))
        self.change(self.MISC, status="inbox")
        self.assertIn("names the ask A1 twice", self.refused("file", "A1", "A1"))
        st = self.state()
        del st["asks"][1]["data"]["type"]
        (self.run / "state.json").write_text(json.dumps(st))
        self.assertIn("did not give a type for A2", self.refused("file", "A1", "A2"))
        self.assertEqual(self.filed(), {})
        self.assertEqual(self.notes(), "")
        # The flag types only the issue without a type of its own.
        self.cmd("file", "A1", "A2", "--type", "perf")
        self.assertEqual([t["labels"] for t in self.filed().values()], [["docs"], ["perf"]])

    def test_file_takes_only_accepted_issues(self):
        self.started("APP-0001")
        self.result("APP-0001", "needs-user", questions=[QUESTION], issues=[
            ISSUE, {**ISSUE, "title": "b"}
        ])
        self.assertIn("is not an issue ask", self.refused("file", "A1"))
        self.assertIn("the user has not accepted the ask A2", self.refused("file", "A2"))
        self.cmd("answer", "A3", "Skip")
        self.assertIn("settled without a task: Skip", self.refused("file", "A3"))

    def test_a_second_call_continues_after_an_error(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}), ("APP-0003", {"title": "c"}))
        for failing in ("epic", "related"):
            with self.subTest(failing=failing):
                self.fail_file.write_text(failing)
                self.assertIn("one time", self.refused("file", "A1", "A2", "--merge"))
                self.assertEqual(list(self.filed()), ["APP-N001"])
                self.assertEqual(len(self.asks("accepted")), 3)
        self.assertIn(
            "Finish it first with file A1 A2 --merge", self.refused("file", "A1", "A3")
        )
        # The queue of the run adds the new task before the second call.
        self.cmd("next")
        self.assertEqual(self.states()["APP-N001"], "inflight")
        self.cmd("file", "A1", "A2", "--merge")
        self.assertEqual(list(self.filed()), ["APP-N001"])
        self.assertEqual(self.filed()["APP-N001"]["related"], ["APP-0001", "APP-0002"])
        self.assertEqual(self.states()["APP-N001"], "inflight")
        # The task carries the issue itself, so its reviser does not get an answer.
        self.assertEqual(self.state()["tasks"]["APP-N001"]["answers"], [])
        self.assertEqual(self.notes().count("- Filed"), 1)

    def test_a_failed_creation_leaves_the_issues_accepted(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        self.fail_file.write_text("add")
        self.assertIn("the stub fails add one time", self.refused("file", "A1", "A2"))
        self.assertEqual(self.filed(), {})
        self.assertEqual([a["id"] for a in self.asks("accepted")], ["A1", "A2"])
        self.cmd("file", "A1", "A2")
        self.assertEqual([t["title"] for t in self.filed().values()], [ISSUE["title"], "b"])

    def test_an_unfinished_task_blocks_add_and_defer(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}), ("APP-0003", {"title": "c"}))
        self.task("APP-0300")
        self.fail_file.write_text("epic")
        self.refused("file", "A1", "A2", "--merge")
        for args in (("add", "APP-0300", "--issue", "A1"), ("defer", "A3", "A2"), ("defer",)):
            with self.subTest(args=args):
                err = self.refused(*args)
                self.assertIn("created APP-N001 for A1, A2 and did not finish it", err)
                self.assertIn("first with file A1 A2 --merge, or delete it with", err)
                self.assertIn("`aven delete APP-N001`", err)
                self.assertEqual(len(self.asks("accepted")), 3)
                self.assertNotIn("APP-0300", self.states())
                # The note of the passed review is the only one.
                self.assertEqual(len(self.db()["tasks"]["APP-0003"]["notes"]), 1)
        # The other issues do not wait for the unfinished task.
        self.cmd("defer", "A3")
        self.cmd("file", "A1", "A2", "--merge")
        self.assertEqual(self.filed()["APP-N001"]["epic"], self.MISC)

    def test_the_printed_command_finishes_the_task_of_the_stopped_call(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        self.task("APP-0200", is_epic=True)
        # An issue whose agent did not give a type takes the type of the call.
        st = self.state()
        for ask in st["asks"]:
            del ask["data"]["type"]
        (self.run / "state.json").write_text(json.dumps(st))
        self.fail_file.write_text("epic")
        self.refused("file", "A1", "A2", "--merge", "--type", "perf", "--epic", "APP-0200")
        err = self.refused("defer")
        command = re.search(r"Finish it first with (file .*?), or", err)[1].split()
        # The command does not fall back to another epic by itself.
        self.change("APP-0200", status="done")
        self.assertIn("APP-0200 is not an open epic", self.refused(*command))
        self.change("APP-0200", status="inbox")
        out = self.cmd(*command)
        self.assertIn("FILED APP-N001 for A1 A2 type=perf epic=APP-0200", out)
        self.assertEqual(self.filed()["APP-N001"]["epic"], "APP-0200")
        self.assertIn("- Filed APP-N001 (perf, epic APP-0200)", self.notes())

    def test_epic_replaces_the_epic_of_a_stopped_call(self):
        self.accepted(("APP-0001", {}))
        self.task("APP-0200", is_epic=True)
        self.fail_file.write_text("epic")
        self.refused("file", "A1")
        self.cmd("file", "A1", "--epic", "APP-0200")
        self.assertEqual(self.filed()["APP-N001"]["epic"], "APP-0200")

    def test_the_replaced_epic_outlives_a_second_error(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        self.task("APP-0200", is_epic=True)
        for ask_id in ("A1", "A2"):
            self.fail_file.write_text("epic")
            self.refused("file", ask_id)
        # The call stops at the first task, and it replaces both epics.
        self.fail_file.write_text("epic")
        self.refused("file", "A1", "A2", "--epic", "APP-0200")
        for ref in ("APP-N001", "APP-N002"):
            err = self.refused("defer")
            command = re.search(r"Finish it first with (file .*?), or", err)[1].split()
            self.assertIn(f"FILED {ref} ", self.cmd(*command))
            self.assertEqual(self.filed()[ref]["epic"], "APP-0200")

    def test_a_second_change_of_a_task_that_moved_becomes_a_note(self):
        self.accepted(("APP-0001", {"split": True}))
        self.move("APP-0001")
        self.fail_file.write_text("note")
        self.refused("file", "A1")
        self.assertEqual(self.notes(), "")
        self.assertEqual([a["id"] for a in self.asks("accepted")], ["A1"])
        out = self.cmd("file", "A1")
        self.assertIn("SPLIT APP-0001 got the split of APP-N001 as a note", out)
        self.assertEqual(self.states(), {"APP-0001": "reviewed", "APP-N001": "pending"})
        note = self.aven("OTH-0001")["notes"][-1]
        self.assertIn("the new task APP-N001. Remove its content from this task", note)

    def test_a_failed_note_does_not_repeat_the_note_of_an_earlier_split(self):
        commands = {
            "APP-0300": ("add", "APP-0300", "--issue", "A1", "A2"),
            "APP-N001": ("file", "A1", "A2", "--merge"),
        }

        def splits(ref):
            notes = self.aven(ref)["notes"]
            return [n for n in notes if "found a second change in this task" in n]

        for new_ref, command in commands.items():
            with self.subTest(command[0]):
                self.clean()
                self.setUp()
                self.accepted(
                    ("APP-0001", {"split": True, "title": "one"}),
                    ("APP-0002", {"split": True, "title": "two"}),
                )
                self.move("APP-0001")
                self.move("APP-0002")
                self.task("APP-0300")
                # The first note passes, and the second note fails.
                self.fail_file.write_text("note 1")
                self.assertIn("aven note", self.refused(*command))
                self.assertEqual([len(splits(r)) for r in ("OTH-0001", "OTH-0002")], [1, 0])
                self.assertEqual([a["id"] for a in self.asks("accepted")], ["A1", "A2"])
                out = self.cmd(*command)
                for ref, title in (("0001", "one"), ("0002", "two")):
                    self.assertIn(f"SPLIT APP-{ref} got the split of {new_ref} as a note", out)
                    (note,) = splits(f"OTH-{ref}")
                    self.assertIn(f'"{title}"', note)
                    self.assertIn(f"the new task {new_ref}.", note)

    def test_a_paused_run_names_the_pause_in_each_action(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.task(self.MISC, title="Miscellaneous", is_epic=True)
        self.cmd("pause")
        self.assertIn("ACTION The run is paused", self.cmd("asks", "--short"))
        self.cmd("answer", "A1", "Create and review")
        self.assertIn("ACTION The run is paused", self.cmd("file", "A1"))
        self.assertEqual(self.states()["APP-N001"], "pending")

    def test_add_takes_the_issues_of_an_unfinished_task(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        self.task("APP-0300")
        self.fail_file.write_text("epic")
        self.refused("file", "A1")
        # The caller can finish the task by hand and record it.
        self.cmd("add", "APP-N001", "--issue", "A1")
        self.fail_file.write_text("epic")
        self.refused("file", "A2")
        # A deleted task does not block its issue.
        self.change("APP-N002", deleted=True)
        self.cmd("add", "APP-0300", "--issue", "A2")
        self.assertEqual([a["created"] for a in self.asks("settled")], ["APP-N001", "APP-0300"])

    def test_add_takes_every_issue_of_an_unfinished_merge(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        self.fail_file.write_text("epic")
        self.refused("file", "A1", "A2", "--merge")
        self.assertIn(
            "Finish it first with file A1 A2 --merge",
            self.refused("add", "APP-N001", "--issue", "A1"),
        )
        self.assertEqual([a["id"] for a in self.asks("accepted")], ["A1", "A2"])
        self.cmd("add", "APP-N001", "--issue", "A1", "A2")
        self.assertEqual([a["created"] for a in self.asks("settled")], ["APP-N001"] * 2)

    def test_an_unreadable_description_files_nothing(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        Path(self.asks("accepted")[1]["data"]["file"]).unlink()
        self.assertIn(
            "the description of the ask A2 is not readable", self.refused("file", "A1", "A2")
        )
        self.assertEqual(self.filed(), {})

    def test_file_replaces_a_deleted_task_of_a_stopped_call(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        for ask_id in ("A1", "A2"):
            self.fail_file.write_text("epic")
            self.refused("file", ask_id)
        self.change("APP-N001", deleted=True)
        self.change("APP-N002", deleted=True)
        self.assertIn("FILED APP-N003 for A1", self.cmd("file", "A1"))
        self.assertEqual(self.filed()["APP-N003"]["epic"], self.MISC)
        # The caller can also drop the issue of a deleted task.
        self.cmd("defer", "A2")
        self.assertEqual(self.asks("open", "accepted"), [])
        self.assertEqual(len(self.filed()), 3)

    def test_a_deleted_merge_can_become_one_task_per_issue(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}), ("APP-0003", {"title": "c"}))
        self.fail_file.write_text("epic")
        self.refused("file", "A1", "A2", "A3", "--merge")
        self.assertIn("`aven delete APP-N001`", self.refused("file", "A1", "A2"))
        self.change("APP-N001", deleted=True)
        self.cmd("defer", "A3")
        self.cmd("file", "A1")
        self.cmd("file", "A2")
        self.assertEqual([a["created"] for a in self.asks("settled")[:2]], ["APP-N002", "APP-N003"])
        self.assertEqual(self.filed()["APP-N003"]["title"], "b")

    def test_a_failed_read_does_not_replace_the_unfinished_task(self):
        self.accepted(("APP-0001", {}))
        self.fail_file.write_text("epic")
        self.refused("file", "A1")
        self.fail_file.write_text("show")
        self.assertIn("FILED APP-N001 for A1", self.cmd("file", "A1"))
        self.assertEqual(list(self.filed()), ["APP-N001"])

    def test_defer_drops_the_issues_of_a_task_that_aven_does_not_show(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        self.fail_file.write_text("epic")
        self.refused("file", "A1", "A2", "--merge")
        self.forget("APP-N001")
        self.assertIn(
            "aven does not show the new task APP-N001",
            self.refused("file", "A1", "A2", "--merge"),
        )
        self.assertEqual(self.filed(), {})
        self.cmd("defer", "A1", "A2")
        self.assertEqual(self.asks("open", "accepted"), [])

    def test_file_keeps_the_epic_that_a_reviser_chose(self):
        self.accepted(("APP-0001", {}))
        self.task("APP-0200", is_epic=True)
        self.fail_file.write_text("epic")
        self.refused("file", "A1")
        self.change("APP-N001", epic="APP-0200")
        self.assertIn("epic=APP-0200", self.cmd("file", "A1"))
        self.assertEqual(self.filed()["APP-N001"]["epic"], "APP-0200")

    def test_a_second_change_of_a_missing_task_takes_the_misc_epic(self):
        self.accepted(("APP-0001", {"split": True}))
        self.forget("APP-0001")
        p = self.call("file", "A1")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("APP-0001 does not exist any more", p.stderr)
        self.assertEqual(self.filed()["APP-N001"]["epic"], self.MISC)

    def test_a_repeated_batch_files_only_the_rest(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        self.cmd("file", "A1")
        out = self.cmd("file", "A1", "A2")
        self.assertIn("kept A1, which has the task APP-N001", out)
        self.assertEqual(len(self.filed()), 2)
        self.assertEqual(self.notes().count("- Filed"), 2)

    def test_a_merge_does_not_repeat_a_filed_issue(self):
        self.accepted(("APP-0001", {}), ("APP-0002", {"title": "b"}))
        self.cmd("file", "A1")
        self.assertIn(
            "run add APP-N001 --issue A2", self.refused("file", "A1", "A2", "--merge")
        )
        self.assertEqual(len(self.filed()), 1)

    def test_a_deleted_reporter_gets_no_link(self):
        self.accepted(("APP-0001", {}))
        self.change("APP-0001", deleted=True)
        p = self.call("file", "A1")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("APP-0001 does not exist any more", p.stderr)
        self.assertEqual(self.filed()["APP-N001"]["related"], [])


class LaunchRoundsTest(Case):
    """The count of review rounds that the input of each launch carries."""

    FIX = {"ref": "APP-0001", "problem": "The title is stale.", "fix": "Retitle it."}

    def rounds(self):
        (o,) = self.launch()
        return o["rounds"]

    def answered(self):
        """A run in which APP-0001 waits for the launch of one answer."""
        self.started("APP-0001")
        self.result("APP-0001", "unconverged", rounds=3, findings=[FINDING], questions=[QUESTION])
        self.cmd("answer", "A1", "Retry")

    def test_a_launch_that_only_applies_answers_gets_one_round(self):
        self.answered()
        (o,) = self.launch()
        self.assertEqual(o["rounds"], 1)
        # The rounds of history.md go on from the earlier launch.
        self.assertEqual(o["task"]["resume"]["round"], 4)

    def test_a_fix_to_an_approved_task_gets_a_light_launch(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.assertEqual(self.aven("APP-0001")["metadata"], {"review": "1"})
        (o,) = self.launch()
        self.assertTrue(o["task"]["resume"]["light"])
        self.result("APP-0001", "error")
        (o,) = self.launch()
        self.assertTrue(o["task"]["resume"]["light"])
        self.result("APP-0001", "approved", unreviewed=True, summary="Retitled.")
        self.assertEqual(self.aven("APP-0001")["metadata"], {"review": "1"})
        self.assertEqual(
            self.aven("APP-0001")["notes"],
            [
                "Review 1 passed. s",
                "Review 1 still stands after the fixes from the reviews of other"
                " tasks. Retitled.",
            ],
        )
        # A later fix gets a light launch again.
        self.cmd("add", "APP-0002")
        self.launch()
        self.result("APP-0002", "approved", fixes=[self.FIX])
        (o,) = self.launch()
        self.assertTrue(o["task"]["resume"]["light"])

    def test_a_light_launch_keeps_the_open_proposal(self):
        self.started("APP-0001", "APP-0002")
        proposal = {"status": "", "priority": "high", "project": "", "reason": "r"}
        self.result("APP-0001", "approved", proposal=proposal)
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.launch()
        out = self.result("APP-0001", "approved", unreviewed=True, proposal=None)
        (ask,) = self.asks()
        self.assertEqual((ask["id"], ask["kind"]), ("A1", "proposal"))
        self.assertIn("ultrareview.py asks", out)
        # An unreviewed result with a proposal of its own replaces the ask.
        self.cmd("add", "APP-0002")
        self.launch()
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.launch()
        self.result(
            "APP-0001", "approved", unreviewed=True, proposal={**proposal, "priority": "low"}
        )
        (ask,) = self.asks()
        self.assertEqual(ask["data"]["priority"], "low")
        (old,) = self.asks("settled")
        self.assertEqual((old["id"], old["outcome"]), ("A1", "a later launch replaced the ask"))

    def test_a_light_launch_that_gives_up_keeps_the_open_proposal(self):
        self.started("APP-0001", "APP-0002")
        proposal = {"status": "", "priority": "high", "project": "", "reason": "r"}
        self.result("APP-0001", "approved", proposal=proposal)
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.launch()
        out = self.result("APP-0001", "unconverged", unreviewed=True, proposal=None)
        (ask,) = self.asks()
        self.assertEqual((ask["id"], ask["kind"]), ("A1", "proposal"))
        self.assertIn("ultrareview.py asks", out)
        self.assertEqual(self.states()["APP-0001"], "noted")

    def test_a_full_launch_that_gives_up_keeps_the_open_proposal(self):
        self.started("APP-0001", "APP-0002")
        proposal = {"status": "", "priority": "high", "project": "", "reason": "r"}
        self.result("APP-0001", "unconverged", proposal=proposal, findings=[FINDING])
        self.result("APP-0002", "approved", fixes=[self.FIX])
        (o,) = self.launch()
        self.assertFalse(o["task"]["resume"]["light"])
        out = self.result("APP-0001", "unconverged", unreviewed=True, proposal=None)
        (ask,) = self.asks()
        self.assertEqual((ask["id"], ask["kind"]), ("A1", "proposal"))
        self.assertIn("ultrareview.py asks", out)
        self.assertEqual(self.states()["APP-0001"], "noted")

    def test_an_error_after_the_fixes_brings_the_reviewer_back(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        (o,) = self.launch()
        self.assertTrue(o["task"]["resume"]["light"])
        # The task holds the fix, so the relaunch gets only the fix that
        # another review handed to the task during the launch.
        self.cmd("add", "APP-0002")
        self.launch()
        self.result("APP-0002", "approved", fixes=[{**self.FIX, "problem": "The title is old."}])
        self.result("APP-0001", "error", applied=True)
        (o,) = self.launch()
        self.assertFalse(o["task"]["resume"]["light"])
        self.assertEqual([x["problem"] for x in o["task"]["resume"]["fixes"]], ["The title is old."])
        self.assertEqual(o["rounds"], 2)

    def test_a_fix_after_two_errors_gets_a_reviewer(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        for _ in range(2):
            (o,) = self.launch()
            self.assertTrue(o["task"]["resume"]["light"])
            self.result("APP-0001", "error")
        self.assertEqual(self.states()["APP-0001"], "noted")
        self.cmd("add", "APP-0002")
        self.launch()
        self.result("APP-0002", "approved", fixes=[self.FIX])
        (o,) = self.launch()
        self.assertEqual(o["task"]["ref"], "APP-0001")
        self.assertFalse(o["task"]["resume"]["light"])

    def test_a_fix_during_a_launch_keeps_the_approval(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        out = self.result("APP-0001", "approved")
        self.assertIn("RESULT APP-0001 pending, for the new fixes", out)
        self.assertEqual(self.aven("APP-0001")["metadata"], {"review": "1"})
        self.assertEqual(self.aven("APP-0001")["notes"], ["Review 1 passed. s"])
        (o,) = self.launch()
        self.assertTrue(o["task"]["resume"]["light"])
        self.assertEqual(len(o["task"]["resume"]["fixes"]), 1)

    def test_a_fix_to_a_task_without_an_approval_gets_a_reviewer(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "unconverged", findings=[FINDING])
        self.result("APP-0002", "approved", fixes=[self.FIX])
        (o,) = self.launch()
        self.assertFalse(o["task"]["resume"]["light"])

    def test_another_answer_beside_a_fix_brings_the_reviewer_back(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved", issues=[{**ISSUE, "split": True}])
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.cmd("answer", "A1", "Create and review")
        self.task("APP-0003")
        self.cmd("add", "APP-0003", "--issue", "A1")
        launched = {o["task"]["ref"]: o for o in self.launch()}
        resume = launched["APP-0001"]["task"]["resume"]
        self.assertFalse(resume["light"])
        self.assertEqual((len(resume["answers"]), len(resume["fixes"])), (1, 1))

    def test_add_of_an_approved_task_with_a_fix_brings_the_reviewer_back(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved")
        self.cmd("add", "APP-0001")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        (o,) = self.launch()
        self.assertFalse(o["task"]["resume"]["light"])
        self.assertEqual(o["rounds"], 2)

    def test_a_light_launch_starts_last_and_collects_the_fixes(self):
        self.task("APP-0001", priority="urgent")
        self.task("APP-0002", priority="high")
        self.task("APP-0003")
        self.init("--limit", "1")
        self.launch()
        self.result("APP-0001", "approved")
        self.launch()
        self.result("APP-0002", "approved", fixes=[self.FIX])
        (o,) = self.launch()
        self.assertEqual(o["task"]["ref"], "APP-0003")
        self.result("APP-0003", "approved", fixes=[{**self.FIX, "problem": "The title is old."}])
        (o,) = self.launch()
        self.assertEqual(o["task"]["ref"], "APP-0001")
        self.assertEqual(
            [x["from"] for x in o["task"]["resume"]["fixes"]], ["APP-0002", "APP-0003"]
        )

    def test_a_light_launch_does_not_hold_back_a_dependent(self):
        self.task("APP-0001", priority="urgent")
        self.task("APP-0002", priority="high", depends_on=["APP-0001"])
        self.task("APP-0003", priority="low")
        self.init("--limit", "2")
        self.assertEqual(
            [o["task"]["ref"] for o in self.launch()], ["APP-0001", "APP-0003"]
        )
        self.result("APP-0003", "approved", fixes=[self.FIX])
        self.result("APP-0001", "approved")
        self.assertEqual(self.states()["APP-0001"], "pending")
        # The dependent starts first, and the light launch waits for it
        # although a slot is free.
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0002"])
        self.assertIn("(waits for APP-0002)", self.cmd("status"))
        self.result("APP-0002", "approved", fixes=[{**self.FIX, "problem": "The title is old."}])
        (o,) = self.launch()
        resume = o["task"]["resume"]
        self.assertEqual(o["task"]["ref"], "APP-0001")
        self.assertTrue(resume["light"])
        self.assertEqual([x["from"] for x in resume["fixes"]], ["APP-0003", "APP-0002"])

    def test_an_inflight_light_launch_holds_back_a_dependent(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        (o,) = self.launch()
        self.assertTrue(o["task"]["resume"]["light"])
        self.task("APP-0003", depends_on=["APP-0001"])
        self.cmd("add", "APP-0003")
        self.assertEqual(self.launch(), [])
        self.assertIn("(waits for APP-0001)", self.cmd("status"))

    def test_the_run_lists_each_fix_until_a_launch_applies_it(self):
        self.started("APP-0001", "APP-0002")
        fixes = self.run / "fixes.md"
        self.assertIn("No fix is queued.", fixes.read_text())
        self.result("APP-0001", "approved")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        entry = (
            "## APP-0001\n\n- From the review of APP-0002: The title is stale.\n"
            "  Change: Retitle it.\n"
        )
        self.assertIn(entry, fixes.read_text())
        self.launch()
        self.assertIn(entry, fixes.read_text())
        self.result("APP-0001", "approved", unreviewed=True)
        self.assertIn("No fix is queued.", fixes.read_text())

    def test_a_fix_from_another_review_gets_one_round(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "approved")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.assertEqual(self.rounds(), 1)

    def test_a_fix_before_the_first_launch_gets_the_full_count(self):
        self.started("APP-0002")
        self.task("APP-0001")
        self.cmd("add", "APP-0001")
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.assertEqual(self.state()["tasks"]["APP-0001"]["launches"], 0)
        self.assertEqual(self.rounds(), 2)

    def test_a_relaunch_after_an_error_keeps_the_count(self):
        self.answered()
        self.launch()
        self.result("APP-0001", "error")
        self.assertEqual(self.rounds(), 1)
        (o,), _ = self.launches(self.cmd("relaunch", "APP-0001"))
        self.assertEqual(o["rounds"], 1)

    def test_a_relaunch_after_an_error_keeps_the_full_count_of_an_answer(self):
        # The answer to a close that the user turned down carries the full
        # flag.
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "invalid", "evidence": "No fault.", "duplicate_of": ""},
        )
        self.cmd("answer", "A1", "Keep open")
        self.assertEqual(self.rounds(), 2)
        self.result("APP-0001", "error")
        self.assertEqual(self.states()["APP-0001"], "pending")
        self.assertEqual(self.rounds(), 2)

    def test_a_relaunch_after_an_error_keeps_the_full_count_of_add(self):
        # Add of a settled task sets the full flag of the task, and the
        # answer that the launch applies carries none.
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.cmd("defer")
        self.cmd("add", "APP-0001")
        self.assertEqual(self.rounds(), 2)
        t = self.state()["tasks"]["APP-0001"]
        self.assertTrue(t["full"])
        self.assertEqual(len(t["answers"]), 1)
        self.assertFalse(any(x.get("full") for x in t["answers"]))
        self.result("APP-0001", "error")
        self.assertEqual(self.states()["APP-0001"], "pending")
        self.assertEqual(self.rounds(), 2)

    def test_a_split_gets_the_full_count(self):
        self.started("APP-0001")
        self.result("APP-0001", "approved", issues=[{**ISSUE, "split": True}])
        self.cmd("answer", "A1", "Create and review")
        self.task("APP-0002")
        self.cmd("add", "APP-0002", "--issue", "A1")
        launched = {o["task"]["ref"]: o["rounds"] for o in self.launch()}
        self.assertEqual(launched, {"APP-0001": 2, "APP-0002": 2})

    def test_a_routed_issue_gets_the_full_count(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0002", "needs-user", questions=[QUESTION])
        self.result("APP-0001", "approved", issues=[ISSUE])
        self.cmd("answer", "A1", "Retry")
        self.cmd("answer", "A2", "Create and review")
        self.cmd("add", "APP-0002", "--issue", "A2")
        self.assertEqual(self.rounds(), 2)

    def test_a_close_that_the_user_turned_down_gets_the_full_count(self):
        self.started("APP-0001")
        self.result(
            "APP-0001",
            "close",
            close={"kind": "invalid", "evidence": "No fault.", "duplicate_of": ""},
        )
        self.cmd("answer", "A1", "Keep open")
        self.assertEqual(self.rounds(), 2)
        # The next launch after that one only applies answers.
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.cmd("answer", "A2", "Retry")
        self.assertEqual(self.rounds(), 1)

    def test_add_of_a_settled_task_gets_the_full_count(self):
        self.started("APP-0001", "APP-0002")
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.result("APP-0002", "approved", fixes=[self.FIX])
        self.cmd("defer")
        self.assertEqual(self.states()["APP-0001"], "noted")
        # The run keeps the fix, so the launch after add applies it.
        self.cmd("add", "APP-0001")
        (o,) = self.launch()
        self.assertEqual(o["task"]["resume"]["answers"], [])
        self.assertEqual(len(o["task"]["resume"]["fixes"]), 1)
        self.assertEqual(o["rounds"], 2)
        # The launch after that one only applies answers.
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.cmd("answer", "A2", "Retry")
        self.assertEqual(self.rounds(), 1)


class EndTest(Case):
    def test_a_run_ends_with_a_noted_task_and_under_pass_2(self):
        self.task("APP-0001")
        self.task("APP-0002", metadata={"review": "1"})
        self.init("--pass", "2")
        self.launch()
        # Neither task then has a count of 2, and the run holds both.
        self.result("APP-0001", "approved")
        self.result("APP-0002", "unconverged", findings=[FINDING])
        status = self.cmd("status")
        self.assertIn("ended:", status)
        objects, action = self.launches(self.cmd("next"))
        self.assertEqual(objects, [])
        self.assertIn("The run has ended", action)

    def test_a_task_that_someone_files_during_the_run_joins_it(self):
        self.started("APP-0001")
        self.task("APP-0002")
        out = self.result("APP-0001", "approved")
        self.assertIn("ultrareview.py next", out)
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0002"])


class PauseTest(Case):
    # The start of the action of each command while the run is paused.
    PAUSED = (
        "The run is paused, so `ultrareview.py next` does not start a task. When the"
        " user asks to continue the run, run `ultrareview.py resume`. Until"
        " then: "
    )

    def action(self, out):
        """The action that a command of a paused run printed, after the pause."""
        action = out[out.index("ACTION ") :].removeprefix("ACTION ").strip()
        self.assertTrue(action.startswith(self.PAUSED), action)
        rest = action.removeprefix(self.PAUSED)
        self.assertNotIn("The run is paused", rest)
        self.assertNotIn("run `ultrareview.py next`", rest.lower())
        return rest

    def test_next_starts_nothing_until_resume(self):
        self.task("APP-0001")
        self.init()
        self.assertNotIn("paused", self.cmd("status"))
        out = self.cmd("pause")
        self.assertTrue(out.startswith("paused the run\n"), out)
        self.assertTrue(self.action(out).startswith("Tell the user"), out)
        out = self.cmd("next")
        self.assertNotIn("AGENT ", out)
        self.assertTrue(self.action(out).startswith("Tell the user"), out)
        self.assertEqual(self.states(), {"APP-0001": "pending"})
        status = self.cmd("status")
        self.assertIn("\npaused: ", status)
        self.action(status)
        out = self.cmd("resume")
        self.assertTrue(out.startswith("resumed the run\nACTION Run `ultrareview.py next`"), out)
        self.assertNotIn("paused", self.cmd("status"))
        self.assertEqual([o["task"]["ref"] for o in self.launch()], ["APP-0001"])

    def test_a_paused_run_finishes_its_launches_and_its_questions(self):
        self.started("APP-0001", "APP-0002", flags=("--limit", "2"))
        self.task("APP-0003")
        self.action(self.cmd("pause"))
        out = self.result("APP-0001", "needs-user", questions=[QUESTION, QUESTION])
        self.assertTrue(self.action(out).startswith("End the turn. 1 agent runs"), out)
        # No task can start, so the last result leads to the questions.
        out = self.result("APP-0002", "approved", issues=[ISSUE])
        self.assertTrue(self.action(out).startswith("ask:"), out)
        self.assertTrue(self.action(self.cmd("asks")).startswith("Follow "))
        out = self.cmd("answer", "A1", "Retry")
        self.assertTrue(self.action(out).startswith("Record the answer"), out)
        self.action(self.cmd("answer", "A2", "Retry"))
        self.assertIn("ultrareview.py file A3", self.action(self.cmd("answer", "A3", "Create and review")))
        self.assertTrue(self.action(self.cmd("status")).startswith("File the task"))
        self.task("APP-0004")
        out = self.cmd("add", "APP-0004", "--issue", "A3")
        self.assertTrue(self.action(out).startswith("Tell the user"), out)
        out = self.cmd("set", "APP-0004", "noted", "--note", "dropped")
        self.assertTrue(self.action(out).startswith("Tell the user"), out)
        self.assertNotIn("AGENT ", self.cmd("next"))
        self.cmd("resume")
        self.assertEqual(
            [o["task"]["ref"] for o in self.launch()], ["APP-0001", "APP-0003"]
        )

    def test_defer_during_a_pause_names_the_pause(self):
        self.started("APP-0001")
        self.task("APP-0002")
        self.result("APP-0001", "needs-user", questions=[QUESTION])
        self.cmd("pause")
        self.assertTrue(self.action(self.cmd("defer")).startswith("Tell the user"))

    def test_relaunch_during_a_pause_takes_only_an_inflight_task(self):
        self.started("APP-0001", flags=("--limit", "1"))
        self.task("APP-0002")
        self.cmd("add", "APP-0002")
        self.cmd("pause")
        out = self.cmd("relaunch", "APP-0001")
        self.assertIn('review APP-0001 ', out)
        self.assertTrue(self.action(out).startswith("Start the agent"), out)
        self.assertIn("the run is paused", self.refused("relaunch", "APP-0002"))
        self.assertEqual(self.states()["APP-0002"], "pending")
        self.cmd("resume")
        self.assertIn('review APP-0002 ', self.cmd("relaunch", "APP-0002"))

    def test_a_usage_limit_during_a_pause_keeps_the_launch(self):
        # The launch started before the pause, so its agent starts again
        # after the reset. The pending task waits for the end of the pause.
        self.started("APP-0001")
        self.task("APP-0002")
        self.cmd("pause")
        out = self.stopped("APP-0001", LIMIT)
        self.assertTrue(self.action(out).startswith("Do not start an agent"), out)
        out = self.cmd("next", "--usage-reset")
        self.assertEqual(out.count("AGENT {"), 1)
        self.assertIn("review APP-0001 ", out)
        self.assertTrue(self.action(out).startswith("Start one agent"), out)

    def test_pause_and_resume_in_another_session_keep_the_relaunches(self):
        self.env[SESSION] = "first"
        self.started("APP-0001")
        self.env[SESSION] = "second"
        out = self.cmd("pause")
        self.assertTrue(self.action(out).startswith("Another session started"), out)
        self.assertTrue(self.action(self.cmd("status")).startswith("Another session started"))
        self.assertIn("\nACTION Another session started", self.cmd("resume"))
        self.assertIn("\nACTION Another session started", self.cmd("status"))

    def test_a_paused_run_ends(self):
        self.started("APP-0001")
        self.cmd("pause")
        self.assertIn("\nACTION The run has ended.", self.result("APP-0001", "approved"))
        self.assertIn("\nended:", self.cmd("status"))

    def test_resume_of_a_run_without_a_pause_changes_nothing(self):
        self.task("APP-0001")
        self.init()
        out = self.cmd("resume")
        self.assertTrue(out.startswith("the run is not paused\nACTION Run "), out)


class DiskTest(Case):
    # The start of each action while the floor is 1,000,000 GB.
    LOW = (
        r"ACTION The disk has \d+ GB free, less than the floor of 1000000 GB\. Free"
        r" space first, as the Disk rule of SKILL\.md says\. Then: "
    )

    def test_each_action_of_an_unfinished_run_names_a_low_disk(self):
        self.task("APP-0001")
        self.init("--disk-floor-gb", "1000000")
        self.assertRegex(
            self.cmd("status"), rf"\n{self.LOW}Run `ultrareview\.py next`"
        )
        self.assertRegex(self.cmd("next"), rf"\n{self.LOW}Start one agent per AGENT line")
        self.assertRegex(self.cmd("pause"), rf"\n{self.LOW}The run is paused")
        self.cmd("config", "--disk-floor-gb", "0")
        self.assertIn("\nACTION The run is paused", self.cmd("status"))
        self.assertIn("\nACTION End the turn.", self.cmd("resume"))
        # No agent of an ended run builds.
        self.cmd("config", "--disk-floor-gb", "1000000")
        out = self.result("APP-0001", "approved")
        self.assertIn("\nACTION The run has ended.", out)

    def test_the_floor_is_30_gb_by_default(self):
        self.cmd("init", "--run", str(self.run), "--project", "app")
        self.assertEqual(self.state()["config"]["diskFloorGb"], 30)
        self.cmd("config", "--limit", "3")
        self.assertEqual(self.state()["config"]["diskFloorGb"], 30)

    def test_a_run_of_an_earlier_script_uses_the_default_floor(self):
        # The state of such a run does not hold a floor.
        script = load_script()
        for free, start in (
            (30 * 2**30 - 1, "The disk has 29 GB free, less than the floor of 30 GB."),
            (30 * 2**30, ""),
        ):
            usage = mock.Mock(free=free)
            with (
                self.subTest(free=free),
                mock.patch.object(script.shutil, "disk_usage", return_value=usage),
            ):
                text = script.low_disk({})
                self.assertTrue(text.startswith(start), text)
                self.assertEqual(bool(text), bool(start), text)


class SkillChangeTest(Case):
    """A home-manager switch replaces the skill while a session runs."""

    NOTICE = "ACTION The installed aven-ultrareview skill changed"

    def setUp(self):
        super().setUp()
        self.skill = self.tmp / "skill"
        (self.skill / "scripts").mkdir(parents=True)
        for path in (SCRIPT, LOOP, LAUNCH):
            shutil.copy(path, self.skill / "scripts")
        shutil.copy(SKILL, self.skill)
        shutil.copytree(REFERENCES, self.skill / "references")
        self.script = self.skill / "scripts" / SCRIPT.name
        self.env[SESSION] = "first"

    def switch(self, name="SKILL.md"):
        """Install another version of one file of the skill."""
        with open(self.skill / name, "a") as f:
            f.write("\nAnother version.\n")

    def version(self, out):
        """The version of SKILL.md that the ACTION line of a command names."""
        self.assertEqual(out.count(self.NOTICE), 1, out)
        # After a compaction, the summary can say that the session read the
        # version although the context does not hold its text. So the
        # condition is about the text.
        found = re.search(
            r"Unless your context still holds the whole text of version (\w+) of"
            r" (\S+), read that file now\. A summary that says you read it does"
            r" not count\.",
            out,
        )
        self.assertIsNotNone(found, out)
        self.assertEqual(found[2], str(self.skill / "SKILL.md"))
        return found[1]

    def test_each_command_names_the_change_before_its_action(self):
        self.task("APP-0001")
        self.assertNotIn(self.NOTICE, self.init("--limit", "1"))
        self.assertNotIn(self.NOTICE, self.cmd("status"))
        self.switch()
        status = self.cmd("status")
        version = self.version(status)
        self.assertIn(" Then: Run `ultrareview.py next`", status)
        out = self.cmd("next")
        self.assertIn('review APP-0001 ', out)
        self.assertIn(" Then: Start one agent per AGENT line", out)
        # A compaction can drop the text that the session read after the
        # first line, so each later line repeats the instruction.
        self.assertEqual(self.version(out), version)
        paused = self.cmd("pause")
        self.assertEqual(self.version(paused), version)
        self.assertIn(" Then: The run is paused", paused)
        out = self.result("APP-0001", "approved")
        self.assertEqual(self.version(out), version)
        self.assertIn(" Then: The run has ended", out)

    def test_a_second_change_names_another_version(self):
        self.task("APP-0001")
        self.init()
        self.switch()
        version = self.version(self.cmd("status"))
        self.switch("references/questions.md")
        self.assertNotEqual(self.version(self.cmd("status")), version)

    def test_a_switch_back_to_the_loaded_version_names_that_version(self):
        # The session read the later version, so it must read the version
        # that it loaded again.
        self.task("APP-0001")
        self.init("--limit", "1")
        first = (self.skill / "SKILL.md").read_text()
        loaded = self.state()["loaded"]["first"]
        self.switch()
        self.assertNotEqual(self.version(self.cmd("status")), loaded)
        (self.skill / "SKILL.md").write_text(first)
        self.assertEqual(self.version(self.cmd("status")), loaded)
        self.launch()
        self.assertEqual(self.version(self.result("APP-0001", "approved")), loaded)
        # A new run also tells the session to read the file.
        self.task("APP-0002")
        self.assertEqual(self.version(self.init()), loaded)

    def test_a_skill_without_its_text_does_not_name_a_change(self):
        self.task("APP-0001")
        (self.skill / "SKILL.md").unlink()
        self.assertNotIn(self.NOTICE, self.init())
        self.assertNotIn(self.NOTICE, self.cmd("status"))

    def test_a_change_of_the_scripts_alone_does_not_change_the_text(self):
        self.task("APP-0001")
        self.init()
        with open(self.skill / "scripts" / LOOP.name, "a") as f:
            f.write("# Another version.\n")
        self.assertNotIn(self.NOTICE, self.cmd("status"))

    def test_a_new_session_loaded_the_installed_version(self):
        self.task("APP-0001")
        self.init()
        self.switch()
        self.env[SESSION] = "second"
        # The status command records the version, and it does not claim the
        # run. So a switch between it and the next command still shows.
        self.assertNotIn(self.NOTICE, self.cmd("status"))
        self.assertEqual(self.state()["session"], "first")
        self.switch()
        self.version(self.cmd("next"))
        # The commands of the second session do not hide the change from
        # the first one.
        self.env[SESSION] = "first"
        self.version(self.cmd("status"))

    def test_a_new_run_keeps_the_versions_of_the_earlier_run(self):
        self.task("APP-0001")
        self.init()
        self.launch()
        self.result("APP-0001", "approved")
        self.env[SESSION] = "second"
        self.assertIn("\nended:", self.cmd("status"))
        self.switch()
        self.task("APP-0002")
        self.version(self.init())

    def test_a_command_outside_a_session_does_not_name_a_change(self):
        self.task("APP-0001")
        del self.env[SESSION]
        self.init()
        self.switch()
        self.assertNotIn(self.NOTICE, self.cmd("status"))
        self.assertEqual(self.state()["loaded"], {})

    def test_a_run_of_an_earlier_script_continues(self):
        # The state of such a run does not hold a version.
        self.task("APP-0001")
        self.init()
        path = self.run / "state.json"
        state = self.state()
        del state["loaded"]
        path.write_text(json.dumps(state))
        self.assertNotIn(self.NOTICE, self.cmd("status"))
        self.switch()
        self.version(self.cmd("status"))


REF = "APP-0001"
NO_CLOSE = {"kind": "", "evidence": "", "duplicate_of": ""}
APPROVE = {
    "verdict": "approve",
    "findings": [],
    "close": NO_CLOSE,
    "issues": [],
    "fixes": [],
}
CHANGES = {**APPROVE, "verdict": "changes", "findings": [FINDING]}
NITS = {**APPROVE, "verdict": "changes", "findings": [MINOR]}
CLOSE = {
    **APPROVE,
    "verdict": "close",
    "close": {"kind": "fixed", "evidence": "Commit abc.", "duplicate_of": ""},
}
NO_PROPOSAL = {"status": "", "priority": "", "project": "", "reason": ""}


def revised(n, **fields):
    """The result of reviser n."""
    return {
        "responses": [{"finding": 1, "action": "fixed", "detail": "d"}],
        "gave_up": False,
        "summary": f"summary by reviser {n}",
        "notes": "",
        "questions": [],
        "proposal": NO_PROPOSAL,
        "issues": [],
        "fixes": [],
        **fields,
    }


def load_script():
    """The module of ultrareview.py."""
    spec = importlib.util.spec_from_file_location("ultrareview_script", SCRIPT)
    script = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(script)
    return script


class LoopTest(unittest.TestCase):
    def run_loop(self, agents, rounds=3, resume=None):
        """Run review_task() with scripted agents.

        The agents argument maps each short agent label to the result of
        that agent, in the order that the loop must yield them. Return the
        result of the loop and each call by short label.
        """
        given = {
            "run": "/run",
            "repo": "/repo",
            "base": "main",
            "rounds": rounds,
            "task": {
                "ref": REF,
                "title": "t",
                "dir": f"/run/tasks/{REF}",
                "wt": "/run/wt",
                **({"resume": resume} if resume else {}),
            },
        }

        def label(short):
            kind, _, rest = short.partition(" ")
            return f"{kind} {REF} {rest}".strip()

        scripted = {label(short): r for short, r in agents.items()}
        steps, calls = review_task(given), []
        try:
            call = next(steps)
            while True:
                calls.append(vars(call))
                self.assertIn(call.label, scripted, [c["label"] for c in calls])
                result = scripted[call.label]
                if result is not None:
                    self.assertEqual(faults(result, call.schema), [], call.label)
                call = steps.send(result)
        except StopIteration as end:
            value = end.value
        self.assertEqual([c["label"] for c in calls], list(scripted))
        return value, dict(zip(agents, calls))

    def test_a_review_without_findings_approves(self):
        result, calls = self.run_loop({"review r1": APPROVE})
        self.assertEqual(result["status"], "approved")
        self.assertEqual(result["rounds"], 1)
        self.assertEqual(result["findings"], [])
        self.assertEqual(calls["review r1"]["role"], "reviewer")

    def test_findings_go_to_a_reviser_and_then_to_a_new_reviewer(self):
        result, calls = self.run_loop(
            {"review r1": CHANGES, "revise r1": revised(1), "review r2": APPROVE}
        )
        self.assertEqual(result["status"], "approved")
        self.assertEqual(result["summary"], "summary by reviser 1")
        self.assertEqual(result["rounds"], 2)
        self.assertEqual(result["findings"], [])
        self.assertIn("1. [major] Proposed solution", calls["revise r1"]["prompt"])
        self.assertIn("## Round 1", calls["revise r1"]["prompt"])
        # Each history.md entry keeps the severity, so the file shows how
        # severity changed from round to round.
        self.assertIn("its severity in brackets", calls["revise r1"]["prompt"])
        self.assertIn("such as `1. [minor] Title`", calls["revise r1"]["prompt"])
        self.assertIn("review the whole task afresh", calls["review r2"]["prompt"])
        self.assertIn("summary by reviser 1", calls["review r2"]["prompt"])

    def test_open_questions_end_the_review_as_needs_user(self):
        result, calls = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1, questions=[QUESTION]),
                "review r2": APPROVE,
            }
        )
        self.assertEqual(result["status"], "needs-user")
        self.assertEqual(result["questions"], [QUESTION])
        self.assertIn("1. Should the client retry?", calls["review r2"]["prompt"])

    def test_an_option_that_closes_no_duplicate_names_no_surviving_task(self):
        close = {"ref": "APP-0002", "kind": "invalid", "duplicate_of": "APP-0001"}
        option = {**OVERLAP["options"][0], "closes": [close]}
        question = {**OVERLAP, "options": [option, OVERLAP["options"][1]]}
        _, calls = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1, questions=[question]),
                "review r2": APPROVE,
            }
        )
        self.assertIn(
            "Close APP-0002 (closes APP-0002 as invalid) | Keep both",
            calls["review r2"]["prompt"],
        )

    def test_the_closes_of_an_option_reach_the_result_and_the_next_agents(self):
        result, calls = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1, questions=[OVERLAP]),
                "review r2": APPROVE,
            }
        )
        self.assertEqual(result["questions"], [OVERLAP])
        self.assertIn("in the closes field of the option", calls["revise r1"]["prompt"])
        self.assertIn(
            "Close APP-0002 (closes APP-0002 as duplicate of APP-0001) | Keep both",
            calls["review r2"]["prompt"],
        )
        questions = calls["revise r1"]["schema"]["properties"]["questions"]
        option = questions["items"]["properties"]["options"]["items"]
        self.assertIn("closes", option["required"])
        kind = option["properties"]["closes"]["items"]["properties"]["kind"]
        self.assertEqual(kind["enum"], list(load_script().CLOSE_STATUS))

    def test_a_later_reviser_can_settle_a_question(self):
        result, _ = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1, questions=[QUESTION]),
                "review r2": CHANGES,
                "revise r2": revised(2),
                "review r3": APPROVE,
            }
        )
        self.assertEqual(result["status"], "approved")
        self.assertEqual(result["questions"], [])

    def test_an_upheld_close_ends_the_review(self):
        result, calls = self.run_loop(
            {"review r1": CLOSE, "challenge r1": {"upheld": True, "evidence": "e"}}
        )
        self.assertEqual(result["status"], "close")
        self.assertEqual(result["close"]["kind"], "fixed")
        self.assertIn("Commit abc.", calls["challenge r1"]["prompt"])

    def test_the_challenger_credits_the_user_only_with_decisions(self):
        # The challenger writes into the history, so it follows the same
        # rule as the reviewers and the revisers.
        _, calls = self.run_loop(
            {"review r1": CLOSE, "challenge r1": {"upheld": True, "evidence": "e"}}
        )
        self.assertIn("Credit the user only with", calls["challenge r1"]["prompt"])
        self.assertIn("Never write that the user decided", calls["challenge r1"]["prompt"])

    def test_a_refuted_close_without_findings_gets_another_round(self):
        result, calls = self.run_loop(
            {
                "review r1": CLOSE,
                "challenge r1": {"upheld": False, "evidence": "the bug still shows"},
                "review r2": APPROVE,
            }
        )
        self.assertEqual(result["status"], "approved")
        self.assertIn("the bug still shows", calls["review r2"]["prompt"])

    def test_a_wontfix_close_is_not_refuted_by_a_real_fault(self):
        # The proposal accepts that the fault is real. A challenger that
        # only reproduces the fault must not keep the task open, because
        # the user decides whether the work is worth its cost.
        wontfix = {"kind": "wontfix", "evidence": "Nobody meets it.", "duplicate_of": ""}
        result, calls = self.run_loop(
            {
                "review r1": {**CLOSE, "close": wontfix},
                "challenge r1": {"upheld": True, "evidence": "e"},
            }
        )
        self.assertEqual(result["status"], "close")
        self.assertEqual(result["close"], wontfix)
        self.assertIn(
            "a fault that reproduces does not refute the proposal",
            calls["challenge r1"]["prompt"],
        )
        kind = calls["review r1"]["schema"]["properties"]["close"]["properties"]["kind"]
        self.assertEqual(kind["enum"], ["", *load_script().CLOSE_STATUS])

    def test_the_reviewer_and_the_reviser_share_the_rule_for_a_solution(self):
        _, calls = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1),
                "review r2": CHANGES,
                "revise r2": revised(2),
                "review final": APPROVE,
            },
            rounds=2,
        )
        rule = "The best solution is the simplest one"
        self.assertIn(rule, calls["review r1"]["prompt"])
        self.assertIn(rule, calls["revise r1"]["prompt"])
        # The minimal pass at the cap applies exact fixes, so it must not
        # ask for another solution.
        simplify = "whether a simpler solution or a smaller scope"
        self.assertIn(simplify, calls["revise r1"]["prompt"])
        self.assertNotIn(simplify, calls["revise r2"]["prompt"])

    def test_the_reviewer_and_the_reviser_share_the_rule_for_the_length(self):
        _, calls = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1),
                "review r2": APPROVE,
            }
        )
        rule = "The description holds only what an implementer needs"
        self.assertIn(rule, calls["review r1"]["prompt"])
        self.assertIn(rule, calls["revise r1"]["prompt"])

    def test_the_agents_read_only_a_part_of_another_task(self):
        _, calls = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1),
                "review r2": APPROVE,
            }
        )
        for label in ("review r1", "revise r1"):
            with self.subTest(label):
                prompt = calls[label]["prompt"]
                self.assertIn("aven text get <ref> description", prompt)
                # An agent still reads its own task in full.
                self.assertIn(f"Read the task with `aven context {REF} --full`", prompt)
        self.assertNotIn("each task that it links to", calls["review r1"]["prompt"])

    def test_a_refuted_close_with_findings_goes_to_the_reviser(self):
        result, _ = self.run_loop(
            {
                "review r1": {**CLOSE, "findings": [FINDING]},
                "challenge r1": {"upheld": False, "evidence": "e"},
                "revise r1": revised(1),
                "review r2": APPROVE,
            }
        )
        self.assertEqual(result["status"], "approved")

    def test_the_cap_runs_one_bounded_review(self):
        result, calls = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1),
                "review r2": CHANGES,
                "revise r2": revised(2),
                "review final": APPROVE,
            },
            rounds=2,
        )
        self.assertEqual(result["status"], "approved")
        self.assertEqual(result["rounds"], 3)
        self.assertIn("Keep this pass minimal", calls["revise r2"]["prompt"])
        self.assertNotIn("Keep this pass minimal", calls["revise r1"]["prompt"])
        self.assertIn("This review is narrow", calls["review final"]["prompt"])

    def test_open_findings_at_the_cap_do_not_converge(self):
        result, _ = self.run_loop(
            {"review r1": CHANGES, "revise r1": revised(1), "review final": CHANGES},
            rounds=1,
        )
        self.assertEqual(result["status"], "unconverged")
        self.assertEqual(result["findings"], [FINDING])

    def test_a_round_with_only_minor_findings_settles_after_its_reviser(self):
        result, calls = self.run_loop({"review r1": NITS, "revise r1": revised(1)})
        self.assertEqual(result["status"], "approved")
        self.assertEqual(result["rounds"], 1)
        self.assertEqual(result["findings"], [])
        self.assertIn("Keep this pass minimal", calls["revise r1"]["prompt"])
        self.assertIn("1. [minor] Proposed solution", calls["revise r1"]["prompt"])

    def test_a_capped_round_with_only_minor_findings_skips_the_final_review(self):
        result, calls = self.run_loop(
            {"review r1": NITS, "revise r1": revised(1)}, rounds=1
        )
        self.assertEqual(result["status"], "approved")
        self.assertEqual(result["rounds"], 1)
        self.assertIn("Keep this pass minimal", calls["revise r1"]["prompt"])

    def test_a_minor_only_round_with_a_question_needs_the_user(self):
        result, _ = self.run_loop(
            {"review r1": NITS, "revise r1": revised(1, questions=[QUESTION])}
        )
        self.assertEqual(result["status"], "needs-user")

    def test_a_major_finding_beside_a_minor_one_buys_another_round(self):
        both = {**CHANGES, "findings": [FINDING, MINOR]}
        _, calls = self.run_loop(
            {"review r1": both, "revise r1": revised(1), "review r2": APPROVE}
        )
        self.assertNotIn("Keep this pass minimal", calls["revise r1"]["prompt"])
        self.assertIn("2. [minor] Proposed solution", calls["revise r1"]["prompt"])

    def test_minor_findings_at_the_final_review_settle_the_task(self):
        result, _ = self.run_loop(
            {"review r1": CHANGES, "revise r1": revised(1), "review final": NITS},
            rounds=1,
        )
        self.assertEqual(result["status"], "approved")
        self.assertEqual(result["rounds"], 2)
        self.assertEqual(result["findings"], [MINOR])

    def test_a_refuted_close_with_minor_findings_gets_another_round(self):
        result, calls = self.run_loop(
            {
                "review r1": {**CLOSE, "findings": [MINOR]},
                "challenge r1": {"upheld": False, "evidence": "e"},
                "revise r1": revised(1),
                "review r2": APPROVE,
            }
        )
        self.assertEqual(result["status"], "approved")
        self.assertNotIn("Keep this pass minimal", calls["revise r1"]["prompt"])

    def test_a_close_at_the_cap_needs_a_challenger(self):
        agents = {"review r1": CHANGES, "revise r1": revised(1), "review final": CLOSE}
        result, _ = self.run_loop(
            {**agents, "challenge final": {"upheld": True, "evidence": "e"}}, rounds=1
        )
        self.assertEqual(result["status"], "close")
        result, _ = self.run_loop(
            {**agents, "challenge final": {"upheld": False, "evidence": "still open"}},
            rounds=1,
        )
        self.assertEqual(result["status"], "unconverged")
        self.assertIn("still open", result["notes"])

    def test_a_refuted_duplicate_names_the_surviving_task(self):
        duplicate = {
            **CLOSE,
            "close": {
                "kind": "duplicate",
                "evidence": "Same fault.",
                "duplicate_of": "APP-0002",
            },
        }
        refuted = {"upheld": False, "evidence": "still open"}
        proposed = "reviewer proposed to close the task as duplicate of APP-0002: Same fault."
        _, calls = self.run_loop(
            {"review r1": duplicate, "challenge r1": refuted, "review r2": APPROVE}
        )
        self.assertIn(f"- A {proposed}", calls["review r2"]["prompt"])
        result, _ = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1),
                "review final": duplicate,
                "challenge final": refuted,
            },
            rounds=1,
        )
        self.assertEqual(result["status"], "unconverged")
        self.assertIn(f"The final {proposed}", result["notes"])

    def test_only_a_duplicate_names_a_surviving_task_to_its_challenger(self):
        for kind, named in (("duplicate", "duplicate of APP-0002"), ("fixed", "fixed")):
            with self.subTest(kind=kind):
                close = {"kind": kind, "evidence": "e", "duplicate_of": "APP-0002"}
                _, calls = self.run_loop(
                    {
                        "review r1": {**CLOSE, "close": close},
                        "challenge r1": {"upheld": True, "evidence": "e"},
                    }
                )
                self.assertIn(
                    f"A reviewer wants to close the task as {named}. A wrong",
                    calls["challenge r1"]["prompt"],
                )

    def test_a_close_without_its_proof_does_not_close_or_approve(self):
        unproven = {**APPROVE, "verdict": "close"}
        result, calls = self.run_loop({"review r1": unproven, "review r2": APPROVE})
        self.assertEqual(result["status"], "approved")
        self.assertIn("gave no complete proof", calls["review r2"]["prompt"])
        unnamed = {
            **APPROVE,
            "verdict": "close",
            "close": {"kind": "duplicate", "evidence": "e", "duplicate_of": ""},
        }
        result, _ = self.run_loop({"review r1": unnamed}, rounds=1)
        self.assertEqual(result["status"], "unconverged")
        result, _ = self.run_loop(
            {"review r1": CHANGES, "revise r1": revised(1), "review final": unnamed},
            rounds=1,
        )
        self.assertEqual(result["status"], "unconverged")

    def test_a_question_keeps_2_to_4_options(self):
        option = {"label": "x", "description": "d", "closes": []}
        many = {**QUESTION, "options": [option] * 6}
        one = {**QUESTION, "options": [option]}
        result, _ = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1, questions=[many, one]),
                "review r2": APPROVE,
            }
        )
        self.assertEqual([len(q["options"]) for q in result["questions"]], [4])

    def test_a_reviser_that_gives_up_ends_the_review(self):
        result, _ = self.run_loop(
            {"review r1": CHANGES, "revise r1": revised(1, gave_up=True, notes="why")}
        )
        self.assertEqual(result["status"], "unconverged")
        self.assertEqual(result["notes"], "why")
        self.assertEqual(result["findings"], [FINDING])

    def test_an_agent_that_returns_nothing_gets_one_retry(self):
        result, _ = self.run_loop({"review r1": None, "review r1 retry": APPROVE})
        self.assertEqual(result["status"], "approved")
        result, _ = self.run_loop(
            {"review r1": None, "review r1 retry": None}
        )
        self.assertEqual(result["status"], "error")
        self.assertIn("the reviewer of round 1 returned nothing", result["notes"])

    def test_a_resume_applies_the_answers_first(self):
        resume = {
            "round": 4,
            "answers": [{"question": "Should the client retry?", "answer": "Twice"}],
            "asked": ["Should the client retry?"],
            "reported": ["Docs name a removed flag"],
        }
        result, calls = self.run_loop(
            {
                "answers": revised(0, responses=[], issues=[ISSUE]),
                "review r4": CHANGES,
                "revise r4": revised(4),
                "review r5": APPROVE,
            },
            resume=resume,
        )
        self.assertEqual(result["status"], "approved")
        self.assertEqual(result["rounds"], 5)
        # An earlier launch reported the issue, so the result drops it.
        self.assertEqual(result["issues"], [])
        for short in calls:
            self.assertIn("Answer: Twice", calls[short]["prompt"])
        self.assertIn("## Answers before round 4", calls["answers"]["prompt"])
        self.assertIn("- Docs name a removed flag", calls["review r4"]["prompt"])

    def test_a_resume_with_only_fixes_applies_them_apart_from_the_answers(self):
        resume = {
            "round": 3,
            "answers": [],
            "fixes": [{"from": "APP-0002", "problem": "The title is stale.", "fix": "Retitle it."}],
            "asked": [],
            "reported": [],
        }
        result, calls = self.run_loop(
            {"answers": revised(0, responses=[]), "review r3": APPROVE},
            resume=resume,
        )
        self.assertEqual(result["status"], "approved")
        prompt = calls["answers"]["prompt"]
        self.assertIn("From the review of APP-0002: The title is stale.", prompt)
        self.assertIn("Change: Retitle it.", prompt)
        self.assertIn("These fixes are not decisions of the user.", prompt)
        self.assertNotIn("The user answered these questions", prompt)
        self.assertNotIn("the answers of the user to one", prompt)
        self.assertIn("Never write that the user decided", calls["review r3"]["prompt"])
        # An answer that a launch applied leaves the answers of later
        # launches, and an answer that names a new task does not leave a
        # note.
        # So the history that lists it also backs a credit to the user.
        self.assertIn(
            f"the answers of the user that the `## Answers before round` sections"
            f" of /run/tasks/{REF}/history.md list",
            calls["review r3"]["prompt"],
        )
        self.assertIn("carry each fix that holds.", prompt)

    # The resume of a light launch.
    LIGHT = {
        "round": 3,
        "answers": [],
        "fixes": [{"from": "APP-0002", "problem": "The title is stale.", "fix": "Retitle it."}],
        "asked": [],
        "reported": [],
        "light": True,
    }

    def test_a_light_launch_settles_without_a_reviewer(self):
        result, calls = self.run_loop(
            {"answers": revised(0, responses=[], needs_review=False)}, resume=self.LIGHT
        )
        self.assertEqual(result["status"], "approved")
        self.assertTrue(result["unreviewed"])
        self.assertEqual(result["rounds"], 2)
        call = calls["answers"]
        self.assertIn("A review already approved this task", call["prompt"])
        # A reviser that finds the fixes in the task judges them too.
        self.assertIn("judge the effect of all the listed fixes", call["prompt"])
        self.assertIn(
            "Include each fix that an earlier agent with your assignment already wrote",
            call["prompt"],
        )
        self.assertIn("make one change that settles all of them", call["prompt"])
        self.assertIn("/run/fixes.md", call["prompt"])
        self.assertIn("needs_review", call["schema"]["properties"])
        self.assertEqual(sorted(call["schema"]["required"]), sorted(call["schema"]["properties"]))

    def test_each_prompt_reads_only_the_queued_fixes_of_one_task(self):
        def fix(name):
            return {"from": "APP-0009", "problem": f"{name} is stale.", "fix": f"Edit {name}."}

        # APP-00010 starts with the ref of another task.
        queued = {"APP-0001": ["Title", "Scope"], "APP-0002": [], "APP-00010": ["Link"]}
        tasks = {ref: {"answers": [fix(n) for n in names]} for ref, names in queued.items()}
        sections = {
            ref: "".join(
                f"- From the review of APP-0009: {n} is stale.\n  Change: Edit {n}.\n"
                for n in names
            )
            for ref, names in queued.items()
        }
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        fixes = Path(tmp.name) / "fixes.md"
        fixes.write_text(load_script().fixes_text({"tasks": tasks}))
        _, calls = self.run_loop(
            {
                "answers": revised(0, responses=[]),
                "review r3": CHANGES,
                "revise r3": revised(1),
                "review r4": APPROVE,
            },
            resume={**self.LIGHT, "light": False},
        )
        for label in ("answers", "review r3", "revise r3"):
            prompt = calls[label]["prompt"]
            # The command is the only text that names the file.
            self.assertEqual(prompt.count("fixes.md"), 1, label)
            (command,) = re.findall(r"`(awk [^`]* /run/fixes\.md)`", prompt)
            for ref, section in sections.items():
                with self.subTest(label=label, ref=ref):
                    done = subprocess.run(
                        command.replace("<ref>", ref).replace("/run/fixes.md", str(fixes)),
                        shell=True,
                        capture_output=True,
                        text=True,
                        check=True,
                    )
                    self.assertEqual(done.stderr, "")
                    expected = f"## {ref}\n\n{section}" if section else ""
                    self.assertEqual(done.stdout.strip(), expected.strip())

    def test_a_light_launch_with_a_question_needs_the_user(self):
        result, _ = self.run_loop(
            {"answers": revised(0, responses=[], needs_review=False, questions=[QUESTION])},
            resume=self.LIGHT,
        )
        self.assertEqual(result["status"], "needs-user")

    def test_a_launch_whose_first_reviser_gives_up_ends_without_a_reviewer(self):
        answers = {"answers": revised(0, responses=[], needs_review=False, gave_up=True)}
        for light in (True, False):
            with self.subTest(light=light):
                result, calls = self.run_loop(
                    answers, resume={**self.LIGHT, "light": light}
                )
                self.assertEqual(result["status"], "unconverged")
                self.assertTrue(result["unreviewed"])
                self.assertEqual(list(calls), ["answers"])

    def test_a_launch_whose_later_reviser_gives_up_had_a_reviewer(self):
        result, _ = self.run_loop(
            {
                "answers": revised(0, responses=[]),
                "review r3": CHANGES,
                "revise r3": revised(1, gave_up=True),
            },
            resume={**self.LIGHT, "light": False},
        )
        self.assertEqual(result["status"], "unconverged")
        self.assertNotIn("unreviewed", result)

    def test_a_light_launch_whose_fix_changes_the_work_gets_a_reviewer(self):
        result, _ = self.run_loop(
            {"answers": revised(0, responses=[], needs_review=True), "review r3": APPROVE},
            resume=self.LIGHT,
        )
        self.assertEqual(result["status"], "approved")
        self.assertNotIn("unreviewed", result)
        self.assertEqual(result["rounds"], 3)

    def test_an_error_says_whether_the_task_holds_the_answers(self):
        result, _ = self.run_loop(
            {
                "answers": revised(0, responses=[], needs_review=True),
                "review r3": None,
                "review r3 retry": None,
            },
            resume=self.LIGHT,
        )
        self.assertEqual(result["status"], "error")
        self.assertTrue(result["applied"])
        result, _ = self.run_loop(
            {"answers": None, "answers retry": None}, resume=self.LIGHT
        )
        self.assertEqual(result["status"], "error")
        self.assertFalse(result["applied"])

    def test_an_error_keeps_what_the_finished_agents_returned(self):
        fix = {"ref": "APP-0002", "problem": "p", "fix": "f"}
        result, _ = self.run_loop(
            {
                "review r1": {**CHANGES, "issues": [ISSUE], "fixes": [fix]},
                "revise r1": revised(1, questions=[QUESTION]),
                "review r2": None,
                "review r2 retry": None,
            }
        )
        self.assertEqual((result["status"], result["rounds"]), ("error", 2))
        self.assertEqual(result["questions"], [QUESTION])
        self.assertEqual(result["issues"], [ISSUE])
        self.assertEqual(result["fixes"], [fix])

    def test_a_launch_that_is_not_light_does_not_offer_to_skip_the_review(self):
        _, calls = self.run_loop(
            {"answers": revised(0, responses=[]), "review r3": APPROVE},
            resume={**self.LIGHT, "light": False},
        )
        self.assertNotIn("needs_review", calls["answers"]["prompt"])
        self.assertNotIn("needs_review", calls["answers"]["schema"]["properties"])

    def test_a_resume_credits_the_orchestrator_with_its_answers(self):
        resume = {
            "round": 2,
            "answers": [],
            "orchestrated": [
                {"question": "Should the client retry?", "answer": "Twice", "reason": "The user said so."}
            ],
            "fixes": [],
            "asked": ["Should the client retry?"],
            "reported": [],
        }
        result, calls = self.run_loop(
            {"answers": revised(0, responses=[]), "review r2": APPROVE},
            resume=resume,
        )
        self.assertEqual(result["status"], "approved")
        prompt = calls["answers"]["prompt"]
        self.assertIn("You apply the answers of the orchestrator to one tracked task.", prompt)
        self.assertIn("The orchestrator answered these questions of an earlier launch", prompt)
        self.assertIn("Reason: The user said so.", prompt)
        self.assertNotIn("The user answered these questions", prompt)
        self.assertIn("### Answers of the orchestrator", prompt)
        self.assertIn("an answer of the orchestrator", calls["review r2"]["prompt"])
        self.assertIn('"Orchestrator answer:"', calls["review r2"]["prompt"])

    def test_a_resume_lists_the_answers_and_the_fixes_apart(self):
        resume = {
            "round": 2,
            "answers": [{"question": "Should the client retry?", "answer": "Twice"}],
            "fixes": [{"from": "APP-0002", "problem": "The title is stale.", "fix": "Retitle it."}],
            "asked": ["Should the client retry?"],
            "reported": [],
        }
        _, calls = self.run_loop(
            {"answers": revised(0, responses=[]), "review r2": APPROVE},
            resume=resume,
        )
        prompt = calls["answers"]["prompt"]
        self.assertIn(
            "You apply the answers of the user and the fixes that the reviews of"
            " other tasks found to one tracked task.",
            prompt,
        )
        answers, _, fixes = prompt.partition("The reviews of other tasks found these faults")
        self.assertIn("Answer: Twice", answers)
        self.assertNotIn("Retitle it.", answers)
        self.assertIn("Change: Retitle it.", fixes)
        self.assertNotIn("Answer: Twice", fixes)

    def test_the_cap_counts_from_the_first_round_of_the_launch(self):
        _, calls = self.run_loop(
            {
                "review r4": CHANGES,
                "revise r4": revised(4),
                "review r5": CHANGES,
                "revise r5": revised(5),
                "review final": APPROVE,
            },
            rounds=2,
            resume={"round": 4, "answers": [], "asked": [], "reported": []},
        )
        self.assertNotIn("Keep this pass minimal", calls["revise r4"]["prompt"])
        self.assertIn("Keep this pass minimal", calls["revise r5"]["prompt"])

    def test_the_issues_of_every_agent_reach_the_result_one_time(self):
        other = {**ISSUE, "title": "Second issue", "split": True}
        result, _ = self.run_loop(
            {
                "review r1": {**CHANGES, "issues": [ISSUE]},
                "revise r1": revised(1, issues=[other, {**ISSUE, "title": ISSUE["title"].upper()}]),
                "review r2": APPROVE,
            }
        )
        self.assertEqual(result["issues"], [ISSUE, other])

    def test_the_fixes_to_other_tasks_reach_the_result_one_time(self):
        fix = {"ref": "APP-0002", "problem": "The title names the fix.", "fix": "Retitle it."}
        own = {"ref": "app-0001", "problem": "p", "fix": "f"}
        result, calls = self.run_loop(
            {
                "review r1": {**CHANGES, "fixes": [fix, own]},
                "revise r1": revised(1, fixes=[fix]),
                "review r2": APPROVE,
            }
        )
        self.assertEqual(result["fixes"], [fix])
        self.assertIn("Faults in other tasks", calls["review r1"]["prompt"])

    def test_a_proposal_reaches_the_result_and_the_next_reviewer(self):
        proposal = {"status": "", "priority": "high", "project": "", "reason": "r"}
        result, calls = self.run_loop(
            {
                "review r1": CHANGES,
                "revise r1": revised(1, proposal=proposal),
                "review r2": CHANGES,
                "revise r2": revised(2),
                "review r3": APPROVE,
            }
        )
        self.assertEqual(result["proposal"], proposal)
        self.assertIn('"priority": "high"', calls["review r2"]["prompt"])

    def test_each_agent_has_a_role(self):
        _, calls = self.run_loop(
            {
                "review r1": CLOSE,
                "challenge r1": {"upheld": False, "evidence": "e"},
                "review r2": CHANGES,
                "revise r2": revised(2),
                "review r3": APPROVE,
            }
        )
        # The challenger runs on the model of the reviewer role.
        self.assertEqual(calls["review r1"]["role"], "reviewer")
        self.assertEqual(calls["challenge r1"]["role"], "reviewer")
        self.assertEqual(calls["revise r2"]["role"], "reviser")

    def test_no_prompt_states_the_cap(self):
        _, calls = self.run_loop(
            {"review r1": CHANGES, "revise r1": revised(1), "review r2": APPROVE},
            rounds=37,
        )
        for call in calls.values():
            self.assertNotIn("37", call["prompt"])
            self.assertNotIn("last round", call["prompt"])

    def test_the_prompts_name_the_worktree(self):
        _, calls = self.run_loop({"review r1": APPROVE})
        self.assertIn("/run/wt is a throwaway checkout of main", calls["review r1"]["prompt"])

    def test_every_agent_learns_where_past_calls_are(self):
        # Without the path of the database, agents search the filesystem
        # for it or scan every saved transcript.
        resume = {"round": 2, "answers": [{"question": "q", "answer": "a"}]}
        _, calls = self.run_loop(
            {
                "answers": revised(0, responses=[]),
                "review r2": CLOSE,
                "challenge r2": {"upheld": False, "evidence": "e"},
                "review r3": CHANGES,
                "revise r3": revised(3),
                "review r4": APPROVE,
            },
            resume=resume,
        )
        self.assertEqual(
            set(calls),
            {"answers", "review r2", "challenge r2", "review r3", "revise r3", "review r4"},
        )
        for label, call in calls.items():
            with self.subTest(label):
                for text in (
                    "`$XDG_STATE_HOME/claude-audit/audit.db` with `sqlite3 -readonly`",
                    "Read a transcript only for text that the database does not hold",
                    "`~/.claude/projects/<project>/<session_id>*`",
                ):
                    self.assertIn(text, call["prompt"])

    def test_every_schema_requires_each_of_its_properties(self):
        _, calls = self.run_loop(
            {
                "review r1": CLOSE,
                "challenge r1": {"upheld": False, "evidence": "e"},
                "review r2": CHANGES,
                "revise r2": revised(2),
                "review r3": APPROVE,
            }
        )
        for call in calls.values():
            schema = call["schema"]
            self.assertEqual(schema["type"], "object")
            self.assertEqual(sorted(schema["required"]), sorted(schema["properties"]))

    def test_each_issue_names_a_type_that_the_script_accepts(self):
        script = load_script()
        _, calls = self.run_loop({"review r1": APPROVE})
        issue = calls["review r1"]["schema"]["properties"]["issues"]["items"]
        self.assertEqual(issue["properties"]["type"]["enum"], list(script.TYPES))
        self.assertNotIn("Conventional Commits subject", issue["properties"]["title"]["description"])

    def test_an_agent_repairs_a_question_that_the_user_cannot_answer(self):
        # AskUserQuestion shows the text and the labels, and the answer
        # command closes the tasks that an option names.
        _, calls = self.run_loop({"review r1": NITS, "revise r1": revised(1)})
        schema = calls["revise r1"]["schema"]
        option = QUESTION["options"][0]
        close = {"ref": "APP-0002", "kind": "gone", "duplicate_of": ""}
        for question in (
            {**QUESTION, "question": ""},
            {**QUESTION, "options": [{**option, "label": " "}]},
            {**QUESTION, "options": [{**option, "closes": [close]}]},
            {**QUESTION, "options": [{**option, "closes": [{**close, "ref": "", "kind": "fixed"}]}]},
        ):
            with self.subTest(question=question):
                self.assertEqual(len(faults(revised(1, questions=[question]), schema)), 1)


def reference(name):
    """The text of one file of the references directory."""
    return (REFERENCES / name).read_text()


class SkillTest(unittest.TestCase):
    """SKILL.md, its reference files, and the scripts agree."""

    def test_the_skill_survives_a_compaction(self):
        self.assertLessEqual(len(SKILL.read_bytes()), SKILL_BYTES)

    def test_the_skill_and_the_script_name_the_reference_files(self):
        files = {path.name for path in REFERENCES.iterdir()}
        listed = set(re.findall(r"^\| `([a-z-]+\.md)` \|", SKILL.read_text(), re.M))
        self.assertEqual(listed, files)
        named = set(re.findall(r"reference\('([^']+)'\)", SCRIPT.read_text()))
        self.assertTrue(named)
        self.assertLessEqual(named, files)

    def commands(self):
        p = subprocess.run(
            script_command(SCRIPT, "--help"),
            capture_output=True,
            text=True,
            check=True,
        )
        return re.search(r"\{([a-z,]+)\}", p.stdout).group(1).split(",")

    def test_the_skill_names_each_command(self):
        skill = SKILL.read_text()
        for command in self.commands():
            with self.subTest(command):
                self.assertRegex(skill, rf"`(ultrareview\.py )?{command}\b")

    def test_each_command_that_an_action_names_exists(self):
        named = set(re.findall(r"ultrareview\.py ([a-z]+)", SCRIPT.read_text()))
        named |= set(re.findall(r"`ultrareview\.py ([a-z]+)", LOOP.read_text()))
        for path in (SKILL, *REFERENCES.iterdir()):
            named |= set(re.findall(r"ultrareview\.py ([a-z]+)", path.read_text()))
        self.assertLessEqual(named, set(self.commands()))

    def test_text_names_the_agent_type_and_no_workflow(self):
        # The agents run through the Agent tool. The Workflow tool relays
        # the messages of the user to its agents, so its rules must not
        # return with an edit.
        for file in (SKILL, *sorted(REFERENCES.iterdir()), LOOP, LAUNCH, SCRIPT):
            with self.subTest(file.name):
                self.assertNotIn("Workflow", file.read_text())
        self.assertIn(f"`{AGENT_TYPE}`", SKILL.read_text())

    def test_questions_file_names_the_openings_of_the_notes(self):
        questions = reference("questions.md")
        for opening in (DECISION, ORCHESTRATOR):
            with self.subTest(opening):
                self.assertIn(opening, questions)

    def test_the_skill_and_the_script_cap_a_launch_at_2_rounds(self):
        script = re.search(
            r'"--rounds", type=positive, default=(\d+)', SCRIPT.read_text()
        ).group(1)
        skill = re.search(
            r"caps each launch at (\d+) review rounds", SKILL.read_text()
        ).group(1)
        self.assertEqual((script, skill), ("2", "2"))

    def test_resume_file_tells_how_to_check_a_usage_limit(self):
        resume = " ".join(reference("resume.md").split())
        self.assertIn("## Usage limits", resume)
        self.assertIn("run `ultrareview.py next --usage-reset`", resume)
        self.assertIn("the model that the `usage limit` line names", resume)

    def test_resume_file_tells_how_to_go_on_after_an_expired_login(self):
        resume = " ".join(reference("resume.md").split())
        self.assertIn("## Expired login", resume)
        self.assertIn("Ask the user to run `/login`", resume)
        self.assertIn("run `ultrareview.py next --signed-in`", resume)

    def test_resume_file_tells_how_to_continue_an_interrupted_run(self):
        resume = " ".join(reference("resume.md").split())
        self.assertIn("run `ultrareview.py step <ref>` for each inflight task", resume)

    def test_every_action_line_comes_from_print_action(self):
        # print_action names the pause of the run, so a line that another
        # function prints tells the caller to go on during a pause.
        self.assertEqual(len(re.findall(r'"ACTION', SCRIPT.read_text())), 1)

    def test_rules_keep_the_old_title_form_of_existing_tasks(self):
        # Tasks filed before plain titles keep their Conventional Commits
        # titles and do not carry a type label. rules.md must exempt them, or
        # every review reports their titles and the reviser retitles and
        # relabels them.
        setup = " ".join(reference("setup.md").split())
        self.assertIn(
            "a task with a Conventional Commits title and no type label"
            " keeps its old form",
            setup,
        )
        self.assertIn(
            "Reviewers do not report its title or its missing type label as a"
            " finding, and revisers do not retitle or relabel it.",
            setup,
        )

    def test_setup_loads_the_past_calls_before_the_first_agent(self):
        # The assignments send each agent to the database, which holds only
        # the calls up to the last run of claude-audit.
        setup = " ".join(reference("setup.md").split())
        self.assertIn(
            "Run `claude-audit` in a Bash call with `run_in_background: true`, and"
            " wait for its completion notification before the first"
            " `ultrareview.py next`.",
            setup,
        )

    def test_the_skill_tells_the_orchestrator_to_take_each_action(self):
        skill = SKILL.read_text()
        self.assertIn("`ACTION`", skill)
        self.assertIn("AskUserQuestion", reference("questions.md"))
        self.assertIn("disable-model-invocation: true", skill)


if __name__ == "__main__":
    main(sys.modules[__name__])

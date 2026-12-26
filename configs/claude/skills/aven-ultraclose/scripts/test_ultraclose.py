#!/usr/bin/env python3
"""Tests for ultraclose.py and close-task.js.

The tests also check SKILL.md and its reference files against the
scripts. SKILL.md tells the orchestrator to take the action that a
command and a Workflow result give, and the references directory holds
each file that such an action names. SKILL.md also has the orchestrator
run next after each set command that can let a task start.

Run with: python3 test_ultraclose.py, which runs the tests in 4
processes at the same time. The commands python3 test_ultraclose.py
<Class.test>... and python3 -m unittest test_ultraclose run tests one
after another in one process. The close-task.js tests run the script
under Node, and they skip when node is not on PATH.
"""

import ast
import atexit
import fcntl
import hashlib
import importlib.util
import itertools
import json
import os
import re
import shlex
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from collections import deque
from contextlib import contextmanager, suppress
from pathlib import Path
from unittest import mock

SCRIPT = Path(__file__).with_name("ultraclose.py")
WORKFLOW = Path(__file__).with_name("close-task.js")
SKILL = Path(__file__).parent.with_name("SKILL.md")
REFERENCES = SKILL.with_name("references")
# Claude Code keeps the first 5,000 tokens of a skill through a
# compaction. A token of this prose takes more than 3.2 bytes, so a
# SKILL.md of at most this many bytes survives whole.
SKILL_BYTES = 16_000
NODE = shutil.which("node")
# The tests load ultraclose.py as a module, and Python must not leave the
# compiled module beside the script.
sys.dont_write_bytecode = True


def load_script():
    """Load ultraclose.py as a module.

    Most tests run the script as a command. A test loads the module for
    a function whose result no command prints alone.
    """
    spec = importlib.util.spec_from_file_location("ultraclose_script", SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module
DEFAULT_SHARED = [
    "*_test.*",
    "*/test_*",
    "*.test.*",
    "*.spec.*",
    "*/tests/*",
    "*/testdata/*",
    "*/__tests__/*",
]


# The environment variable in which Claude Code names the session of each
# command that it runs.
SESSION = "CLAUDE_CODE_SESSION_ID"
# The variables that keep the git files of the developer and of the
# machine from the git commands of a test, with their values.
#
# With GIT_CONFIG_NOSYSTEM set to 1, git skips the system config. git
# reads the file that GIT_CONFIG_GLOBAL names as the global config. It
# then reads neither the .gitconfig file of the home directory nor the
# config file of the XDG directory. The null device holds no key.
#
# git reads a global ignore file and a global attributes file for every
# repository. The core.excludesFile key and the core.attributesFile key
# of the config name those files, and the empty global config sets
# neither key. git then looks for the files `git/ignore` and
# `git/attributes` in the directory that XDG_CONFIG_HOME names. It looks
# in the .config directory of the home directory only when the variable
# is unset or empty. With the variable set to the null device, git finds
# neither file, because no file exists below the null device.
#
# git also reads a system attributes file for every repository, such as
# /etc/gitattributes. GIT_CONFIG_NOSYSTEM does not stop that read. With
# GIT_ATTR_NOSYSTEM set to 1, git skips the system attributes file.
ISOLATION = {
    "GIT_CONFIG_NOSYSTEM": "1",
    "GIT_CONFIG_GLOBAL": os.devnull,
    "XDG_CONFIG_HOME": os.devnull,
    "GIT_ATTR_NOSYSTEM": "1",
}
# The variable that names the directory in which ultraclose.py records
# the run of each repository.
RUNS_DIR = "DOTFILES_SKILL_RUNS_DIR"
# The directory of RUNS_DIR in the environment of each test. Each test
# repository has a path of its own, so each has a record of its own
# there. The tests do not read the records of the developer. The work
# clones and the task worktrees lie in RUNS, and git prints the real path
# of a worktree. A temporary directory can sit behind a symbolic link, so
# RUNS is a real path, and the output of a command names each worktree as
# git does.
RUNS = os.path.realpath(tempfile.mkdtemp(prefix="ultraclose-runs-"))
atexit.register(shutil.rmtree, RUNS, ignore_errors=True)


def clean_env():
    """The environment of a test, without the git files of the developer.

    The environment drops each GIT_* variable of the process, such as the
    variables of a calling git hook, and it sets the variables of
    ISOLATION. So each git command of a test reads only the config, the
    ignore files, and the attributes files of the repository that it acts
    on. A test can name a global config of its own in the environment, as
    with_identity() does. Every other program of a test that reads
    XDG_CONFIG_HOME does not find a config file either. The environment
    names RUNS as the directory of the records of the runs.

    The environment also names no Claude Code session. So each command of
    a test runs outside a session, unless the test names one with
    in_session().
    """
    kept = {
        k: v for k, v in os.environ.items() if not k.startswith("GIT_") and k != SESSION
    }
    return {**kept, **ISOLATION, RUNS_DIR: RUNS}


def in_session(env, session):
    """The environment of a command that the given Claude Code session runs.

    A session of None stands for a command that runs outside a session.
    """
    return {**env, SESSION: session} if session else env


def finished(*args, cwd, env, script=SCRIPT):
    """Run one ultraclose.py command that must pass, and return its process."""
    return subprocess.run(
        [sys.executable, str(script), *args],
        cwd=cwd,
        env=env,
        check=True,
        capture_output=True,
        text=True,
    )


def ultraclose(*args, cwd, env, script=SCRIPT):
    """Run one ultraclose.py command and return its standard output."""
    return finished(*args, cwd=cwd, env=env, script=script).stdout


def refused(*args, cwd, env, script=SCRIPT, timeout=None):
    """Run one ultraclose.py command that must fail, and return its message.

    A timeout in seconds stops a command that keeps running, such as a
    watch command that does not refuse its flags.
    """
    p = subprocess.run(
        [sys.executable, str(script), *args],
        cwd=cwd,
        env=env,
        check=False,
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    if not p.returncode:
        raise AssertionError(f"ultraclose.py {' '.join(args)} passed:\n{p.stdout}")
    return p.stderr


# The script that stands in for aven. The AVEN_ANSWERS directory holds the
# answers that a test recorded. The dep list command prints the
# dependencies of its task, and it reports no dependency for a task without
# an answer. It fails for a ref that starts with NOPE, as aven fails for a
# ref that it does not know. The list command ignores its filters. It
# prints the recorded tasks and saves its arguments, one per line. The
# show command prints the recorded task of its ref, or an open task
# without a label when the test recorded none. It fails for a ref that
# starts with NOPE. It adds the ref of each task that it prints to the
# file show.args, one per line. Before it prints the task of a ref, it
# runs the shell script REF.show.sh when the test wrote one. The script
# stands in for a change that another session makes while a command asks
# aven about a task. The label list command prints the
# recorded labels, or no label when the test recorded none. The
# edit command fails while the AVEN_ANSWERS directory holds the file
# edit.fails. The edit command of one task also fails while that
# directory holds the file REF.edit.fails, where REF is the ref of the
# task. Otherwise the command adds its arguments to the file edit.args,
# as one line. The note command fails while the directory holds the
# file note.fails. Otherwise it saves the text of its standard input in
# the notes directory, in a file whose name holds the count of the
# earlier notes and the ref of the task. The add command saves the text of
# its standard input as REF.description, and it prints the ref of the new
# task. The refs are APP-N001, APP-N002, and so on. The add, epic add,
# related add, and label create commands add their arguments to the file
# filing.args, as one line. The epic add and related add commands fail
# while the directory holds the file epic.fails or related.fails. Every
# other command prints one word.
AVEN_STUB = """\
#!/bin/sh
case "$1 $2" in
"dep list")
    case $3 in
    NOPE-*)
        echo "Error: error unknown-ref input=$3" >&2
        exit 1
        ;;
    esac
    answer="$AVEN_ANSWERS/$3.deps.json"
    if [ -e "$answer" ]; then
        cat "$answer"
    else
        echo '{"depends_on": [], "blocks": []}'
    fi
    ;;
"list "*)
    printf '%s\\n' "$@" >"$AVEN_ANSWERS/list.args"
    cat "$AVEN_ANSWERS/list.json"
    ;;
"show "*)
    case $2 in
    NOPE-*)
        echo "Error: error unknown-ref input=$2" >&2
        exit 1
        ;;
    esac
    echo "$2" >>"$AVEN_ANSWERS/show.args"
    if [ -e "$AVEN_ANSWERS/$2.show.sh" ]; then
        sh "$AVEN_ANSWERS/$2.show.sh"
    fi
    answer="$AVEN_ANSWERS/$2.show.json"
    if [ -e "$answer" ]; then
        cat "$answer"
    else
        printf '{"ref": "%s", "project": "app", "status": "todo", "priority": "none", "labels": [], "deleted": false, "is_epic": false}' "$2"
    fi
    ;;
"label list")
    if [ -e "$AVEN_ANSWERS/labels.json" ]; then
        cat "$AVEN_ANSWERS/labels.json"
    else
        echo '[]'
    fi
    ;;
"edit "*)
    if [ -e "$AVEN_ANSWERS/edit.fails" ] || [ -e "$AVEN_ANSWERS/$2.edit.fails" ]; then
        echo "Error: the database is locked" >&2
        exit 1
    fi
    shift
    echo "$*" >>"$AVEN_ANSWERS/edit.args"
    echo stub
    ;;
"note "*)
    if [ -e "$AVEN_ANSWERS/note.fails" ]; then
        echo "Error: the database is locked" >&2
        exit 1
    fi
    if [ "$3" != --stdin ]; then
        echo "Error: the stub reads a note from --stdin" >&2
        exit 1
    fi
    mkdir -p "$AVEN_ANSWERS/notes"
    cat >"$AVEN_ANSWERS/notes/$(ls "$AVEN_ANSWERS/notes" | wc -l).$2"
    echo stub
    ;;
"add "*)
    n=$(ls "$AVEN_ANSWERS" | grep -c '[.]description$')
    ref=$(printf 'APP-N%03d' $((n + 1)))
    cat >"$AVEN_ANSWERS/$ref.description"
    echo "$*" >>"$AVEN_ANSWERS/filing.args"
    echo "created $ref ref=${ref#APP-} project=app status=inbox"
    ;;
"epic add" | "related add" | "label create")
    if [ -e "$AVEN_ANSWERS/$1.fails" ]; then
        echo "Error: the database is locked" >&2
        exit 1
    fi
    echo "$*" >>"$AVEN_ANSWERS/filing.args"
    ;;
*) echo stub ;;
esac
"""


def stub_aven(tmp, env):
    """Put the stub for aven first on the PATH of an environment.

    The triage command and each task start call aven, and a test must not
    read the tasks of the user. The AVEN_ANSWERS variable of the
    environment names the directory of the recorded answers.
    """
    bin_dir, answers = Path(tmp, "bin"), Path(tmp, "aven")
    bin_dir.mkdir()
    answers.mkdir()
    aven = bin_dir / "aven"
    aven.write_text(AVEN_STUB)
    aven.chmod(0o755)
    env["PATH"] = f"{bin_dir}{os.pathsep}{env['PATH']}"
    env["AVEN_ANSWERS"] = str(answers)


def aven_dependencies(env, ref, unresolved=(), resolved=(), blocks=()):
    """Record the answer of the aven stub for the dependencies of one task.

    The task depends on each unresolved ref and on each resolved ref, and
    it blocks each blocks ref. The answer has the fields that
    `aven dep list --json` prints.
    """

    def entry(other, is_open):
        return {
            "ref": other,
            "title": "t",
            "status": "todo" if is_open else "done",
            "priority": "none",
            "deleted": False,
            "unresolved": is_open,
        }

    answer = {
        "depends_on_open": len(unresolved),
        "depends_on_total": len(unresolved) + len(resolved),
        "blocks_open": len(blocks),
        "blocks_total": len(blocks),
        "depends_on": [entry(r, True) for r in unresolved]
        + [entry(r, False) for r in resolved],
        "blocks": [entry(r, True) for r in blocks],
    }
    Path(env["AVEN_ANSWERS"], f"{ref}.deps.json").write_text(json.dumps(answer))


def aven_edits(env):
    """The arguments of each edit command that the aven stub ran.

    Each text of the result holds the arguments of one command.
    """
    record = Path(env["AVEN_ANSWERS"], "edit.args")
    return record.read_text().splitlines() if record.exists() else []


def aven_notes(env):
    """Each note that the aven stub saved, in the order of the commands.

    Each entry holds the ref of the task and the text of the note.
    """
    saved = Path(env["AVEN_ANSWERS"], "notes")
    if not saved.is_dir():
        return []
    files = sorted(saved.iterdir(), key=lambda f: int(f.name.split(".")[0]))
    return [(f.name.split(".", 1)[1], f.read_text()) for f in files]


def aven_listed_tasks(env, *tasks):
    """Record the tasks that the aven stub lists.

    Each task holds at least a ref. The other fields default to those of
    an open task that is not an epic, under the names that
    `aven list --json` prints.
    """
    plain = {
        "title": "t",
        "status": "todo",
        "priority": "none",
        "labels": [],
        "deleted": False,
        "is_epic": False,
    }
    rows = [{**plain, **task} for task in tasks]
    Path(env["AVEN_ANSWERS"], "list.json").write_text(json.dumps(rows))


def aven_shown_task(env, ref, **fields):
    """Record the task that the show command of the aven stub prints for a ref.

    The fields default to those of an open task without a label, under
    the names that `aven show --json` prints.
    """
    task = {
        "ref": ref,
        "project": "app",
        "status": "todo",
        "priority": "none",
        "labels": [],
        "deleted": False,
        "is_epic": False,
        **fields,
    }
    Path(env["AVEN_ANSWERS"], f"{ref}.show.json").write_text(json.dumps(task))


def aven_shown(env):
    """The ref of each task that the show command of the aven stub printed."""
    record = Path(env["AVEN_ANSWERS"], "show.args")
    return record.read_text().splitlines() if record.exists() else []


def aven_labels(env, *labels):
    """Record the labels that the label list command of the aven stub prints."""
    Path(env["AVEN_ANSWERS"], "labels.json").write_text(json.dumps(labels))


def new_repo(tmp):
    """Create an empty repository, and return it with a clean environment.

    A stub stands in for aven.
    """
    repo, env = Path(tmp, "repo"), clean_env()
    stub_aven(tmp, env)
    subprocess.run(["git", "init", "-q", "-b", "main", str(repo)], env=env, check=True)
    return repo, env


# The git options that give a commit of a test a name and an email address.
# The global config of clean_env() holds no identity.
IDENTITY = [
    "-c",
    "user.name=test",
    "-c",
    "user.email=test@example.com",
]


def empty_commit(cwd, env, message):
    """Record one commit that changes no file."""
    subprocess.run(
        [
            "git",
            *IDENTITY,
            "commit",
            "-q",
            "--no-verify",
            "--allow-empty",
            "-m",
            message,
        ],
        cwd=cwd,
        env=env,
        check=True,
    )


def git(*args, cwd, env):
    """Run one git command that must pass, and return its standard output."""
    p = subprocess.run(
        ["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True
    )
    return p.stdout.strip()


def launchable_repo(tmp):
    """Create a repository whose tasks can start, and return it with its env.

    The repository has one commit, so a task branch can start from it.
    """
    repo, env = new_repo(tmp)
    empty_commit(repo, env, "init")
    return repo, env


def running_task(tmp, commits=1, flags=()):
    """Start a run with one running task.

    The flags go to init. The task branch holds the given number of
    commits. The args command resumes a task at a review round only when
    its branch holds a commit. Return the repository, the environment,
    and the Workflow input that next printed for the task.
    """
    repo, env = launchable_repo(tmp)
    ultraclose("init", "--run", str(Path(tmp, "run")), *flags, cwd=repo, env=env)
    triage(tmp, repo, env, {"ref": REF})
    launch = json.loads(ultraclose("next", cwd=repo, env=env))[0]
    for n in range(commits):
        empty_commit(launch["task"]["wt"], env, f"wip {n}")
    return repo, env, launch


def triage(tmp, repo, env, *rows):
    """Add one task per row to the run, and return the standard error.

    Each row holds at least a ref.
    """
    file = Path(tmp, "triage.json")
    file.write_text(json.dumps([{"title": "t", "files": [], **row} for row in rows]))
    return finished("triage", str(file), cwd=repo, env=env).stderr


def state_of(run):
    """The config and the tasks that a run directory holds."""
    return json.loads((run / "state.json").read_text())


# The note that a test gives the set command for a state that requires one.
NOTE = "the reason for the state"


def set_args(ref, task_state):
    """The arguments of the set command that sets a task to a state.

    The states noted and closed require a note for the aven task.
    """
    note = ["--note", NOTE] if task_state in ("noted", "closed") else []
    return ["set", ref, task_state, *note]


def configured_run(repo, env, run, script=SCRIPT):
    """Start a run that sets each config value that a batch inherits.

    The run sets a limit, a model, a check, a health command, a step
    timeout, a shared glob, and a queue filter. The filter skips a label
    that the tasks of the aven stub do not carry. Its directory holds a
    rules.md and a notes.md.
    """
    aven_labels(env, SKIPPED)
    ultraclose(
        "init",
        "--run",
        str(run),
        "--limit",
        "8",
        "--model",
        f"reviewer={OPUS}",
        "--check",
        "sh check.sh",
        "--health",
        "docker version",
        "--step-timeout",
        "90",
        "--shared",
        GLOB,
        "--skip-label",
        SKIPPED,
        cwd=repo,
        env=env,
        script=script,
    )
    for name in RUN_FILES:
        (run / name).write_text(f"the {name} of the run at {run}\n")


def assert_fresh(test, run):
    """Assert that a run holds the default config and none of the RUN_FILES."""
    config = state_of(run)["config"]
    keys = ("limit", "models", "check", "health", "stepTimeout", "shared", "filters")
    test.assertEqual(
        {k: config[k] for k in keys},
        {
            "limit": 5,
            "models": {},
            "check": "",
            "health": "",
            "stepTimeout": STEP_TIMEOUT,
            "shared": DEFAULT_SHARED,
            "filters": {},
        },
    )
    test.assertEqual([n for n in RUN_FILES if (run / n).exists()], [])


def earlier_skill(tmp, changed=SKILL.name):
    """Lay out a copy of the skill, and return the path of its ultraclose.py.

    The copy differs from the skill of SCRIPT in the file that changed
    names, which gets one more line. So the copy is another version of
    the skill. A changed argument of None gives a copy with the same
    files, which is the same version.
    """
    skill = Path(tempfile.mkdtemp(dir=tmp, prefix="skill-"))
    scripts = skill / "scripts"
    scripts.mkdir()
    (skill / REFERENCES.name).mkdir()
    files = {
        SKILL.name: (SKILL, skill / SKILL.name, "\nAn earlier rule.\n"),
        **{
            file.name: (file, skill / REFERENCES.name / file.name, "\nAn earlier step.\n")
            for file in REFERENCES.iterdir()
        },
        WORKFLOW.name: (WORKFLOW, scripts / WORKFLOW.name, "\n// An earlier line.\n"),
        SCRIPT.name: (SCRIPT, scripts / SCRIPT.name, "\n# An earlier line.\n"),
    }
    for name, (source, copy, line) in files.items():
        copy.write_text(source.read_text() + (line if name == changed else ""))
    return scripts / SCRIPT.name


def unrecorded(run):
    """Remove the skill version and the session from the state of a run.

    The state file then holds what an earlier version of ultraclose.py
    wrote, before runs recorded their version and their session.
    """
    st = state_of(run)
    del st["skill"], st["session"]
    (run / "state.json").write_text(json.dumps(st))


# A value that stands for the session of a run that records no session
# and no skill version, as unrecorded() leaves it.
UNRECORDED = "unrecorded"


def record_of(repo):
    """The file in which ultraclose.py records the run of a repository.

    The file holds the path of the main checkout, and git can print that
    path with its links resolved. So the function compares the resolved
    paths. It returns None when no file names the repository.
    """
    for file in Path(RUNS, "aven-ultraclose").glob("*.json"):
        if Path(json.loads(file.read_text())["repo"]).resolve() == repo.resolve():
            return file
    return None


def work_of(repo):
    """The work directory in which ultraclose.py keeps the work clone of a repository.

    The script names the directory after the path of the main checkout
    as git prints it, in the directory of RUNS.
    """
    listed = subprocess.run(
        ["git", "worktree", "list", "--porcelain"],
        cwd=repo,
        env=clean_env(),
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    main = listed.splitlines()[0].split(" ", 1)[1]
    digest = hashlib.sha256(main.encode()).hexdigest()[:16]
    return Path(RUNS, "aven-ultraclose", "work", f"{Path(main).name}-{digest}")


def task_worktree(repo, ref=None):
    """The worktree of a task in the work clone of a repository."""
    return work_of(repo) / f"t-{ref or REF}"


def work_clone(repo):
    """The work clone of a repository, which holds the task branches."""
    return work_of(repo) / "repo.git"


def branch_note(repo, name):
    """The text that the set command adds to the note of a noted task.

    The command adds it for each repository in which the branch of the task
    remains. The repo argument is the main checkout of the repository, and
    name is the branch.
    """
    return (
        f"\n\nIn the work clone {work_clone(repo)} of {Path(repo).resolve()}, the"
        f" branch {name} holds the work of this attempt."
    )


def cloned(repo, env, base="main"):
    """Create the work clone of a repository before a command of the script does.

    The clone is bare and holds the base branch, as the clone of the
    script does. A command of the script then syncs it. Return the path
    of the clone.
    """
    clone = work_clone(repo)
    clone.parent.mkdir(parents=True, exist_ok=True)
    flags = ("--bare", "--no-tags", "--single-branch", "--branch", base)
    git("clone", "-q", *flags, str(repo), str(clone), cwd=clone.parent, env=env)
    return clone


@contextmanager
def runs_in(directory):
    """Name another directory as RUNS for the commands of a test.

    The work clones and the task worktrees lie in RUNS. So a test whose
    worktree path must hold certain characters, such as a space or a
    quote, names a directory whose path holds them. The directory is a
    real path, as RUNS is.
    """
    global RUNS
    old, RUNS = RUNS, os.path.realpath(directory)
    try:
        yield
    finally:
        RUNS = old


def fetched(repo, env, name):
    """Fetch a branch of the work clone into the main checkout, and return its commit.

    The task branches live in the work clone of a repository. A test that
    brings such a branch into the base branch of the main checkout, as
    the remote does with a pull request, first fetches the commits of the
    branch. The fetch does not create a branch in the main checkout.
    """
    git("fetch", "-q", str(work_clone(repo)), f"refs/heads/{name}", cwd=repo, env=env)
    return git("rev-parse", "FETCH_HEAD", cwd=repo, env=env)


@contextmanager
def unwritable_dir(directory):
    """Keep each command from the creation of a file in a directory.

    The test skips under root, because root writes a directory whose
    mode refuses the write.
    """
    if os.geteuid() == 0:
        raise unittest.SkipTest("root writes a directory that it cannot write")
    directory.chmod(0o555)
    try:
        yield
    finally:
        directory.chmod(0o755)


def first_run(tmp, task_state=None, session=None, script=SCRIPT):
    """Start a configured run, and return the repo, the env, and the run.

    The run holds one task in the given state, or no task. The given
    script creates the run, and the given session runs each command. A
    session of UNRECORDED gives a run that records no session and no
    skill version, as unrecorded() leaves it. The environment that the
    function returns names no session.
    """
    repo, env = new_repo(tmp)
    earlier = in_session(env, None if session == UNRECORDED else session)
    run = Path(tmp, "first").resolve()
    configured_run(repo, earlier, run, script=script)
    if task_state:
        triage(tmp, repo, earlier, {"ref": REF})
        ultraclose(*set_args(REF, task_state), cwd=repo, env=earlier)
    if session == UNRECORDED:
        unrecorded(run)
    return repo, env, run


def status_values(repo, env, key):
    """What status prints after the given key and a colon, one text per line."""
    lines = ultraclose("status", cwd=repo, env=env).splitlines()
    return [
        line.removeprefix(f"{key}: ") for line in lines if line.startswith(f"{key}: ")
    ]


def version_of(tmp, script=SCRIPT):
    """The version of the skill of a script, as a run of that script records it."""
    with tempfile.TemporaryDirectory(dir=tmp) as other:
        repo, env = new_repo(other)
        run = Path(other, "run")
        ultraclose("init", "--run", str(run), cwd=repo, env=env, script=script)
        return state_of(run)["skill"]


REF = "APP-7KQ9"
# What the merged command prints when it lands the task REF.
LANDED = (
    f"{REF} landed\nACTION Run ultraclose.py next, because the merge frees the"
    " files of the task and each task that comes after it.\n"
)
# The files that the orchestrator writes into a run directory. A new run
# must start without the files of an earlier run.
RUN_FILES = ("rules.md", "notes.md")
# The roles of the agents of close-task.js. A --model flag with the
# default role names the model of each role without a model of its own.
ROLES = ("implementer", "sync", "reviewer", "fixer", "narrow")
DEFAULT_ROLE = "default"
# Two models that a --model flag can name.
FABLE = "claude-fable-5-2"
OPUS = "claude-opus-5-5"
# A model that a config command names in place of the models of init.
NEW = "claude-new-5-0"
# The shared glob of a configured run, and a file that the glob covers.
GLOB = "*/tools/mcp/*"
COVERED = "tools/mcp/render.go"
# The label that the queue filter of a configured run skips.
SKIPPED = "wontfix"
# The sentence that names the glob of a file at the root of the repository.
# The help of each --shared flag prints it, and so does each warning about
# a shared glob that matches no file.
ROOT_GLOB = "/README.md matches the README.md at the root of the repository"
# The line that status prints for a run that has ended, and the line that
# watch prints for it.
ENDED = "ended: no task is pending, inflight, approved, or proposed"
WATCH_ENDED = "ENDED no task is pending, inflight, approved, or proposed"
# What status prints after "disk " for a watched file system, and watch
# after "DISK " for a low one. The text holds the first disk path of the
# file system, the free space, the size, the free share of the size, and
# the floor. The words before the floor say whether the file system is low.
# When the percent floor of a disk path sets the floor, the text ends with
# that path and its percent.
DISK_TEXT = re.compile(
    r"(?P<path>.+): (?P<free>\d+) GB free of (?P<size>\d+) GB \((?P<share>\d+)%\),"
    r" (?P<low>less than the floor of|floor) (?P<floor>\d+) GB"
    r"(?: set by --disk-floor-percent (?P<by>.+)=(?P<percent>[\d.]+))?"
)
LOW = "less than the floor of"
# The states of a task that keep a run from its end, and the other states.
UNFINISHED = ("pending", "inflight", "approved", "proposed")
FINISHED = ("landed", "noted", "closed")
# The files of a task directory that hold the summary and the notes of the
# change, by the key of the resume field that carries each one. The agents
# of close-task.js write the files, and the args command reads them.
STORED_FILES = {"summary": "summary.txt", "notes": "notes.txt"}
# The step timeout that a run starts with, in seconds.
STEP_TIMEOUT = 3600
# How long a landing waits for the processes of a step to end after each
# signal that it sends them, in seconds.
GRACE = 5
# How long a landing runs a git command again while another git process
# holds the lock file of an index, in seconds.
LOCK_WAIT = 10


def home_repo(tmp):
    """Create an empty repository beside a home directory.

    The environment names the home directory. So the default disk paths
    of a run, the repository and the home directory, share the file
    system of the temporary directory. Return the repository, the
    environment, and the home directory.
    """
    repo, env = new_repo(tmp)
    home = Path(tmp, "home")
    home.mkdir()
    env["HOME"] = str(home)
    return repo, env, home


def other_file_system(tmp):
    """An existing path on another file system than tmp, or None.

    The commands can measure the free space of the path. Some of the space
    of its file system is in use, so a floor of 100 percent is more than
    the free space. The file systems of a host differ, so the function
    tries each path in turn.
    """
    device = os.stat(tmp).st_dev
    for path in ("/dev", "/dev/shm", "/run", "/"):
        try:
            if os.stat(path).st_dev != device:
                usage = shutil.disk_usage(path)
                if usage.free < usage.total:
                    return path
        except OSError:
            continue
    return None


def disk_texts(repo, env):
    """What status prints for each watched file system, without the prefix."""
    lines = ultraclose("status", cwd=repo, env=env).splitlines()
    return [line.removeprefix("disk ") for line in lines if line.startswith("disk ")]


def watching(repo, env):
    """Start a watch command that measures 20 times a second."""
    return subprocess.Popen(
        [sys.executable, str(SCRIPT), "watch", "--interval", "0.05"],
        cwd=repo,
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )


def watched(repo, env):
    """Run a watch command that must exit, and return the lines it prints."""
    with watching(repo, env) as p:
        try:
            out, err = p.communicate(timeout=60)
        finally:
            p.kill()
    if p.returncode:
        raise AssertionError(f"ultraclose.py watch failed:\n{err}")
    return out.splitlines()


def store_step(task_dir):
    """The text of the prompt step that stores the summary and the notes in
    the files of the given task directory."""
    summary, notes = (Path(task_dir, STORED_FILES[key]) for key in STORED_FILES)
    return f"Store the summary in {summary} and the notes in {notes}."


class IsolationTest(unittest.TestCase):
    """clean_env() keeps the git files of the developer from each test."""

    # The attribute that only the attributes file of a case sets.
    ATTRIBUTE = "ultraclose-developer"
    # The path that a test passes to git check-ignore and to git
    # check-attr. The file does not exist.
    PATH = "canary.txt"

    def exit_of(self, *args, cwd, env):
        """Run one git command. Return its exit status and its standard output."""
        p = subprocess.run(
            ["git", *args],
            cwd=cwd,
            env=env,
            check=False,
            capture_output=True,
            text=True,
        )
        return p.returncode, p.stdout

    def test_git_reads_no_file_of_developer(self):
        # Each case writes one file where git looks for a file of the
        # developer. An ignore file ignores every path, so a git add of
        # a test that reads the file adds nothing. An attributes file sets
        # ATTRIBUTE on every path. A config file names an ignore file and
        # an attributes file of the case in core.excludesFile and in
        # core.attributesFile.
        # name: (the variable that names the directory of the file, the
        # path of the file in that directory)
        cases = {
            "ignore file in the XDG directory": ("XDG_CONFIG_HOME", "git/ignore"),
            "ignore file in the home directory": ("HOME", ".config/git/ignore"),
            "attributes file in the XDG directory": (
                "XDG_CONFIG_HOME",
                "git/attributes",
            ),
            "attributes file in the home directory": (
                "HOME",
                ".config/git/attributes",
            ),
            "config in the XDG directory": ("XDG_CONFIG_HOME", "git/config"),
            "config in the home directory": ("HOME", ".gitconfig"),
        }
        for name, (variable, file) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                developer = {
                    "HOME": str(Path(tmp, "home")),
                    "XDG_CONFIG_HOME": str(Path(tmp, "xdg")),
                }
                for directory in developer.values():
                    Path(directory).mkdir()
                path = Path(developer[variable], file)
                path.parent.mkdir(parents=True, exist_ok=True)
                texts = {"ignore": "*\n", "attributes": f"* {self.ATTRIBUTE}\n"}
                if path.name in texts:
                    path.write_text(texts[path.name])
                else:
                    # git config writes the file, so git quotes each path.
                    for kind, key in (
                        ("ignore", "core.excludesFile"),
                        ("attributes", "core.attributesFile"),
                    ):
                        named = Path(tmp, kind)
                        named.write_text(texts[kind])
                        set_key = ("config", "--file", str(path), key, str(named))
                        git(*set_key, cwd=tmp, env=clean_env())
                with mock.patch.dict(os.environ, developer):
                    # git reads the .config directory of the home directory
                    # only when XDG_CONFIG_HOME is unset or empty.
                    if variable == "HOME":
                        del os.environ["XDG_CONFIG_HOME"]
                    env = clean_env()
                # git check-ignore and git check-attr run only in a
                # repository. A new repository ignores no path and sets no
                # attribute, so only the file of the case changes what the
                # two commands report.
                repo = Path(tmp, "repo")
                git("init", "-q", str(repo), cwd=tmp, env=env)
                # git check-ignore exits 1 when no pattern ignores the
                # path. Otherwise it prints the file that holds the pattern.
                ignored = self.exit_of(
                    "check-ignore", "--verbose", self.PATH, cwd=repo, env=env
                )
                self.assertEqual(ignored, (1, ""))
                # git check-attr prints unspecified as the value of an
                # attribute that no attributes file sets for the path.
                attribute = ("check-attr", self.ATTRIBUTE, "--", self.PATH)
                self.assertEqual(
                    git(*attribute, cwd=repo, env=env),
                    f"{self.PATH}: {self.ATTRIBUTE}: unspecified",
                )

    def test_git_skips_system_files(self):
        # git has no variable that names another path for the system
        # attributes file, so no file of the test stands in for it. git
        # var prints the path of the system config and the path of the
        # system attributes file, also when no file exists at that path.
        # When git skips the file, the command prints nothing, and it
        # exits 1. git var knows the two variables in git 2.42.0 and
        # later.
        with tempfile.TemporaryDirectory() as tmp:
            for variable in ("GIT_CONFIG_SYSTEM", "GIT_ATTR_SYSTEM"):
                with self.subTest(variable):
                    read = self.exit_of("var", variable, cwd=tmp, env=clean_env())
                    self.assertEqual(read, (1, ""))


class FailedCommandTest(unittest.TestCase):
    """A command that must pass ends the script when it fails.

    The message of the script names the command.
    """

    def test_message_quotes_command_for_shell(self):
        # The argument of the command holds a space, a quote, and a command
        # substitution. A shell that runs the command of the message after
        # the caller repairs the cause still passes it as one argument.
        script = load_script()
        with tempfile.TemporaryDirectory() as tmp:
            parent = Path(tmp, "a b'$(c)")
            target = str(parent / "d")
            with self.assertRaises(SystemExit) as ended:
                script.sh("mkdir", target, cwd=tmp)
            message = str(ended.exception.code)
            command = re.match(r"ultraclose: (.*) failed in ", message)
            self.assertEqual(command[1], shlex.join(("mkdir", target)))
            parent.mkdir()
            subprocess.run(["sh", "-c", command[1]], cwd=tmp, check=True)
            self.assertEqual(sorted(os.listdir(tmp)), [parent.name])
            self.assertTrue(Path(parent, "d").is_dir())


# The script that a test runs in a mount namespace of its own. It mounts
# over paths of the repository in its working directory the way that the
# Linux sandbox of Claude Code does. /dev/null covers .bashrc and
# .claude/hooks, and the empty .mcp.json covers itself, read-only. The
# arguments of the script form a command that prints the result of
# uncommitted(). The script runs that command, runs git clean, prints
# the exit status of git clean, and runs the command again. Last, it adds
# a real untracked file and runs the command a third time.
SANDBOX_MOUNTS = """\
mount --bind /dev/null .bashrc
mount --bind /dev/null .claude/hooks
mount --bind .mcp.json .mcp.json
mount -o remount,bind,ro .mcp.json
"$@"
git clean -qfd 2>/dev/null && echo clean=0 || echo "clean=$?"
"$@"
echo note >notes.txt
"$@"
"""
# The Python program that prints the result of uncommitted() for the
# working directory. The path of ultraclose.py follows the program.
PRINT_UNCOMMITTED = """\
import importlib.util, json, sys
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("ultraclose_script", sys.argv[1])
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
print(json.dumps(module.uncommitted(".")))
"""


class SandboxStubTest(unittest.TestCase):
    """uncommitted() leaves out the mount points of the Linux sandbox.

    The sandbox of Claude Code on Linux mounts /dev/null over each
    missing path that a sandboxed command must not write. A sandbox that
    starts while another sandboxed command holds such a path mounts the
    empty file over itself instead. git lists both as untracked files,
    and a clean checkout must not count them as changes.
    """

    def repo(self, tmp):
        repo = Path(os.path.realpath(tmp), "r")
        env = clean_env()
        git("init", "-q", str(repo), cwd=tmp, env=env)
        return repo, env

    def test_uncommitted_drops_stub_lines(self):
        script = load_script()
        real_stub = script.sandbox_stub
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.repo(tmp)
            Path(repo, "a.txt").write_text("a\n")
            git("add", "a.txt", cwd=repo, env=env)
            git(*IDENTITY, "commit", "-qm", "a", cwd=repo, env=env)
            Path(repo, "a.txt").write_text("b\n")
            Path(repo, ".git/info/exclude").write_text("settings.local.json\n")
            files = {
                # The fake check below reads each path named hooks or
                # .bashrc as /dev/null.
                ".bashrc": "",
                ".claude/hooks": "",
                ".claude/settings.local.json": "{}",
                # The mount set holds .mcp.json but not empty.txt.
                ".mcp.json": "",
                "empty.txt": "",
                "notes.txt": "note",
                "build/a": "a",
                "build/b": "b",
                "build/c": "c",
                "tools/hooks": "",
                "tools/real.txt": "real",
                "t\N{LATIN SMALL LETTER E WITH DIAERESIS}st/x": "x",
                "data/\N{LATIN SMALL LETTER N WITH TILDE}": "n",
            }
            for name, text in files.items():
                Path(repo, name).parent.mkdir(parents=True, exist_ok=True)
                Path(repo, name).write_text(text)
            mounts = {str(repo / ".mcp.json")}

            def fake_stub(path, given):
                self.assertEqual(given, mounts)
                if Path(path).name in (".bashrc", "hooks"):
                    return True
                return real_stub(path, given)

            with (
                mock.patch.dict(os.environ, env, clear=True),
                mock.patch.object(script, "mount_points", return_value=mounts),
                mock.patch.object(script, "sandbox_stub", side_effect=fake_stub),
            ):
                default = git("status", "--porcelain", cwd=repo, env=env)
                self.assertIn("?? .claude/", default.splitlines())
                self.assertEqual(
                    script.uncommitted(repo),
                    "\n".join(
                        [
                            " M a.txt",
                            "?? build/",
                            "?? data/",
                            "?? empty.txt",
                            "?? notes.txt",
                            "?? tools/",
                            '?? "t\\303\\253st/"',
                        ]
                    ),
                )
                for name in ("a.txt", "notes.txt", "empty.txt"):
                    Path(repo, name).unlink()
                for name in (
                    "build",
                    "data",
                    "tools",
                    "t\N{LATIN SMALL LETTER E WITH DIAERESIS}st",
                ):
                    shutil.rmtree(repo / name)
                git("checkout", "-q", "a.txt", cwd=repo, env=env)
                self.assertEqual(script.uncommitted(repo), "")

    def test_mount_points_decode_octal_escapes(self):
        script = load_script()
        with tempfile.TemporaryDirectory() as tmp:
            stub = Path(os.path.realpath(tmp), "a b")
            stub.touch()
            escaped = str(stub).replace(" ", "\\040")
            mountinfo = Path(tmp, "mountinfo")
            mountinfo.write_text(
                "1 0 254:2 / / rw - ext4 /dev/vda2 rw\n"
                f"2907 2825 254:2 {escaped} {escaped} ro - ext4 /dev/vda2 rw\n"
            )
            mounts = script.mount_points(mountinfo)
            self.assertEqual(mounts, {"/", str(stub)})
            self.assertTrue(script.sandbox_stub(stub, mounts))
            self.assertEqual(script.mount_points(Path(tmp, "missing")), set())

    def test_sandbox_stub_needs_null_device_or_empty_mount_point(self):
        script = load_script()
        null = os.stat(os.devnull)
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(os.path.realpath(tmp))
            empty, full = tmp / "empty", tmp / "full"
            empty.touch()
            full.write_text("x")
            link = tmp / "link"
            link.symlink_to(os.devnull)
            mounts = {str(full)}
            # name: (the path, the mount set, whether it is a stub)
            cases = {
                "an empty file in the mount set": (empty, {str(empty)}, True),
                "an empty file outside the mount set": (empty, mounts, False),
                "a file with content in the mount set": (full, mounts, False),
                "a symbolic link to the null device": (link, mounts, False),
                "a missing path": (tmp / "missing", mounts, False),
            }
            if null.st_rdev == os.makedev(1, 3):
                cases["the null device"] = (Path(os.devnull), set(), True)
            for name, (path, given, stub) in cases.items():
                with self.subTest(name):
                    self.assertEqual(script.sandbox_stub(path, given), stub)

    def test_uncommitted_ignores_real_mounts(self):
        # The test needs a mount namespace that an unprivileged user can
        # make, as on Linux.
        probe = (
            subprocess.run(["unshare", "-rm", "true"], capture_output=True, check=False)
            if shutil.which("unshare")
            else None
        )
        if not probe or probe.returncode:
            self.skipTest("unshare -rm does not work on this host")
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.repo(tmp)
            empty_commit(repo, env, "init")
            Path(repo, ".git/info/exclude").write_text("settings.local.json\n")
            Path(repo, ".claude").mkdir()
            Path(repo, ".claude/settings.local.json").write_text("{}")
            for name in (".bashrc", ".claude/hooks", ".mcp.json"):
                Path(repo, name).touch()
            program = Path(tmp, "print.py")
            program.write_text(PRINT_UNCOMMITTED)
            p = subprocess.run(
                ["unshare", "-rm", "sh", "-ec", SANDBOX_MOUNTS, "sh"]
                + [sys.executable, str(program), str(SCRIPT)],
                cwd=repo,
                env=env,
                capture_output=True,
                text=True,
                check=True,
            )
            # git clean fails on each mount point, and uncommitted()
            # still counts the checkout as clean.
            first, clean, after, noted = p.stdout.splitlines()
            self.assertEqual(
                [json.loads(first), clean, json.loads(after), json.loads(noted)],
                ["", "clean=1", "", "?? notes.txt"],
            )


class InitTest(unittest.TestCase):
    def test_records_run_outside_git_config(self):
        # A sandboxed command cannot write the git config of the
        # repository. Git refuses each write of its config while its lock
        # file exists, so the lock file stands in for the sandbox.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            (repo / ".git" / "config.lock").touch()
            config = (repo / ".git" / "config").read_text()
            run = Path(tmp, "run").resolve()
            ultraclose("init", "--run", str(run), cwd=repo, env=env)
            self.assertEqual((repo / ".git" / "config").read_text(), config)
            record = json.loads(record_of(repo).read_text())
            self.assertEqual(record["run"], str(run))
            self.assertEqual(record["host"], socket.gethostname())
            ultraclose("config", "--limit", "3", cwd=repo, env=env)
            self.assertEqual(state_of(run)["config"]["limit"], 3)
            status = ultraclose("status", cwd=repo, env=env)
            self.assertEqual(status.splitlines()[0], f"run={run}")

    def test_shared(self):
        cases = {
            "no flag keeps the defaults": ([], DEFAULT_SHARED),
            "a flag adds to the defaults": (
                ["*/home/claude.nix"],
                DEFAULT_SHARED + ["*/home/claude.nix"],
            ),
            "flags keep their order": (
                ["*/main.go", "*/home/claude.nix"],
                DEFAULT_SHARED + ["*/main.go", "*/home/claude.nix"],
            ),
            "a default glob appears once": (
                ["*_test.*", "*/main.go"],
                DEFAULT_SHARED + ["*/main.go"],
            ),
        }
        for name, (flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                run = Path(tmp, "run")
                args = ["init", "--run", str(run)]
                for glob in flags:
                    args += ["--shared", glob]
                ultraclose(*args, cwd=repo, env=env)
                self.assertEqual(state_of(run)["config"]["shared"], want)

    def test_replaces_run_that_session_does_not_continue(self):
        # name: (the state of the task of the first run, the session of
        # the first run, the session of the second init, the flags of the
        # second init)
        cases = {f"one {s} task": (s, None, None, []) for s in FINISHED}
        cases |= {
            f"a new session and one {s} task": (s, "first", "second", [])
            for s in FINISHED
        }
        # A session continues a run with no task only when the run records
        # the session and the version of the command.
        cases |= {
            "a new session and a run with no task": (None, "first", "second", []),
            "a run with no task that records no session": (None, None, "second", []),
            "a run with no task that records no version and no session": (
                None,
                UNRECORDED,
                "second",
                [],
            ),
            "a command outside a session and a run with no task": (
                None,
                "first",
                None,
                [],
            ),
            "--force and a run with no task": (None, None, None, ["--force"]),
        }
        cases |= {
            f"--force and one {s} task": (s, None, None, ["--force"])
            for s in UNFINISHED
        }
        for name, (task_state, earlier, later, flags) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first = first_run(tmp, task_state, earlier)
                second = Path(tmp, "second").resolve()
                env = in_session(env, later)
                if not flags:
                    [setup] = status_values(repo, env, "setup")
                    self.assertTrue(setup.startswith(NEW_RUN), setup)
                # The status command records the version of the skill text
                # that its session loaded.
                before = state_of(first)
                out = ultraclose(
                    "init", "--run", str(second), *flags, cwd=repo, env=env
                )
                self.assertIn(f"replaced the run at {first}\n", out)
                # The new run takes no task, no config, and no file from
                # the first run.
                self.assertEqual(state_of(second)["tasks"], {})
                assert_fresh(self, second)
                status = ultraclose("status", cwd=repo, env=env)
                self.assertEqual(status.splitlines()[0], f"run={second}")
                self.assertEqual(state_of(first), before)
                kept = [name for name in RUN_FILES if (first / name).is_file()]
                self.assertEqual(kept, list(RUN_FILES))

    def test_keeps_run_that_session_continues(self):
        unfinished = "has not ended, and this session continues it"
        unstarted = "holds no task yet, and this session continues it"
        # name: (the state of the task of the first run, the session of
        # the first run, the session of the second init, what the refusal
        # says about the first run)
        cases = {f"one {s} task": (s, None, None, unfinished) for s in UNFINISHED}
        cases |= {
            f"a new session and one {s} task": (s, "first", "second", unfinished)
            for s in UNFINISHED
        }
        cases |= {
            "a run with no task": (None, None, None, unstarted),
            "the session of a run with no task": (None, "first", "first", unstarted),
        }
        for name, (task_state, earlier, later, text) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first = first_run(tmp, task_state, earlier)
                before = state_of(first)
                second = Path(tmp, "second")
                env = in_session(env, later)
                message = refused("init", "--run", str(second), cwd=repo, env=env)
                self.assertIn(f"the run at {first} {text}", message)
                self.assertIn("--force", message)
                self.assertFalse(second.exists())
                self.assertEqual(state_of(first), before)
                status = ultraclose("status", cwd=repo, env=env)
                self.assertEqual(status.splitlines()[0], f"run={first}")

    def test_takes_next_free_directory(self):
        # Each init names the directory of the first run. Each step holds
        # the state in which the task of the run before the init ends. It
        # also holds the flags of the init, and the name of the directory
        # that the init takes.
        steps = [
            ("landed", [], "first-2"),
            ("noted", [], "first-3"),
            ("pending", ["--force"], "first-4"),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = first_run(tmp)
            runs = [first]
            for task_state, flags, name in steps:
                triage(tmp, repo, env, {"ref": REF})
                ultraclose(*set_args(REF, task_state), cwd=repo, env=env)
                before = [state_of(run) for run in runs]
                out = ultraclose("init", "--run", str(first), *flags, cwd=repo, env=env)
                run = first.with_name(name)
                self.assertIn(f"run={run} ", out)
                self.assertEqual(state_of(run)["tasks"], {})
                assert_fresh(self, run)
                status = ultraclose("status", cwd=repo, env=env)
                self.assertEqual(status.splitlines()[0], f"run={run}")
                self.assertEqual([state_of(run) for run in runs], before)
                runs.append(run)

    def test_force_takes_no_directory_beside_named_directory(self):
        # The directory beside the directory of the first run holds the
        # tasks directory and the files of an earlier run, and no state
        # file. --force frees only the directory that --run names.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = first_run(tmp, "pending")
            beside = first.with_name("first-2")
            (beside / "tasks" / "APP-0009").mkdir(parents=True)
            for name in RUN_FILES:
                (beside / name).write_text(f"the {name} of the run at {beside}\n")
            out = ultraclose("init", "--run", str(first), "--force", cwd=repo, env=env)
            run = first.with_name("first-3")
            self.assertIn(f"run={run} ", out)
            self.assertEqual(state_of(run)["tasks"], {})
            assert_fresh(self, run)
            self.assertEqual(os.listdir(run / "tasks"), [])
            self.assertFalse((beside / "state.json").exists())
            self.assertEqual(os.listdir(beside / "tasks"), ["APP-0009"])

    def test_retry_after_failed_record_write(self):
        # Init writes a new file in the directory of the records, and
        # renames it over the record. The second session starts a new run
        # in place of the run without a task of the first session.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            first = Path(tmp, "first").resolve()
            ultraclose(
                "init", "--run", str(first), cwd=repo, env=in_session(env, "first")
            )
            env = in_session(env, "second")
            record = record_of(repo)
            run = Path(tmp, "run").resolve()
            with unwritable_dir(record.parent):
                message = refused("init", "--run", str(run), cwd=repo, env=env)
                self.assertIn(f"init cannot record the run in {record}", message)
                self.assertFalse(run.exists())
                status = ultraclose("status", cwd=repo, env=env)
                self.assertEqual(status.splitlines()[0], f"run={first}")
            ultraclose("init", "--run", str(run), cwd=repo, env=env)
            self.assertEqual(state_of(run)["session"], "second")
            status = ultraclose("status", cwd=repo, env=env)
            self.assertEqual(status.splitlines()[0], f"run={run}")


class OriginTest(unittest.TestCase):
    """A run records the version of the skill that created it, and its session."""

    def test_version_follows_each_file_of_skill(self):
        # name: the file of the skill copy that differs from the skill of
        # SCRIPT, or None for a copy with the same files
        copies = {"the same files": None, "the same files in another place": None}
        copies |= {
            f"another {file.name}": file.name
            for file in (SKILL, *sorted(REFERENCES.iterdir()), WORKFLOW, SCRIPT)
        }
        with tempfile.TemporaryDirectory() as tmp:
            versions = {
                name: version_of(tmp, earlier_skill(tmp, changed))
                for name, changed in copies.items()
            }
            for name, version in versions.items():
                with self.subTest(name):
                    self.assertRegex(version, r"^[0-9a-f]{12}$")
            same = versions.pop("the same files")
            self.assertEqual(same, version_of(tmp))
            self.assertEqual(same, versions.pop("the same files in another place"))
            self.assertEqual(len({same, *versions.values()}), len(versions) + 1)

    def test_records_session_of_each_command_that_changes_run(self):
        # Each line holds a command, the session that runs it, and the
        # session that the run records after it.
        steps = [
            (["status"], "second", "first"),
            (["untriaged"], "second", "first"),
            (["config", "--limit", "7"], "second", "second"),
            (["config", "--limit", "6"], None, "second"),
            (["set", REF, "pending"], "third", "third"),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, run = first_run(tmp, session="first")
            self.assertEqual(state_of(run)["session"], "first")
            # Another session continues only a run that has a task.
            triage(tmp, repo, in_session(env, "first"), {"ref": REF})
            aven_listed_tasks(env)
            for command, session, recorded in steps:
                with self.subTest(command=command, session=session):
                    ultraclose(*command, cwd=repo, env=in_session(env, session))
                    self.assertEqual(state_of(run)["session"], recorded)

    def test_status_flags_another_version_and_another_session(self):
        # Each case names the file of the skill that differs when the run
        # starts, or None. It names the session of the run and the session
        # of the status command. It then says whether status flags the
        # version, and what status prints about the session.
        cases = {
            "the same version and the same session": (
                None,
                "first",
                "first",
                False,
                "first",
            ),
            "another version": (SKILL.name, "first", "first", True, "first"),
            "another session": (
                None,
                "first",
                "second",
                False,
                "first, and this command runs in another session, second",
            ),
            "a command outside a session": (
                None,
                "first",
                None,
                False,
                "first, and this command runs outside a session",
            ),
            "a run that records no session": (
                None,
                None,
                "second",
                False,
                "not recorded",
            ),
        }
        for name, (changed, earlier, later, flagged, session) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                script = earlier_skill(tmp, changed)
                repo, env, run = first_run(tmp, "pending", earlier, script)
                env = in_session(env, later)
                made, this = state_of(run)["skill"], version_of(tmp)
                self.assertEqual(made != this, flagged)
                skill = (
                    f"{made}, and this command comes from another version, {this}"
                    if flagged
                    else this
                )
                self.assertEqual(status_values(repo, env, "skill"), [skill])
                self.assertEqual(status_values(repo, env, "session"), [session])

    def test_state_without_skill_and_session_keys(self):
        # A run can continue from a state file that init wrote without
        # the skill key and the session key.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, run = first_run(tmp, "pending", "first")
            unrecorded(run)
            env = in_session(env, "second")
            this = version_of(tmp)
            self.assertEqual(
                status_values(repo, env, "skill"),
                [f"not recorded, and this command comes from version {this}"],
            )
            self.assertEqual(status_values(repo, env, "session"), ["not recorded"])
            self.assertEqual(status_values(repo, env, "setup"), [CONTINUE])
            # The first command that changes the run records its session.
            ultraclose("config", "--limit", "7", cwd=repo, env=env)
            self.assertEqual(state_of(run)["session"], "second")
            self.assertNotIn("skill", state_of(run))


# What status prints after "setup: " for a run that the session continues,
# and the start of what it prints for every other run.
CONTINUE = "continue this run"
NEW_RUN = "start a new run with init, because "
# The reasons for which a session starts a new run.
HAS_ENDED = "this run has ended"
UNSTARTED = "this run holds no task, and another session created it"
UNSTARTED_VERSION = "this run holds no task, and another version of the skill created it"
UNSTARTED_OUTSIDE = "this run holds no task, and this command runs outside a session"
UNSTARTED_UNRECORDED = "this run holds no task, and it records no session"
STALE = "this run comes from another session and another version of the skill"


class ContinueTest(unittest.TestCase):
    """The script decides whether a session continues the run of the repository."""

    def test_decision(self):
        # Each case names the file of the skill that differs when the run
        # starts, or None. It names the state of the task of the run, or
        # None for a run with no task. It names the session of the run,
        # or UNRECORDED, and the session of the later commands. It then
        # gives the reason for which that session starts a new run, or
        # None for a session that continues the run. Last, it says
        # whether a command of that session changes the run.
        cases = {
            "its own run with an unfinished task": (
                None,
                "pending",
                "first",
                "first",
                None,
                True,
            ),
            "its own run with no task": (None, None, "first", "first", None, True),
            "its own run that has ended": (
                None,
                "landed",
                "first",
                "first",
                HAS_ENDED,
                True,
            ),
            "its own run from another version": (
                SKILL.name,
                "inflight",
                "first",
                "first",
                None,
                True,
            ),
            "the run of another session": (
                None,
                "approved",
                "first",
                "second",
                None,
                True,
            ),
            "the run of another session that has ended": (
                None,
                "noted",
                "first",
                "second",
                HAS_ENDED,
                False,
            ),
            "the run of another session with no task": (
                None,
                None,
                "first",
                "second",
                UNSTARTED,
                False,
            ),
            "its own run with no task from another version": (
                SKILL.name,
                None,
                "first",
                "first",
                UNSTARTED_VERSION,
                True,
            ),
            "a run with no task that records no version and no session": (
                None,
                None,
                UNRECORDED,
                "second",
                UNSTARTED_VERSION,
                True,
            ),
            "a run with no task that records no session": (
                None,
                None,
                None,
                "second",
                UNSTARTED_UNRECORDED,
                True,
            ),
            "a command outside a session and a run with no task": (
                None,
                None,
                "first",
                None,
                UNSTARTED_OUTSIDE,
                True,
            ),
            "a run that records no session": (
                SKILL.name,
                "pending",
                None,
                "second",
                None,
                True,
            ),
            "a command outside a session": (
                SKILL.name,
                "pending",
                "first",
                None,
                None,
                True,
            ),
            "an ended run of another session and another version": (
                SKILL.name,
                "closed",
                "first",
                "second",
                HAS_ENDED,
                False,
            ),
        }
        # Each file of the skill makes another version.
        cases |= {
            f"the run of another session and another {file.name}": (
                file.name,
                "pending",
                "first",
                "second",
                STALE,
                False,
            )
            for file in (SKILL, REFERENCES / "setup.md", WORKFLOW, SCRIPT)
        }
        for name, case in cases.items():
            changed, task_state, earlier, later, why, changes = case
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                script = earlier_skill(tmp, changed)
                repo, env, first = first_run(tmp, task_state, earlier, script)
                env = in_session(env, later)
                unfinished = task_state in UNFINISHED
                # The status command prints the decision.
                line = NEW_RUN + why if why else CONTINUE
                if why and unfinished:
                    line += ". init moves its 1 unfinished task to the new run"
                if not why and not task_state:
                    line += ", which holds no task yet"
                self.assertEqual(status_values(repo, env, "setup"), [line])
                # The status command records the version of the skill text
                # that its session loaded, whatever the decision.
                before = state_of(first)
                # Each command that changes the run follows the decision.
                command = ["config", "--limit", "3"]
                if changes:
                    ultraclose(*command, cwd=repo, env=env)
                    self.assertEqual(state_of(first)["config"]["limit"], 3)
                    # The command records its session, which can change
                    # the decision. So init reads the state that status
                    # left.
                    (first / "state.json").write_text(json.dumps(before))
                else:
                    message = refused(*command, cwd=repo, env=env)
                    self.assertIn(
                        f"this session does not continue the run at {first},"
                        f" because {why}. Start a new run with init",
                        message,
                    )
                    self.assertEqual(state_of(first), before)
                # The init command follows the decision.
                second = Path(tmp, "second").resolve()
                init = ["init", "--run", str(second)]
                if why:
                    ultraclose(*init, cwd=repo, env=env)
                    tasks = [REF] if unfinished else []
                    self.assertEqual(list(state_of(second)["tasks"]), tasks)
                    assert_fresh(self, second)
                else:
                    message = refused(*init, cwd=repo, env=env)
                    self.assertIn("this session continues it", message)
                    self.assertFalse(second.exists())


class TakeOverTest(unittest.TestCase):
    """A new run takes the unfinished tasks of the run that it replaces."""

    # The tasks of the earlier run, each named after its state. The run
    # started the inflight task and the approved task, so each of the two
    # has a directory, a branch, and a worktree.
    INFLIGHT, APPROVED, PENDING = "APP-0001", "APP-0002", "APP-0003"
    NOTED, LANDED = "APP-0004", "APP-0005"
    UNFINISHED = (INFLIGHT, APPROVED, PENDING)
    # The tasks that a new run takes from the earlier run.
    MOVED = UNFINISHED + (NOTED,)
    # The review history of the inflight task.
    HISTORY = "## Round 1\n"

    def earlier_run(self, tmp):
        """Start a run of an earlier session and an earlier version of the skill.

        The run holds one task per state of this class. Return the
        repository, an environment that names no session, the run
        directory, and the Workflow input of the inflight task.
        """
        repo, env = launchable_repo(tmp)
        earlier = in_session(env, "first")
        first = Path(tmp, "first").resolve()
        configured_run(repo, earlier, first, script=earlier_skill(tmp))
        started = (self.INFLIGHT, self.APPROVED)
        triage(tmp, repo, earlier, *({"ref": ref} for ref in started))
        launches = json.loads(ultraclose("next", cwd=repo, env=earlier))
        launch = {t["task"]["ref"]: t for t in launches}[self.INFLIGHT]
        empty_commit(launch["task"]["wt"], env, "wip")
        Path(launch["task"]["dir"], "history.md").write_text(self.HISTORY)
        rest = {
            self.APPROVED: "approved",
            self.PENDING: "pending",
            self.NOTED: "noted",
            self.LANDED: "landed",
        }
        rows = [
            {"ref": ref, "files": [COVERED], "after": [self.INFLIGHT]}
            for ref in (self.PENDING, self.NOTED, self.LANDED)
        ]
        triage(tmp, repo, earlier, *rows)
        for ref, task_state in rest.items():
            ultraclose(*set_args(ref, task_state), cwd=repo, env=earlier)
        return repo, env, first, launch

    def assert_unchanged(self, repo, env, first, before):
        """The earlier run keeps its state and its task directories."""
        self.assertEqual(state_of(first), before)
        for ref in (self.INFLIGHT, self.APPROVED):
            self.assertTrue((first / "tasks" / ref / "task.md").is_file(), ref)
        status = ultraclose("status", cwd=repo, env=env)
        self.assertEqual(status.splitlines()[0], f"run={first}")

    def test_new_run_takes_unfinished_tasks(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first, launch = self.earlier_run(tmp)
            before = state_of(first)
            env = in_session(env, "second")
            moves = (
                ". init moves its 3 unfinished tasks and its 1 noted task to the"
                " new run"
            )
            self.assertEqual(
                status_values(repo, env, "setup"), [NEW_RUN + STALE + moves]
            )
            self.assertIn(
                f"this session does not continue the run at {first}",
                refused("next", cwd=repo, env=env),
            )
            second = Path(tmp, "second").resolve()
            out = ultraclose("init", "--run", str(second), cwd=repo, env=env)
            states = (
                f"{self.INFLIGHT} (inflight) {self.APPROVED} (approved)"
                f" {self.PENDING} (pending)"
            )
            self.assertEqual(
                out.splitlines()[:5],
                [
                    f"replaced the run at {first}",
                    "moved 3 unfinished tasks of that run to the new run:",
                    states,
                    "moved 1 noted task of that run to the new run:",
                    self.NOTED,
                ],
            )
            # The new run holds each unfinished task and the noted task
            # with its row and its state, and it holds no config and no
            # file of the first run.
            later = state_of(second)
            self.assertEqual(
                later["tasks"], {ref: before["tasks"][ref] for ref in self.MOVED}
            )
            self.assertEqual(later["session"], "second")
            self.assertEqual(later["skill"], version_of(tmp))
            self.assertEqual(later["replaces"], [str(first)])
            assert_fresh(self, second)
            # The first run keeps the task that it landed, its config, and
            # its files.
            after = state_of(first)
            self.assertEqual(
                after["tasks"], {self.LANDED: before["tasks"][self.LANDED]}
            )
            self.assertEqual(after["config"], before["config"])
            kept = [name for name in RUN_FILES if (first / name).is_file()]
            self.assertEqual(kept, list(RUN_FILES))
            # The directory of each started task moves to the new run.
            for ref in (self.INFLIGHT, self.APPROVED):
                self.assertFalse((first / "tasks" / ref).exists(), ref)
                self.assertTrue((second / "tasks" / ref / "task.md").is_file(), ref)
            # So the new run resumes the work of the task as its own.
            relaunch = json.loads(ultraclose("args", self.INFLIGHT, cwd=repo, env=env))
            task = relaunch["task"]
            self.assertEqual(task["wt"], launch["task"]["wt"])
            self.assertEqual(task["dir"], str(second / "tasks" / self.INFLIGHT))
            self.assertEqual(task["resume"]["round"], 2)
            self.assertEqual(Path(task["dir"], "history.md").read_text(), self.HISTORY)
            # The first run names a model for the reviewer, and the new run
            # names none. So the relaunch follows the session model.
            self.assertEqual(before["config"]["models"], {"reviewer": OPUS})
            self.assertEqual(relaunch["models"], {})
            self.assertEqual(status_values(repo, env, "setup"), [CONTINUE])
            # The batch continues from the first run, so status names
            # it for the report.
            self.assertEqual(
                status_values(repo, env, "earlier run"),
                [f"{first}, which keeps 1 landed task"],
            )

    def test_moves_no_task_to_run_with_another_target(self):
        # Each unfinished task of the earlier run starts from main, and
        # each landing of that run commits on main. A landing on another
        # branch carries the commits of main to it. A landing that
        # proposes a pull request changes how the task ends.
        # target: the texts of the refusal
        cases = {
            "release/v1": [
                "each of them starts from its base branch main",
                "The base branch of the target release/v1 is release/v1",
            ],
            "pr:release/v1": [
                "each of them starts from its base branch main",
                "The base branch of the target pr:release/v1 is release/v1",
            ],
            "pr": [
                "each landing of that run commits its task on main",
                "Each landing of the target pr proposes its task as a pull"
                " request instead",
            ],
        }
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first, _ = self.earlier_run(tmp)
            env = in_session(env, "second")
            # The status command records the version of the skill text that
            # its session loaded, and assert_unchanged() runs the command.
            ultraclose("status", cwd=repo, env=env)
            before = state_of(first)
            git("switch", "-q", "-c", "release/v1", cwd=repo, env=env)
            second = Path(tmp, "second").resolve()
            init = ("init", "--run", str(second))
            for target, texts in cases.items():
                with self.subTest(target):
                    message = refused(*init, "--target", target, cwd=repo, env=env)
                    for text in (
                        f"the run at {first} has unfinished tasks of the target main",
                        *texts,
                        "Name the target main to move those tasks to the new run",
                        "--force",
                    ):
                        self.assertIn(text, message)
                    self.assertFalse(second.exists())
                    self.assert_unchanged(repo, env, first, before)
            # The target of the earlier run moves the tasks.
            git("switch", "-q", "main", cwd=repo, env=env)
            out = ultraclose(*init, "--target", "main", cwd=repo, env=env)
            self.assertIn("moved 3 unfinished tasks of that run to the new run:", out)
            later = state_of(second)
            self.assertEqual(sorted(later["tasks"]), sorted(self.MOVED))
            self.assertEqual(
                (later["config"]["target"], later["config"]["base"]), ("main", "main")
            )

    def test_takes_tasks_of_run_without_target_key(self):
        # An earlier version of the skill wrote the state file without the
        # target key. Each landing of such a run commits on its base
        # branch, so its target is that branch.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first, _ = self.earlier_run(tmp)
            st = state_of(first)
            del st["config"]["target"]
            (first / "state.json").write_text(json.dumps(st))
            before = state_of(first)
            env = in_session(env, "second")
            second = Path(tmp, "second").resolve()
            init = ("init", "--run", str(second))
            message = refused(*init, "--target", "pr", cwd=repo, env=env)
            for text in (
                f"the run at {first} has unfinished tasks of the target main",
                "Name the target main to move those tasks to the new run",
            ):
                self.assertIn(text, message)
            self.assertFalse(second.exists())
            self.assert_unchanged(repo, env, first, before)
            # The default target is main, so it moves the tasks.
            out = ultraclose(*init, cwd=repo, env=env)
            self.assertIn("moved 3 unfinished tasks of that run to the new run:", out)
            later = state_of(second)
            self.assertEqual(sorted(later["tasks"]), sorted(self.MOVED))
            self.assertEqual(
                (later["config"]["target"], later["config"]["base"]), ("main", "main")
            )

    def test_new_run_names_each_earlier_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first, _ = self.earlier_run(tmp)
            second = Path(tmp, "second").resolve()
            later = in_session(env, "second")
            ultraclose("init", "--run", str(second), cwd=repo, env=later)
            ultraclose(*set_args(self.APPROVED, "landed"), cwd=repo, env=later)
            # A session of another version of the skill takes over the
            # second run before its end.
            third = Path(tmp, "third").resolve()
            last = in_session(env, "third")
            other = earlier_skill(tmp, changed=WORKFLOW.name)
            ultraclose("init", "--run", str(third), cwd=repo, env=last, script=other)
            self.assertEqual(state_of(third)["replaces"], [str(second), str(first)])
            self.assertEqual(
                status_values(repo, last, "earlier run"),
                [
                    f"{second}, which keeps 1 landed task",
                    f"{first}, which keeps 1 landed task",
                ],
            )
            # Status still names an earlier run that has lost its state file.
            (first / "state.json").unlink()
            texts = status_values(repo, last, "earlier run")
            self.assertEqual(texts[0], f"{second}, which keeps 1 landed task")
            unreadable = f"{first}, whose state.json this command cannot read ("
            self.assertTrue(texts[1].startswith(unreadable), texts[1])

    def test_new_run_takes_noted_tasks(self):
        # The earlier run started and noted two tasks, so each has a
        # directory and a branch. The pending task waits for the first
        # noted task, and no task waits for the other.
        noted, waiting, other = self.NOTED, self.PENDING, "APP-0006"
        stuck = f"stuck {waiting} waits for noted {noted} | t"
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            earlier = in_session(env, "first")
            first = Path(tmp, "first").resolve()
            configured_run(repo, earlier, first, script=earlier_skill(tmp))
            triage(tmp, repo, earlier, {"ref": noted}, {"ref": other})
            ultraclose("next", cwd=repo, env=earlier)
            triage(tmp, repo, earlier, {"ref": waiting, "after": [noted]})
            for ref in (noted, other):
                ultraclose(*set_args(ref, "noted"), cwd=repo, env=earlier)
            self.assertIn(stuck, ultraclose("status", cwd=repo, env=earlier))
            before = state_of(first)
            env = in_session(env, "second")
            moves = (
                ". init moves its 1 unfinished task and its 2 noted tasks to the"
                " new run"
            )
            self.assertEqual(
                status_values(repo, env, "setup"), [NEW_RUN + STALE + moves]
            )
            second = Path(tmp, "second").resolve()
            out = ultraclose("init", "--run", str(second), cwd=repo, env=env)
            self.assertEqual(
                out.splitlines()[1:5],
                [
                    "moved 1 unfinished task of that run to the new run:",
                    f"{waiting} (pending)",
                    "moved 2 noted tasks of that run to the new run:",
                    f"{noted} {other}",
                ],
            )
            # The new run holds each noted task with its row and its
            # directory, so the pending task keeps waiting for the first.
            moved = (noted, waiting, other)
            self.assertEqual(
                state_of(second)["tasks"], {ref: before["tasks"][ref] for ref in moved}
            )
            self.assertEqual(state_of(first)["tasks"], {})
            for ref in (noted, other):
                self.assertFalse((first / "tasks" / ref).exists(), ref)
                self.assertTrue((second / "tasks" / ref / "task.md").is_file(), ref)
            status = ultraclose("status", cwd=repo, env=env)
            self.assertIn(stuck, status)
            self.assertIn(" noted=2 ", status)
            self.assertEqual(json.loads(ultraclose("next", cwd=repo, env=env)), [])
            self.assertEqual(state_of(second)["tasks"][waiting]["state"], "pending")
            # Aven lists each noted task as open, but the new run holds
            # them, so untriaged prints neither.
            aven_listed_tasks(env, {"ref": noted}, {"ref": other})
            self.assertEqual(json.loads(ultraclose("untriaged", cwd=repo, env=env)), [])

    def test_force_leaves_unfinished_tasks(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first, _ = self.earlier_run(tmp)
            before = state_of(first)
            env = in_session(env, "second")
            second = Path(tmp, "second").resolve()
            out = ultraclose("init", "--run", str(second), "--force", cwd=repo, env=env)
            self.assertNotIn("moved", out)
            self.assertEqual(state_of(second)["tasks"], {})
            self.assertNotIn("replaces", state_of(second))
            self.assertEqual(status_values(repo, env, "earlier run"), [])
            self.assertEqual(state_of(first), before)
            for ref in (self.INFLIGHT, self.APPROVED):
                self.assertTrue((first / "tasks" / ref / "task.md").is_file(), ref)
            # The new run treats the work of those tasks as leftover work.
            triage(tmp, repo, env, {"ref": self.INFLIGHT})
            self.assertIn(OWN_WORK, refused("next", cwd=repo, env=env))

    def test_moves_no_task_while_earlier_run_lands(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first, _ = self.earlier_run(tmp)
            before = state_of(first)
            env = in_session(env, "second")
            second = Path(tmp, "second").resolve()
            init = ["init", "--run", str(second)]
            # A landing holds the landing lock of its run.
            with open(first / "land.lock", "w") as lock:
                fcntl.flock(lock, fcntl.LOCK_EX)
                message = refused(*init, cwd=repo, env=env)
            self.assertIn(f"a landing of the run at {first} is running", message)
            self.assertFalse(second.exists())
            self.assert_unchanged(repo, env, first, before)
            ultraclose(*init, cwd=repo, env=env)
            self.assertEqual(sorted(state_of(second)["tasks"]), sorted(self.MOVED))

    def test_failed_move_changes_no_run(self):
        def read_only(repo, first):
            """Keep init from the move of the directory of the approved task.

            The move of a directory into another directory fails when the
            user cannot write the directory. Init moves the directory of
            the inflight task first.
            """
            if os.geteuid() == 0:
                self.skipTest("root moves a directory that it cannot write")
            (first / "tasks" / self.APPROVED).chmod(0o555)

        def unwritable_record(repo, first):
            """Keep init from the record of the run after it moves each task.

            Init writes a new file in the directory of the records, and
            the user cannot write that directory.
            """
            if os.geteuid() == 0:
                self.skipTest("root writes a directory that it cannot write")
            record_of(repo).parent.chmod(0o555)

        def unsaved(repo, first):
            """Keep init from the state file of the earlier run.

            Init saves that state last, after it records the new run,
            through a file with this name.
            """
            (first / "state.json.tmp").mkdir()

        cases = {
            "a task directory that init cannot move": (read_only, "Permission denied"),
            "a record that init cannot write": (
                unwritable_record,
                "init cannot record the new run in",
            ),
            "a state file that init cannot save": (unsaved, "state.json.tmp"),
        }
        for name, (block, cause) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first, _ = self.earlier_run(tmp)
                before = state_of(first)
                env = in_session(env, "second")
                second = Path(tmp, "second").resolve()
                block(repo, first)
                try:
                    message = refused("init", "--run", str(second), cwd=repo, env=env)
                finally:
                    (first / "tasks" / self.APPROVED).chmod(0o755)
                    record_of(repo).parent.chmod(0o755)
                self.assertIn(
                    f"init cannot move the unfinished tasks of the run at {first}",
                    message,
                )
                self.assertIn(cause, message)
                self.assertIn("Those tasks stay in that run.", message)
                self.assertIn("run init again, or pass --force", message)
                self.assertNotIn("cannot record that run again", message)
                self.assertFalse(second.exists())
                # The record still names the earlier run, as the first line
                # of status says.
                self.assert_unchanged(repo, env, first, before)

    def test_record_that_init_cannot_set_back(self):
        with tempfile.TemporaryDirectory() as top:
            # The path of the earlier run holds a space, a quote, and a
            # command substitution, and the shell command of the message
            # still records the path.
            tmp = Path(top, "a b'$(c)")
            tmp.mkdir()
            repo, env, first, _ = self.earlier_run(tmp)
            before = state_of(first)
            env = in_session(env, "second")
            second = Path(tmp, "second").resolve()
            # Init records the new run, and then it cannot save the state
            # of the earlier run. The wrapper loads ultraclose.py and lets
            # only the first record of a run pass.
            (first / "state.json.tmp").mkdir()
            wrapper = Path(tmp, "wrapper.py")
            wrapper.write_text(
                "import importlib.util, sys\n"
                f"spec = importlib.util.spec_from_file_location('u', {str(SCRIPT)!r})\n"
                "script = importlib.util.module_from_spec(spec)\n"
                "spec.loader.exec_module(script)\n"
                "real, calls = script.record_run, []\n"
                "def record_run(repo, run):\n"
                "    calls.append(run)\n"
                "    if len(calls) > 1:\n"
                "        raise OSError('the disk refuses the write')\n"
                "    real(repo, run)\n"
                "script.record_run = record_run\n"
                "script.main()\n"
            )
            message = refused(
                "init", "--run", str(second), cwd=repo, env=env, script=wrapper
            )
            self.assertIn(
                f"init cannot move the unfinished tasks of the run at {first}",
                message,
            )
            self.assertIn("state.json.tmp", message)
            self.assertIn("Those tasks stay in that run.", message)
            record = record_of(repo)
            self.assertIn(
                f"Init also cannot record that run again in {record} (the disk"
                " refuses the write), so run ",
                message,
            )
            # The record names the new run directory, which init removed.
            # So no command finds a run until the caller runs the shell
            # command of the message.
            self.assertFalse(second.exists())
            self.assertEqual(json.loads(record.read_text())["run"], str(second))
            self.assertIn(
                f"{record} names the run at {second}, which holds no state.json",
                refused("status", cwd=repo, env=env),
            )
            self.assertEqual(state_of(first), before)
            for ref in (self.INFLIGHT, self.APPROVED):
                self.assertTrue((first / "tasks" / ref / "task.md").is_file(), ref)
            command = re.search(r"so run (printf .+?) before init\.", message)
            subprocess.run(["sh", "-c", command[1]], cwd=repo, env=env, check=True)
            self.assert_unchanged(repo, env, first, before)
            # After the caller removes the cause, init moves the tasks.
            (first / "state.json.tmp").rmdir()
            ultraclose("init", "--run", str(second), cwd=repo, env=env)
            self.assertEqual(sorted(state_of(second)["tasks"]), sorted(self.MOVED))


class MissingRunTest(unittest.TestCase):
    """A record without a run that a command can read leaves init free to start one."""

    def test_no_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            for command in (["status"], ["next"], ["watch"]):
                with self.subTest(command=command):
                    message = refused(*command, cwd=repo, env=env)
                    self.assertIn(
                        "no run found for this repository, because this host"
                        " records no run of the repository in"
                        f" {Path(RUNS, 'aven-ultraclose')}/",
                        message,
                    )
                    self.assertIn("Start a run with init", message)

    def test_no_directory_of_records(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            del env[RUNS_DIR]
            for command in (["status"], ["init", "--run", str(Path(tmp, "run"))]):
                with self.subTest(command=command):
                    message = refused(*command, cwd=repo, env=env)
                    unset = f"the variable {RUNS_DIR} names no directory"
                    self.assertIn(unset, message)
            self.assertFalse(Path(tmp, "run").exists())

    def test_record_that_the_command_cannot_read(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = first_run(tmp, "inflight", "first")
            record = record_of(repo)
            record.write_text('{"run": ')
            env = in_session(env, "second")
            message = refused("status", cwd=repo, env=env)
            self.assertIn(
                "no run found for this repository, because the command cannot"
                f" read the record {record} (",
                message,
            )
            self.assertNotIn("Traceback", message)
            second = Path(tmp, "second").resolve()
            ultraclose("init", "--run", str(second), cwd=repo, env=env)
            self.assertEqual(json.loads(record.read_text())["run"], str(second))

    def test_run_of_another_host(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = first_run(tmp, "inflight", "first")
            record = record_of(repo)
            held = json.loads(record.read_text())
            record.write_text(json.dumps({**held, "host": "another-host"}))
            # The directory still exists on this host, so the commands
            # take the run.
            status = ultraclose("status", cwd=repo, env=env)
            self.assertEqual(status.splitlines()[0], f"run={first}")
            shutil.rmtree(first)
            env = in_session(env, "second")
            cause = (
                f"the host another-host recorded the run at {first} in {record},"
                " and that directory does not exist on this host"
            )
            for command in (["status"], ["next"], ["config", "--limit", "3"]):
                with self.subTest(command=command):
                    message = refused(*command, cwd=repo, env=env)
                    self.assertIn(
                        f"{cause}, so the run belongs to another host. This host"
                        " has no run of this repository. Start a run with init",
                        message,
                    )
                    self.assertNotIn("no run found", message)
            second = Path(tmp, "second").resolve()
            out = ultraclose("init", "--run", str(second), cwd=repo, env=env)
            self.assertIn(f"replaced a run that init cannot read, because {cause}", out)
            held = json.loads(record.read_text())
            self.assertEqual(held["run"], str(second))
            self.assertEqual(held["host"], socket.gethostname())

    def test_run_directory_that_holds_no_run(self):
        def remove(run):
            shutil.rmtree(run)

        def lose_state(run):
            (run / "state.json").unlink()

        def cut_state(run):
            (run / "state.json").write_text('{"config": {')

        def empty_state(run):
            (run / "state.json").write_text("{}")

        missing = "which holds no state.json"
        unread = "and the command cannot read {}/state.json"
        # name: (what happens to the run directory, what each command
        # says about the directory)
        cases = {
            "a directory that is gone": (remove, missing),
            "a directory without its state file": (lose_state, missing),
            "a state file that ends early": (cut_state, unread),
            "a state file without a config": (empty_state, unread),
        }
        for name, (lose, cause) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first = first_run(tmp, "inflight", "first")
                lose(first)
                env = in_session(env, "second")
                named = f"{record_of(repo)} names the run at {first}, "
                for command in (["status"], ["next"], ["config", "--limit", "3"]):
                    message = refused(*command, cwd=repo, env=env)
                    self.assertIn("no run found for this repository", message)
                    self.assertIn(named + cause.format(first), message)
                    self.assertIn("Start a run with init", message)
                    self.assertNotIn("Traceback", message)
                second = Path(tmp, "second").resolve()
                out = ultraclose("init", "--run", str(second), cwd=repo, env=env)
                self.assertIn(
                    "replaced a run that init cannot read, because "
                    + named
                    + cause.format(first),
                    out,
                )
                self.assertEqual(state_of(second)["tasks"], {})
                assert_fresh(self, second)
                status = ultraclose("status", cwd=repo, env=env)
                self.assertEqual(status.splitlines()[0], f"run={second}")


class RunActionTest(unittest.TestCase):
    """The status and next commands print the next step of the run."""

    def test_status_gives_the_action_of_the_state(self):
        # name: (the state of the one task or None, the session of the run,
        # the session of the status command, what the action holds, what it
        # leaves out)
        setup = str(REFERENCES / "setup.md")
        report = str(REFERENCES / "report.md")
        resume = str(REFERENCES / "resume.md")
        cases = {
            "a run without a task": (None, "first", "first", "Finish the setup", report),
            "a pending task": ("pending", "first", "first", "Run ultraclose.py next", setup),
            "an inflight task": ("inflight", "first", "first", "End the turn", "next"),
            "an approved task": (
                "approved",
                "first",
                "first",
                "ultraclose.py land <ref> --next",
                "Run ultraclose.py next",
            ),
            "the run of another session": ("inflight", "first", "second", resume, "End"),
            "a run that has ended": ("landed", "first", "first", report, resume),
        }
        for name, (state, earlier, later, held, left_out) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, _ = first_run(tmp, state, earlier)
                status = ultraclose("status", cwd=repo, env=in_session(env, later))
                action = status.splitlines()[-1]
                self.assertTrue(action.startswith("ACTION "), action)
                self.assertIn(held, action)
                self.assertNotIn(left_out, action)

    def test_next_keeps_its_list_apart_from_its_action(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = first_run(tmp, "pending", "first")
            empty_commit(repo, env, "init")
            env = in_session(env, "first")
            started = finished("next", cwd=repo, env=env)
            self.assertEqual(len(json.loads(started.stdout)), 1)
            self.assertIn("ACTION Launch one Workflow per object", started.stderr)
            idle = finished("next", cwd=repo, env=env)
            self.assertEqual(json.loads(idle.stdout), [])
            self.assertIn("ACTION No task started. Triage each task", idle.stderr)
            self.assertIn("End the turn", idle.stderr)

    def test_a_pending_task_behind_a_noted_task_is_stuck(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = first_run(tmp, "pending", "first")
            env = in_session(env, "first")
            triage(tmp, repo, env, {"ref": "APP-7KQ0"}, {"ref": REF, "after": ["APP-7KQ0"]})
            ultraclose(*set_args("APP-7KQ0", "noted"), cwd=repo, env=env)
            action = ultraclose("status", cwd=repo, env=env).splitlines()[-1]
            self.assertIn("Note each task of a stuck line", action)


class StatusTest(unittest.TestCase):
    """The status command shows what a later batch of tasks inherits."""

    def test_prints_config(self):
        # name: (the init flags, the shared globs, the models, the check,
        # the health command, the step timeout)
        cases = {
            "the defaults": ([], DEFAULT_SHARED, "none", "none", "none", "60m00s"),
            "a shared glob, models, a check, a health command, and a step timeout": (
                [
                    "--shared",
                    GLOB,
                    # The line names the roles in the order of close-task.js
                    # and the default last, whatever the order of the flags.
                    "--model",
                    f"{DEFAULT_ROLE}={OPUS}",
                    "--model",
                    f"fixer={OPUS}",
                    "--model",
                    f"implementer={FABLE}",
                    "--check",
                    "sh check.sh",
                    "--health",
                    "true",
                    "--step-timeout",
                    "90",
                ],
                DEFAULT_SHARED + [GLOB],
                f"implementer={FABLE} fixer={OPUS} {DEFAULT_ROLE}={OPUS}",
                "sh check.sh",
                "true",
                "1m30s",
            ),
        }
        for name, (flags, shared, models, check, health, timeout) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                ultraclose(
                    "init", "--run", str(Path(tmp, "run")), *flags, cwd=repo, env=env
                )
                lines = ultraclose("status", cwd=repo, env=env).splitlines()
                self.assertIn(f"shared: {' '.join(shared)}", lines)
                self.assertIn(f"models: {models}", lines)
                self.assertIn(f"check: {check}", lines)
                self.assertIn(f"health: {health}", lines)
                self.assertIn(f"step timeout: {timeout}", lines)

    def test_state_without_health_key(self):
        # A run can continue from a state file that init wrote without
        # the health key.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            run = Path(tmp, "run")
            ultraclose("init", "--run", str(run), cwd=repo, env=env)
            st = state_of(run)
            del st["config"]["health"]
            (run / "state.json").write_text(json.dumps(st))
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn("health: none", lines)

    def test_state_without_step_timeout_key(self):
        # A run can continue from a state file that init wrote without
        # the stepTimeout key. That run has the default step timeout.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            run = Path(tmp, "run")
            ultraclose(
                "init", "--run", str(run), "--step-timeout", "90", cwd=repo, env=env
            )
            st = state_of(run)
            del st["config"]["stepTimeout"]
            (run / "state.json").write_text(json.dumps(st))
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn("step timeout: 60m00s", lines)

    def test_marks_ended_run(self):
        # name: (the state of each task, whether status marks the run)
        cases = {"no task": ([], True)}
        cases |= {f"one {s} task": ([s], True) for s in FINISHED}
        cases |= {f"one {s} task": ([s], False) for s in UNFINISHED}
        cases |= {
            f"a landed task and one {s} task": (["landed", s], False)
            for s in UNFINISHED
        }
        for name, (task_states, ended) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                ultraclose("init", "--run", str(Path(tmp, "run")), cwd=repo, env=env)
                refs = [f"APP-000{n}" for n in range(len(task_states))]
                if refs:
                    triage(tmp, repo, env, *({"ref": ref} for ref in refs))
                for ref, task_state in zip(refs, task_states):
                    ultraclose(*set_args(ref, task_state), cwd=repo, env=env)
                lines = ultraclose("status", cwd=repo, env=env).splitlines()
                self.assertEqual(ENDED in lines, ended)

    def test_prints_landing_times(self):
        def landing(n, result, **times):
            return {"ref": f"APP-000{n}", "result": result, "times": times}

        # The medians count the landings that landed a task. The times of
        # the three checks are 80, 90, and 85.4 seconds, and the times of
        # the four commits are 10, 20, 710, and 16 seconds.
        landings = [
            landing(1, "OK", check=80, commit=10),
            landing(2, "CHECKFAIL", check=9000),
            landing(3, "OK", check=90, commit=20),
            landing(4, "COMMITFAIL", check=85, commit=9000),
            landing(5, "OK", commit=710),
            landing(6, "OK", check=85.4, commit=16),
        ]
        # name: (the landings of the run, the lines that status prints)
        cases = {
            "no landing": ([], []),
            "a failed landing gives no median": (
                landings[1:2],
                ["landing APP-0002 CHECKFAIL: check=150m00s"],
            ),
            "the medians and the last five landings": (
                landings,
                [
                    "median landing: check=1m25s commit=18s",
                    "landing APP-0002 CHECKFAIL: check=150m00s",
                    "landing APP-0003 OK: check=1m30s commit=20s",
                    "landing APP-0004 COMMITFAIL: check=1m25s commit=150m00s",
                    "landing APP-0005 OK: commit=11m50s",
                    "landing APP-0006 OK: check=1m25s commit=16s",
                ],
            ),
        }
        for name, (recorded, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                run = Path(tmp, "run")
                ultraclose("init", "--run", str(run), cwd=repo, env=env)
                # The state file of a run has no landings key before the
                # first landing that runs a timed step.
                if recorded:
                    st = state_of(run)
                    st["landings"] = recorded
                    (run / "state.json").write_text(json.dumps(st))
                lines = ultraclose("status", cwd=repo, env=env).splitlines()
                found = [
                    line
                    for line in lines
                    if line.startswith(("median landing", "landing "))
                ]
                self.assertEqual(found, want)


class ConfigTest(unittest.TestCase):
    """The config command changes a run after init."""

    def test_changes_config(self):
        shared = DEFAULT_SHARED + [GLOB]
        # name: (the flags, the config values that change)
        cases = {
            "no flag": ([], {}),
            "--limit": (["--limit", "10"], {"limit": 10}),
            "--rounds": (["--rounds", "4"], {"rounds": 4}),
            "--model names the model of a role": (
                ["--model", f"implementer={FABLE}"],
                {"models": {"reviewer": OPUS, "implementer": FABLE}},
            ),
            "--model names the default model": (
                ["--model", f"{DEFAULT_ROLE}={FABLE}"],
                {"models": {"reviewer": OPUS, DEFAULT_ROLE: FABLE}},
            ),
            "--model changes the model of a role": (
                ["--model", f"reviewer={FABLE}"],
                {"models": {"reviewer": FABLE}},
            ),
            "an empty --model removes the model of a role": (
                ["--model", "reviewer="],
                {"models": {}},
            ),
            "an empty --model of a role without a model": (
                ["--model", "fixer="],
                {},
            ),
            "the last --model of a role applies": (
                ["--model", "fixer=", "--model", f"fixer={FABLE}"],
                {"models": {"reviewer": OPUS, "fixer": FABLE}},
            ),
            "--check": (["--check", "sh other.sh"], {"check": "sh other.sh"}),
            "an empty --check": (["--check", ""], {"check": ""}),
            "--health": (["--health", "true"], {"health": "true"}),
            "an empty --health": (["--health", ""], {"health": ""}),
            "--step-timeout": (["--step-timeout", "120.5"], {"stepTimeout": 120.5}),
            "--disk-floor-gb": (["--disk-floor-gb", "12.5"], {"diskFloorGb": 12.5}),
            "--shared adds a glob": (
                ["--shared", "*/main.go"],
                {"shared": shared + ["*/main.go"]},
            ),
            "--shared keeps one copy of a glob": (["--shared", GLOB], {}),
            "--unshared removes an init glob": (
                ["--unshared", GLOB],
                {"shared": DEFAULT_SHARED},
            ),
            "--unshared removes a default glob": (
                ["--unshared", "*/tests/*"],
                {"shared": [g for g in shared if g != "*/tests/*"]},
            ),
            "several flags": (
                ["--limit", "10", "--shared", "*/main.go", "--unshared", GLOB],
                {"limit": 10, "shared": DEFAULT_SHARED + ["*/main.go"]},
            ),
        }
        for name, (flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                run = Path(tmp, "run")
                configured_run(repo, env, run)
                triage(tmp, repo, env, {"ref": REF})
                before = state_of(run)
                printed = json.loads(ultraclose("config", *flags, cwd=repo, env=env))
                after = state_of(run)
                self.assertEqual(after["config"], {**before["config"], **want})
                self.assertEqual(printed, after["config"])
                self.assertEqual(after["tasks"], before["tasks"])

    def test_refuses_to_remove_absent_glob(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            run = Path(tmp, "run")
            configured_run(repo, env, run)
            before = state_of(run)
            message = refused(
                "config",
                "--limit",
                "10",
                "--unshared",
                "*/absent/*",
                cwd=repo,
                env=env,
            )
            self.assertIn("no shared glob */absent/*", message)
            # The command changes nothing when it refuses one flag.
            self.assertEqual(state_of(run), before)

    def test_refuses_step_timeout_that_is_not_positive_and_finite(self):
        # A landing with a step timeout of 0 stops each step at its start,
        # and a landing with an infinite step timeout stops no step.
        for value in ("0", "-1", "inf", "nan"):
            with self.subTest(value), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                flag = f"--step-timeout={value}"
                run = Path(tmp, "run")
                message = refused("init", "--run", str(run), flag, cwd=repo, env=env)
                self.assertIn("greater than 0", message)
                self.assertFalse(run.exists())
                configured_run(repo, env, run)
                before = state_of(run)
                message = refused("config", flag, cwd=repo, env=env)
                self.assertIn("greater than 0", message)
                self.assertEqual(state_of(run), before)

    def test_next_follows_shared_globs(self):
        # Two tasks edit one file, and the shared glob of the run covers it.
        refs = ["APP-0001", "APP-0002"]
        # name: (the config flags, the tasks that next starts)
        cases = {
            "the run keeps the glob": ([], refs),
            "config removes the glob": (["--unshared", GLOB], refs[:1]),
        }
        for name, (flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = launchable_repo(tmp)
                configured_run(repo, env, Path(tmp, "run"))
                triage(tmp, repo, env, *({"ref": r, "files": [COVERED]} for r in refs))
                ultraclose("config", *flags, cwd=repo, env=env)
                started = json.loads(ultraclose("next", cwd=repo, env=env))
                self.assertEqual([t["task"]["ref"] for t in started], want)


def model_flags(models):
    """One --model flag per role of the given models."""
    return [f"--model={role}={model}" for role, model in models.items()]


class ModelTest(unittest.TestCase):
    """A run names the model that the agents of each role run on.

    Each Workflow input carries the model of each role, and close-task.js
    starts each agent on the model of its role. The agents of a role
    without a model follow the session model.
    """

    def test_input_names_model_of_each_role(self):
        # name: (the models of the init flags, the models field of each
        # Workflow input)
        cases = {
            "no flag": ({}, {}),
            "one role": ({"implementer": FABLE}, {"implementer": FABLE}),
            "every role": (
                {role: f"model-of-{role}" for role in ROLES},
                {role: f"model-of-{role}" for role in ROLES},
            ),
            "the default covers every role": (
                {DEFAULT_ROLE: OPUS},
                dict.fromkeys(ROLES, OPUS),
            ),
            "the default covers each role without a model of its own": (
                {"implementer": FABLE, DEFAULT_ROLE: OPUS},
                {**dict.fromkeys(ROLES, OPUS), "implementer": FABLE},
            ),
            "the default comes first": (
                {DEFAULT_ROLE: OPUS, "narrow": FABLE},
                {**dict.fromkeys(ROLES, OPUS), "narrow": FABLE},
            ),
            "an empty model names no model": ({"reviewer": ""}, {}),
            "the spaces around a model do not count": (
                {"reviewer": f" {OPUS} "},
                {"reviewer": OPUS},
            ),
        }
        for name, (flagged, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp, flags=model_flags(flagged))
                self.assertEqual(launch["models"], want)
                # A relaunch runs on the models of the run.
                relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
                self.assertEqual(relaunch["models"], want)

    def test_config_changes_models_of_later_launches(self):
        first = {"implementer": FABLE, DEFAULT_ROLE: OPUS}
        # name: (the config flags, the models field of the next Workflow
        # input)
        cases = {
            "no flag": ([], {**dict.fromkeys(ROLES, OPUS), "implementer": FABLE}),
            "a role gets a model of its own": (
                [f"--model=fixer={FABLE}"],
                {**dict.fromkeys(ROLES, OPUS), "implementer": FABLE, "fixer": FABLE},
            ),
            "a role without a model of its own takes the default": (
                ["--model=implementer="],
                dict.fromkeys(ROLES, OPUS),
            ),
            # A new default leaves each role with a model of its own on
            # that model. Arguments that name a model for every agent
            # also remove the model of each such role.
            "a new default": (
                [f"--model={DEFAULT_ROLE}={NEW}"],
                {**dict.fromkeys(ROLES, NEW), "implementer": FABLE},
            ),
            "a new default for every role": (
                [f"--model={DEFAULT_ROLE}={NEW}", "--model=implementer="],
                dict.fromkeys(ROLES, NEW),
            ),
            "a run without a default": (
                [f"--model={DEFAULT_ROLE}="],
                {"implementer": FABLE},
            ),
            "a run without a model": (
                ["--model=implementer=", f"--model={DEFAULT_ROLE}="],
                {},
            ),
        }
        for name, (flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp, flags=model_flags(first))
                ultraclose("config", *flags, cwd=repo, env=env)
                relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
                self.assertEqual(relaunch["models"], want)
                # The rest of the input matches the first launch.
                del relaunch["task"]["resume"]
                self.assertEqual({**relaunch, "models": launch["models"]}, launch)

    def test_refuses_model_flag_without_role_or_model_name(self):
        values = {
            "no model": "reviewer",
            "no role": f"={OPUS}",
            "a role that close-task.js does not have": f"review={OPUS}",
            "a role in capitals": f"Reviewer={OPUS}",
            "a model of two words": "reviewer=claude opus",
        }
        for name, value in values.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                run = Path(tmp, "run")
                flag = f"--model={value}"
                message = refused("init", "--run", str(run), flag, cwd=repo, env=env)
                self.assertIn("give ROLE=MODEL", message)
                self.assertFalse(run.exists())
                configured_run(repo, env, run)
                before = state_of(run)
                message = refused("config", flag, cwd=repo, env=env)
                self.assertIn("give ROLE=MODEL", message)
                # The message names each role that a flag can hold.
                for role in (*ROLES, DEFAULT_ROLE):
                    self.assertIn(role, message)
                self.assertEqual(state_of(run), before)

    def test_help_names_roles(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            for command in ("init", "config"):
                with self.subTest(command):
                    text = ultraclose(command, "--help", cwd=repo, env=env)
                    text = " ".join(text.split())
                    self.assertIn("--model ROLE=MODEL", text)
                    self.assertIn(
                        f"ROLE is one of {', '.join(ROLES)}, or {DEFAULT_ROLE}", text
                    )
                    self.assertIn("follow the session model", text)

    def test_state_without_models_key(self):
        # A run can continue from a state file that init wrote without
        # the models key. That run names no model.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            run = Path(tmp, "run")
            ultraclose(
                "init", "--run", str(run), f"--model=fixer={FABLE}", cwd=repo, env=env
            )
            triage(tmp, repo, env, {"ref": REF})
            st = state_of(run)
            del st["config"]["models"]
            (run / "state.json").write_text(json.dumps(st))
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn("models: none", lines)
            launch = json.loads(ultraclose("next", cwd=repo, env=env))[0]
            self.assertEqual(launch["models"], {})
            ultraclose("config", f"--model=reviewer={OPUS}", cwd=repo, env=env)
            self.assertEqual(state_of(run)["config"]["models"], {"reviewer": OPUS})
            relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            self.assertEqual(relaunch["models"], {"reviewer": OPUS})


class DiskTest(unittest.TestCase):
    """A run watches the free space of the file systems of its disk paths."""

    def test_init_sets_floors(self):
        # Each flag names a path by its key in braces.
        # name: (the init flags, the floor in GB, the percent floor of each
        # path by its key, the disk paths by their keys)
        cases = {
            "no flag": ([], 30, {}, ["repo", "home"]),
            "both flags": (
                ["--disk-floor-gb", "12.5", "--disk-floor-percent", "{home}=25"],
                12.5,
                {"home": 25},
                ["repo", "home"],
            ),
            "a percent floor adds its path": (
                ["--disk-floor-percent", "{cache}=25"],
                30,
                {"cache": 25},
                ["repo", "home", "cache"],
            ),
            "a percent floor for each path": (
                ["--disk-floor-percent", "{home}=10"]
                + ["--disk-floor-percent", "{cache}=25"],
                30,
                {"home": 10, "cache": 25},
                ["repo", "home", "cache"],
            ),
            "the last flag of a path applies": (
                ["--disk-floor-percent", "{cache}=25"]
                + ["--disk-floor-percent", "{cache}=12.5"],
                30,
                {"cache": 12.5},
                ["repo", "home", "cache"],
            ),
            "a floor of 0 percent sets no floor and adds no path": (
                ["--disk-floor-percent", "{cache}=0"],
                30,
                {},
                ["repo", "home"],
            ),
            "the last = of a flag ends its path": (
                ["--disk-floor-percent", "{equals}=25"],
                30,
                {"equals": 25},
                ["repo", "home", "equals"],
            ),
        }
        for name, (flags, gb, percents, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, home = home_repo(tmp)
                paths = {"home": str(home)}
                for key, directory in (("cache", "cache"), ("equals", "a=b")):
                    paths[key] = str(Path(tmp, directory))
                    Path(paths[key]).mkdir()
                run = Path(tmp, "run")
                flags = [flag.format(**paths) for flag in flags]
                ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
                config = state_of(run)["config"]
                paths["repo"] = config["repo"]
                self.assertEqual(config["diskFloorGb"], gb)
                self.assertEqual(
                    config["diskFloorPercent"],
                    {paths[key]: n for key, n in percents.items()},
                )
                self.assertEqual(config["diskPaths"], [paths[key] for key in want])

    def test_init_sets_disk_paths(self):
        # name: (the path of each --disk-path flag, the disk paths of the run)
        cases = {
            "no flag keeps the defaults": ([], ["repo", "home"]),
            "a flag adds to the defaults": (["cache"], ["repo", "home", "cache"]),
            "flags keep their order": (
                ["other", "cache"],
                ["repo", "home", "other", "cache"],
            ),
            "a default path appears once": (
                ["home", "cache"],
                ["repo", "home", "cache"],
            ),
            "a relative path": (["../cache"], ["repo", "home", "cache"]),
        }
        for name, (flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, home = home_repo(tmp)
                for directory in ("cache", "other"):
                    Path(tmp, directory).mkdir()
                run = Path(tmp, "run")
                args = ["init", "--run", str(run)]
                for flag in flags:
                    path = flag if flag.startswith(".") else str(Path(tmp, flag))
                    args += ["--disk-path", path]
                ultraclose(*args, cwd=repo, env=env)
                config = state_of(run)["config"]
                # The run names the repository by the path that git prints.
                root = Path(config["repo"]).parent
                paths = {"repo": config["repo"], "home": str(home)}
                paths |= {d: str(root / d) for d in ("cache", "other")}
                # A temporary directory can sit behind a symbolic link.
                self.assertEqual(
                    [os.path.realpath(p) for p in config["diskPaths"]],
                    [os.path.realpath(paths[key]) for key in want],
                )

    def test_init_without_home_directory(self):
        # The home directory of the environment does not exist, so the run
        # watches only the repository.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            env["HOME"] = str(Path(tmp, "absent"))
            run = Path(tmp, "run")
            flags = ["--disk-floor-gb", "0"]
            ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
            config = state_of(run)["config"]
            self.assertEqual(config["diskPaths"], [config["repo"]])
            # The watch command measures the repository, so it does not
            # report a path that it cannot measure.
            [text] = disk_texts(repo, env)
            found = DISK_TEXT.fullmatch(text)
            self.assertTrue(found, text)
            self.assertEqual(found["path"], config["repo"])
            self.assertEqual(watched(repo, env), [WATCH_ENDED])

    def test_init_refuses_bad_disk_flags(self):
        # Each flag names the home directory as {home}.
        # name: (the flags, a part of the message)
        cases = {
            "a disk path that does not exist": (
                ["--disk-path", "absent"],
                "absent does not exist",
            ),
            "a percent floor of a path that does not exist": (
                ["--disk-floor-percent", "absent=25"],
                "absent does not exist",
            ),
            "a percent floor without a path": (
                ["--disk-floor-percent", "25"],
                "give PATH=N",
            ),
            "a percent floor with an empty path": (
                ["--disk-floor-percent", "=25"],
                "give PATH=N",
            ),
            "a floor of more than 100 percent": (
                ["--disk-floor-percent", "{home}=100.5"],
                "between 0 and 100",
            ),
            "a floor of less than 0 percent": (
                ["--disk-floor-percent", "{home}=-1"],
                "between 0 and 100",
            ),
        }
        for name, (flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, home = home_repo(tmp)
                flags = [flag.format(home=home) for flag in flags]
                run = Path(tmp, "run")
                message = refused("init", "--run", str(run), *flags, cwd=repo, env=env)
                self.assertIn(want, message)
                self.assertFalse(run.exists())

    def disk_run(self, tmp):
        """Start a run that watches the default paths and a cache directory.

        Return the repository, the environment, the run directory, and
        each disk path by its name.
        """
        repo, env, home = home_repo(tmp)
        cache, run = Path(tmp, "cache"), Path(tmp, "run")
        cache.mkdir()
        ultraclose(
            "init",
            "--run",
            str(run),
            "--disk-floor-gb",
            "0",
            "--disk-path",
            str(cache),
            cwd=repo,
            env=env,
        )
        paths = {
            "repo": state_of(run)["config"]["repo"],
            "home": str(home),
            "cache": str(cache),
            "other": str(Path(tmp, "other")),
        }
        Path(paths["other"]).mkdir()
        return repo, env, run, paths

    def test_config_changes_disk_paths(self):
        # name: (the paths that --disk-path adds, the paths that
        # --no-disk-path removes, the disk paths of the run afterward)
        cases = {
            "--disk-path adds a path": (
                ["other"],
                [],
                ["repo", "home", "cache", "other"],
            ),
            "--disk-path keeps one copy of a path": (
                ["cache"],
                [],
                ["repo", "home", "cache"],
            ),
            "--no-disk-path removes an init path": ([], ["cache"], ["repo", "home"]),
            "--no-disk-path removes a default path": (
                [],
                ["home"],
                ["repo", "cache"],
            ),
            "both flags": (["other"], ["repo", "cache"], ["home", "other"]),
        }
        for name, (added, removed, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run, paths = self.disk_run(tmp)
                before = state_of(run)
                # The command removes a path that no directory holds anymore.
                if "cache" in removed:
                    Path(paths["cache"]).rmdir()
                flags = []
                for key in added:
                    flags += ["--disk-path", paths[key]]
                for key in removed:
                    flags += ["--no-disk-path", paths[key]]
                printed = json.loads(ultraclose("config", *flags, cwd=repo, env=env))
                after = state_of(run)
                self.assertEqual(
                    after["config"],
                    {**before["config"], "diskPaths": [paths[key] for key in want]},
                )
                self.assertEqual(printed, after["config"])

    def test_config_changes_percent_floors(self):
        # Each case starts from a run with a percent floor of 25 for the
        # cache directory. Each flag names a path by its key in braces.
        # name: (the flags, the percent floor of each path by its key, the
        # disk paths by their keys)
        cases = {
            "a floor for another disk path": (
                ["--disk-floor-percent", "{home}=10"],
                {"cache": 25, "home": 10},
                ["repo", "home", "cache"],
            ),
            "a floor adds its path": (
                ["--disk-floor-percent", "{other}=10"],
                {"cache": 25, "other": 10},
                ["repo", "home", "cache", "other"],
            ),
            "a floor replaces the floor of its path": (
                ["--disk-floor-percent", "{cache}=12.5"],
                {"cache": 12.5},
                ["repo", "home", "cache"],
            ),
            "a floor of 0 percent removes the floor and keeps the path": (
                ["--disk-floor-percent", "{cache}=0"],
                {},
                ["repo", "home", "cache"],
            ),
            "a floor of 0 percent adds no path": (
                ["--disk-floor-percent", "{other}=0"],
                {"cache": 25},
                ["repo", "home", "cache"],
            ),
            "--no-disk-path removes the floor of its path": (
                ["--no-disk-path", "{cache}"],
                {},
                ["repo", "home"],
            ),
            "--no-disk-path wins over a floor of its path": (
                ["--disk-floor-percent", "{cache}=10", "--no-disk-path", "{cache}"],
                {},
                ["repo", "home"],
            ),
            "another flag keeps the floors": (
                ["--disk-floor-gb", "12.5"],
                {"cache": 25},
                ["repo", "home", "cache"],
            ),
        }
        for name, (flags, percents, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run, paths = self.disk_run(tmp)
                floor = ["--disk-floor-percent", f"{paths['cache']}=25"]
                ultraclose("config", *floor, cwd=repo, env=env)
                before = state_of(run)
                self.assertEqual(
                    before["config"]["diskFloorPercent"], {paths["cache"]: 25}
                )
                flags = [flag.format(**paths) for flag in flags]
                printed = json.loads(ultraclose("config", *flags, cwd=repo, env=env))
                after = state_of(run)
                changed = {
                    "diskFloorPercent": {paths[key]: n for key, n in percents.items()},
                    "diskPaths": [paths[key] for key in want],
                }
                if "--disk-floor-gb" in flags:
                    changed["diskFloorGb"] = 12.5
                self.assertEqual(after["config"], {**before["config"], **changed})
                self.assertEqual(printed, after["config"])

    def test_config_refuses_bad_disk_flags(self):
        # name: (the flags, a part of the message)
        cases = {
            "a disk path that does not exist": (
                ["--disk-path", "absent"],
                "absent does not exist",
            ),
            "a path that the run does not watch": (
                ["--no-disk-path", "absent"],
                "no disk path",
            ),
            "a percent floor without a path": (
                ["--disk-floor-percent", "25"],
                "give PATH=N",
            ),
            "a floor of more than 100 percent": (
                ["--disk-floor-percent", "{cache}=100.5"],
                "between 0 and 100",
            ),
        }
        for name, (flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run, paths = self.disk_run(tmp)
                flags = [flag.format(**paths) for flag in flags]
                before = state_of(run)
                message = refused("config", "--limit", "10", *flags, cwd=repo, env=env)
                self.assertIn(want, message)
                # The command changes nothing when it refuses one flag.
                self.assertEqual(state_of(run), before)

    def test_floors(self):
        with tempfile.TemporaryDirectory() as tmp:
            usage = shutil.disk_usage(tmp)
        size, free = usage.total / 2**30, usage.free / 2**30
        share = 100 * free / size
        # The free space changes during the test, and so does the size of
        # some file systems. Each floor that the free space meets is half
        # of the free space, and each other floor is far more than the
        # free space. The test allows 1 GB between each size that it
        # computes and the size that a command prints.
        met_gb, unmet_gb = free / 2, 2 * free + 1
        met_share, unmet_share = share / 2, (share + 100) / 2
        # name: (the floor in GB, the percent floor of the home directory,
        # whether the file system is low)
        cases = {
            "no floor": (0, 0, False),
            "a floor in GB that the free space meets": (met_gb, 0, False),
            "a floor in GB that the free space does not meet": (unmet_gb, 0, True),
            "a floor in percent that the free space meets": (0, met_share, False),
            "a floor in percent that the free space does not meet": (
                0,
                unmet_share,
                True,
            ),
            "two floors that the free space meets": (met_gb, met_share / 2, False),
            "the floor in GB is the higher floor": (unmet_gb, met_share, True),
            "the floor in percent is the higher floor": (met_gb, unmet_share, True),
        }
        for name, (gb, percent, low) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, home = home_repo(tmp)
                run = Path(tmp, "run")
                ultraclose(
                    "init",
                    "--run",
                    str(run),
                    "--disk-floor-gb",
                    repr(gb),
                    "--disk-floor-percent",
                    f"{home}={percent!r}",
                    cwd=repo,
                    env=env,
                )
                # The repository and the home directory share a file
                # system, so status prints one line. The line names the
                # home directory when its percent floor is the higher
                # floor. No case puts the two floors near each other.
                by = str(home) if size * percent / 100 > gb else None
                [text] = disk_texts(repo, env)
                found = DISK_TEXT.fullmatch(text)
                self.assertTrue(found, text)
                self.assertEqual(found["path"], state_of(run)["config"]["repo"])
                self.assertAlmostEqual(int(found["size"]), size, delta=1)
                floor = max(gb, size * percent / 100)
                self.assertAlmostEqual(int(found["floor"]), floor, delta=1)
                self.assertEqual(found["low"] == LOW, low)
                self.assertEqual(found["by"], by)
                # The run holds no task, so the watch command exits with
                # the ENDED line. The DISK line of a low file system
                # comes first.
                *reported, last = watched(repo, env)
                self.assertEqual(last, WATCH_ENDED)
                self.assertEqual(len(reported), low)
                for line in reported:
                    found = DISK_TEXT.fullmatch(line.removeprefix("DISK "))
                    self.assertTrue(line.startswith("DISK ") and found, line)
                    self.assertEqual(found["low"], LOW)
                    self.assertAlmostEqual(int(found["floor"]), floor, delta=1)
                    self.assertEqual(found["by"], by)

    def test_highest_percent_floor_of_file_system(self):
        # The home directory and the cache directory share the file system
        # of the temporary directory, and each has a percent floor.
        # name: (the percent floor of the home directory, the percent
        # floor of the cache directory, the key of the path whose floor
        # applies)
        cases = {
            "the later path has the higher floor": (1, 100, "cache"),
            "the earlier path has the higher floor": (100, 1, "home"),
        }
        for name, (home_percent, cache_percent, key) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, home = home_repo(tmp)
                paths = {"home": str(home), "cache": str(Path(tmp, "cache"))}
                Path(paths["cache"]).mkdir()
                flags = ["--disk-floor-gb", "0"]
                flags += ["--disk-floor-percent", f"{paths['home']}={home_percent}"]
                flags += ["--disk-floor-percent", f"{paths['cache']}={cache_percent}"]
                run = Path(tmp, "run")
                ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
                [text] = disk_texts(repo, env)
                found = DISK_TEXT.fullmatch(text)
                self.assertTrue(found, text)
                # Some of the file system is in use, so its free space is
                # less than the floor of 100 percent.
                self.assertEqual(
                    (found["path"], found["low"], found["by"], found["percent"]),
                    (state_of(run)["config"]["repo"], LOW, paths[key], "100"),
                )
                self.assertAlmostEqual(int(found["floor"]), int(found["size"]), delta=1)

    def test_percent_floor_applies_to_its_file_system(self):
        # The home directory sits on the file system of the temporary
        # directory and has a percent floor that no file system meets. The
        # other path sits on another file system and has no percent floor.
        with tempfile.TemporaryDirectory() as tmp:
            other = other_file_system(tmp)
            if other is None:
                self.skipTest("no path sits on another file system")
            repo, env, home = home_repo(tmp)
            run = Path(tmp, "run")
            flags = ["--disk-floor-gb", "0", "--disk-path", other]
            flags += ["--disk-floor-percent", f"{home}=100"]
            ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
            texts = disk_texts(repo, env)
            found = [DISK_TEXT.fullmatch(text) for text in texts]
            self.assertTrue(all(found), texts)
            self.assertEqual(
                [(f["path"], f["low"], f["by"], f["floor"]) for f in found[1:]],
                [(other, "floor", None, "0")],
            )
            self.assertEqual(
                (found[0]["path"], found[0]["low"], found[0]["by"]),
                (state_of(run)["config"]["repo"], LOW, str(home)),
            )
            self.assertEqual(watched(repo, env), [f"DISK {texts[0]}", WATCH_ENDED])

    def test_file_system_without_size(self):
        # The proc file system of Linux reports a size of 0.
        if not os.path.isdir("/proc") or shutil.disk_usage("/proc").total:
            self.skipTest("no /proc file system with a size of 0")
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = home_repo(tmp)
            run = Path(tmp, "run")
            flags = ["--disk-floor-gb", "0", "--disk-path", "/proc"]
            ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
            texts = disk_texts(repo, env)
            self.assertEqual(len(texts), 2, texts)
            found = DISK_TEXT.fullmatch(texts[0])
            self.assertTrue(found, texts)
            self.assertEqual(found["path"], state_of(run)["config"]["repo"])
            self.assertEqual(texts[1], "/proc: 0 GB free of 0 GB (0%), floor 0 GB")
            self.assertEqual(watched(repo, env), [WATCH_ENDED])

    def test_one_line_per_file_system(self):
        # The disk paths of the run share one file system.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _, paths = self.disk_run(tmp)
            for first in ("repo", "home", "cache"):
                # The line names the first disk path of the file system.
                [text] = disk_texts(repo, env)
                self.assertEqual(DISK_TEXT.fullmatch(text)["path"], paths[first])
                ultraclose("config", "--no-disk-path", paths[first], cwd=repo, env=env)
            # A run without a disk path still watches the file system of
            # the work clones, which lie in RUNS.
            [text] = disk_texts(repo, env)
            self.assertEqual(DISK_TEXT.fullmatch(text)["path"], RUNS)
            self.assertEqual(watched(repo, env), [WATCH_ENDED])

    def test_one_line_per_file_system_on_each_device(self):
        # The repository and the home directory share the file system of
        # the temporary directory. The third disk path sits on another
        # file system, so status prints a line for each of the two.
        with tempfile.TemporaryDirectory() as tmp:
            other = other_file_system(tmp)
            if other is None:
                self.skipTest("no path sits on another file system")
            repo, env, _ = home_repo(tmp)
            run = Path(tmp, "run")
            flags = ["--disk-floor-gb", "0", "--disk-path", other]
            ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
            texts = disk_texts(repo, env)
            found = [DISK_TEXT.fullmatch(text) for text in texts]
            self.assertTrue(all(found), texts)
            self.assertEqual(
                [(f["path"], f["low"]) for f in found],
                [(state_of(run)["config"]["repo"], "floor"), (other, "floor")],
            )
            self.assertEqual(watched(repo, env), [WATCH_ENDED])

    def test_reports_path_that_it_cannot_measure(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _, paths = self.disk_run(tmp)
            Path(paths["cache"]).rmdir()
            measured, failed = disk_texts(repo, env)
            self.assertTrue(DISK_TEXT.fullmatch(measured), measured)
            start = f"{paths['cache']}: cannot measure the free space, "
            self.assertTrue(failed.startswith(start), failed)
            # The watch command reports the path of a file system that it
            # cannot measure.
            self.assertEqual(watched(repo, env), [f"DISK {failed}", WATCH_ENDED])

    def test_state_without_disk_keys(self):
        # A run can continue from a state file that init wrote without
        # the percent floor and the disk paths.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, run, paths = self.disk_run(tmp)
            st = state_of(run)
            del st["config"]["diskFloorPercent"], st["config"]["diskPaths"]
            (run / "state.json").write_text(json.dumps(st))
            [text] = disk_texts(repo, env)
            found = DISK_TEXT.fullmatch(text)
            self.assertEqual(
                (found["path"], found["low"], found["floor"]),
                (paths["repo"], "floor", "0"),
            )
            self.assertEqual(watched(repo, env), [WATCH_ENDED])
            # The run watches the default paths with no percent floor, and
            # config adds to them.
            flags = ["--disk-path", paths["other"]]
            flags += ["--disk-floor-percent", f"{paths['home']}=25"]
            printed = json.loads(ultraclose("config", *flags, cwd=repo, env=env))
            self.assertEqual(
                printed["diskPaths"], [paths["repo"], paths["home"], paths["other"]]
            )
            self.assertEqual(printed["diskFloorPercent"], {paths["home"]: 25})


class WatchTest(unittest.TestCase):
    """The watch command runs until a file system is low or the run ends."""

    def start(self, tmp, task_state, *flags):
        """Start a run that has no floor and one task in the given state.

        The init command of the run takes the given flags as well.
        """
        repo, env, _ = home_repo(tmp)
        ultraclose(
            "init",
            "--run",
            str(Path(tmp, "run")),
            "--disk-floor-gb",
            "0",
            *flags,
            cwd=repo,
            env=env,
        )
        triage(tmp, repo, env, {"ref": REF})
        ultraclose(*set_args(REF, task_state), cwd=repo, env=env)
        return repo, env

    def exit_after(self, repo, env, *command):
        """Start watch, and run a command when watch has kept running.

        Return the lines that watch prints before it exits.
        """
        with watching(repo, env) as p:
            try:
                with self.assertRaises(subprocess.TimeoutExpired):
                    p.wait(timeout=0.5)
                ultraclose(*command, cwd=repo, env=env)
                out, _ = p.communicate(timeout=60)
            finally:
                p.kill()
        self.assertEqual(p.returncode, 0)
        return out.splitlines()

    def test_exits_when_run_ends(self):
        # Each pair holds a state that keeps the run from its end, and a
        # state that ends the run.
        for unfinished, done in zip(UNFINISHED, itertools.cycle(FINISHED)):
            with self.subTest(unfinished), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start(tmp, unfinished)
                lines = self.exit_after(repo, env, *set_args(REF, done))
                self.assertEqual(lines, [WATCH_ENDED])

    def test_exits_when_file_system_runs_low(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start(tmp, "inflight")
            # No file system has this much free space.
            flags = ["--disk-floor-gb", "1e12"]
            [line] = self.exit_after(repo, env, "config", *flags)
            found = DISK_TEXT.fullmatch(line.removeprefix("DISK "))
            self.assertTrue(line.startswith("DISK ") and found, line)
            self.assertEqual(found["low"], LOW)

    def test_prints_line_for_each_low_file_system(self):
        # The repository and the other path sit on two file systems, and
        # both run low when config raises the floor.
        with tempfile.TemporaryDirectory() as tmp:
            other = other_file_system(tmp)
            if other is None:
                self.skipTest("no path sits on another file system")
            repo, env = self.start(tmp, "inflight", "--disk-path", other)
            flags = ["--disk-floor-gb", "1e12"]
            lines = self.exit_after(repo, env, "config", *flags)
            found = [DISK_TEXT.fullmatch(line.removeprefix("DISK ")) for line in lines]
            self.assertTrue(
                all(line.startswith("DISK ") for line in lines) and all(found), lines
            )
            self.assertEqual(
                [(f["path"], f["low"]) for f in found],
                [(state_of(Path(tmp, "run"))["config"]["repo"], LOW), (other, LOW)],
            )

    def test_refuses_interval_that_is_not_positive_and_finite(self):
        # A watch command that accepts a negative or an infinite interval
        # fails at its first wait. One that accepts an interval of 0
        # measures without a wait, and the run holds a pending task, so it
        # keeps running until the timeout.
        for flags in (
            ["--interval", "0"],
            ["--interval=-1"],
            ["--interval=inf"],
            ["--interval=nan"],
        ):
            with self.subTest(flags), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start(tmp, "pending")
                message = refused("watch", *flags, cwd=repo, env=env, timeout=60)
                self.assertIn("greater than 0", message)


def unmatched_globs(stderr):
    """The shared globs that the warnings on a standard error name."""
    start, end = "warning: the shared glob ", " matches no file of any task"
    return [
        line.removeprefix(start).removesuffix(end)
        for line in stderr.splitlines()
        if line.startswith(start) and line.endswith(end)
    ]


class SharedGlobTest(unittest.TestCase):
    """A shared glob matches "/" plus the path of a file."""

    def assert_warns(self, stderr, globs):
        """The standard error holds one warning per glob, and then the rule."""
        self.assertEqual(unmatched_globs(stderr), globs)
        if globs:
            self.assertIn(ROOT_GLOB, stderr.splitlines()[-1])
        else:
            self.assertEqual(stderr, "")

    def test_glob_matches_slash_plus_path(self):
        # Two tasks edit one file. They start together when the shared
        # glob matches the file, and triage warns about the glob when it
        # does not.
        refs = ["APP-0001", "APP-0002"]
        # name: (the shared glob, the file, whether the glob matches it)
        cases = {
            "a leading slash and the root file": ("/README.md", "README.md", True),
            "a leading slash and a nested file": (
                "/README.md",
                "docs/README.md",
                False,
            ),
            "a leading star and the root file": ("*/README.md", "README.md", True),
            "a leading star and a nested file": (
                "*/README.md",
                "docs/README.md",
                True,
            ),
            "a bare name and the root file": ("README.md", "README.md", False),
            "a bare path and a nested file": (
                "docs/README.md",
                "docs/README.md",
                False,
            ),
        }
        for name, (glob, file, matched) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = launchable_repo(tmp)
                run = str(Path(tmp, "run"))
                ultraclose("init", "--run", run, "--shared", glob, cwd=repo, env=env)
                stderr = triage(
                    tmp, repo, env, *({"ref": r, "files": [file]} for r in refs)
                )
                self.assert_warns(stderr, [] if matched else [glob])
                started = json.loads(ultraclose("next", cwd=repo, env=env))
                self.assertEqual(
                    [t["task"]["ref"] for t in started], refs if matched else refs[:1]
                )

    def test_triage_warns_about_unmatched_globs(self):
        # name: (the init --shared globs, the files of each task of each
        # triage, the globs that the last triage warns about)
        cases = {
            "no --shared flag": ([], [[["pkg/a.go"]]], []),
            "a default glob as a flag": (["*/tests/*"], [[["pkg/a.go"]]], []),
            "one glob of two matches no file": (
                ["README.md", "*/docs/*"],
                [[["docs/a.md"], ["README.md"]]],
                ["README.md"],
            ),
            "two globs match no file": (
                ["README.md", "docs/*"],
                [[["docs/a.md", "README.md"]]],
                ["README.md", "docs/*"],
            ),
            "a task without a file": (["/README.md"], [[[]]], ["/README.md"]),
            "a file of an earlier triage": (
                ["/README.md"],
                [[["README.md"]], [["pkg/a.go"]]],
                [],
            ),
            "a run without a task": (["README.md"], [[]], []),
        }
        for name, (globs, triages, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                args = ["init", "--run", str(Path(tmp, "run"))]
                for glob in globs:
                    args += ["--shared", glob]
                ultraclose(*args, cwd=repo, env=env)
                n = 0
                for tasks in triages:
                    rows = []
                    for files in tasks:
                        rows.append({"ref": f"APP-000{n}", "files": files})
                        n += 1
                    stderr = triage(tmp, repo, env, *rows)
                self.assert_warns(stderr, want)

    def test_config_warns_about_unmatched_glob_that_it_adds(self):
        # The shared glob of a configured run matches no file of the task.
        # name: (the files of the task, or None for a run without a task,
        # the config flags, the globs that config warns about)
        cases = {
            "--shared adds a glob that matches no file": (
                ["README.md"],
                ["--shared", "README.md"],
                ["README.md"],
            ),
            "--shared adds a glob that matches a file": (
                ["README.md"],
                ["--shared", "/README.md"],
                [],
            ),
            "--shared names a glob of init": (
                ["README.md"],
                ["--shared", GLOB],
                [GLOB],
            ),
            "--unshared removes the glob that --shared names": (
                ["README.md"],
                ["--shared", GLOB, "--unshared", GLOB],
                [],
            ),
            "no --shared flag": (["README.md"], ["--limit", "3"], []),
            "a run without a task": (None, ["--shared", "README.md"], []),
        }
        for name, (files, flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                run = Path(tmp, "run")
                configured_run(repo, env, run)
                if files is not None:
                    triage(tmp, repo, env, {"ref": REF, "files": files})
                p = finished("config", *flags, cwd=repo, env=env)
                self.assert_warns(p.stderr, want)
                # The standard output holds only the config.
                self.assertEqual(json.loads(p.stdout), state_of(run)["config"])

    def test_help_states_rule(self):
        for args in (["init", "--help"], ["config", "--help"]):
            with self.subTest(" ".join(args)), tempfile.TemporaryDirectory() as tmp:
                text = ultraclose(*args, cwd=tmp, env=clean_env())
                # The help wraps its lines at the width of the terminal.
                self.assertIn(ROOT_GLOB, " ".join(text.split()))


class DependencyTest(unittest.TestCase):
    """The triage command adds each open aven dependency to an after list."""

    def test_triage_adds_open_dependencies(self):
        # name: (the after list of the row, or None for a row without one,
        # the dependencies that aven reports, the after list of the task)
        cases = {
            "no dependency": (None, {}, []),
            "an open dependency": (
                None,
                {"unresolved": ["APP-0001"]},
                ["APP-0001"],
            ),
            "two open dependencies": (
                None,
                {"unresolved": ["APP-0002", "APP-0001"]},
                ["APP-0002", "APP-0001"],
            ),
            "a resolved dependency": (None, {"resolved": ["APP-0001"]}, []),
            "an open and a resolved dependency": (
                None,
                {"unresolved": ["APP-0001"], "resolved": ["APP-0002"]},
                ["APP-0001"],
            ),
            "a task that waits for the task": (None, {"blocks": ["APP-0001"]}, []),
            "an order that only the row names": (
                ["APP-0003"],
                {"unresolved": ["APP-0001"]},
                ["APP-0003", "APP-0001"],
            ),
            "a dependency that the row also names": (
                ["APP-0001"],
                {"unresolved": ["APP-0001"]},
                ["APP-0001"],
            ),
        }
        for name, (after, reported, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                run = Path(tmp, "run")
                ultraclose("init", "--run", str(run), cwd=repo, env=env)
                aven_dependencies(env, REF, **reported)
                row = {"ref": REF} if after is None else {"ref": REF, "after": after}
                triage(tmp, repo, env, row)
                self.assertEqual(state_of(run)["tasks"][REF]["after"], want)

    def test_later_triage_reads_dependencies_again(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            run = Path(tmp, "run")
            ultraclose("init", "--run", str(run), cwd=repo, env=env)
            aven_dependencies(env, REF, unresolved=["APP-0001"])
            triage(tmp, repo, env, {"ref": REF})
            self.assertEqual(state_of(run)["tasks"][REF]["after"], ["APP-0001"])
            # The first dependency is done, and the task gains a second one.
            aven_dependencies(env, REF, unresolved=["APP-0002"], resolved=["APP-0001"])
            triage(tmp, repo, env, {"ref": REF})
            self.assertEqual(state_of(run)["tasks"][REF]["after"], ["APP-0002"])

    def test_next_waits_for_dependency(self):
        # The rows name no order. The first task depends on the second
        # task in aven, and the limit of the run leaves a slot for both.
        first, second = "APP-0001", "APP-0002"
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            ultraclose("init", "--run", str(Path(tmp, "run")), cwd=repo, env=env)
            aven_dependencies(env, first, unresolved=[second])
            aven_dependencies(env, second, blocks=[first])
            triage(tmp, repo, env, {"ref": first}, {"ref": second})
            started = json.loads(ultraclose("next", cwd=repo, env=env))
            self.assertEqual([t["task"]["ref"] for t in started], [second])
            ultraclose(*set_args(second, "landed"), cwd=repo, env=env)
            started = json.loads(ultraclose("next", cwd=repo, env=env))
            self.assertEqual([t["task"]["ref"] for t in started], [first])

    def test_triage_loads_no_row_when_aven_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            run = Path(tmp, "run")
            ultraclose("init", "--run", str(run), cwd=repo, env=env)
            triage(tmp, repo, env, {"ref": REF})
            before = state_of(run)
            # The stub fails for the ref of the second row.
            file = Path(tmp, "unknown.json")
            rows = [{"ref": r, "title": "t", "files": []} for r in (REF, "NOPE-0000")]
            file.write_text(json.dumps(rows))
            message = refused("triage", str(file), cwd=repo, env=env)
            self.assertIn("unknown-ref input=NOPE-0000", message)
            self.assertEqual(state_of(run), before)


class UntriagedTest(unittest.TestCase):
    """The untriaged command prints the open aven tasks outside the run."""

    def test_prints_open_tasks_that_run_does_not_hold(self):
        # The run holds one task. The row of a task holds its ref, its
        # title, and its priority.
        new = {"ref": "APP-0002", "title": "A new task", "priority": "high"}
        plain = {"ref": "APP-0003", "title": "t", "priority": "none"}
        # name: (the state of the task of the run, the tasks that aven
        # lists, the rows that the command prints)
        cases = {
            "no open task": ("pending", [], []),
            "a task outside the run": ("pending", [new], [new]),
            "two tasks outside the run": ("pending", [new, plain], [new, plain]),
            "an epic": ("pending", [{**new, "is_epic": True}], []),
            "a deleted task": ("pending", [{**new, "deleted": True}], []),
            "a done task beside an open task": (
                "pending",
                [{**new, "status": "done"}, plain],
                [plain],
            ),
        }
        cases |= {
            f"a task with status {s}": ("pending", [{**new, "status": s}], [new])
            for s in ("inbox", "backlog", "todo", "active")
        }
        cases |= {
            f"a task with status {s}": ("pending", [{**new, "status": s}], [])
            for s in ("done", "canceled")
        }
        cases |= {
            f"the {s} task of the run": (s, [{"ref": REF}, new], [new])
            for s in UNFINISHED + FINISHED
        }
        for name, (task_state, listed_tasks, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                ultraclose("init", "--run", str(Path(tmp, "run")), cwd=repo, env=env)
                triage(tmp, repo, env, {"ref": REF})
                ultraclose(*set_args(REF, task_state), cwd=repo, env=env)
                aven_listed_tasks(env, *listed_tasks)
                rows = json.loads(ultraclose("untriaged", cwd=repo, env=env))
                self.assertEqual(rows, want)

    def test_triage_loads_rows_with_files(self):
        new = {"ref": "APP-0002", "title": "A new task", "priority": "high"}
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            run = Path(tmp, "run")
            ultraclose("init", "--run", str(run), cwd=repo, env=env)
            aven_listed_tasks(env, new)
            rows = json.loads(ultraclose("untriaged", cwd=repo, env=env))
            file = Path(tmp, "rows.json")
            file.write_text(json.dumps([{**row, "files": ["a.go"]} for row in rows]))
            ultraclose("triage", str(file), cwd=repo, env=env)
            task = state_of(run)["tasks"][new["ref"]]
            self.assertEqual(
                {k: task[k] for k in ("title", "priority", "files", "state")},
                {
                    "title": new["title"],
                    "priority": new["priority"],
                    "files": ["a.go"],
                    "state": "pending",
                },
            )
            # The run holds the task, so the command prints it no more.
            rows = json.loads(ultraclose("untriaged", cwd=repo, env=env))
            self.assertEqual(rows, [])

    def test_passes_filters_to_aven_list(self):
        # name: (the filters of the command, the filters that aven list
        # gets after --json)
        cases = {
            # The command adds --open beside each filter that aven accepts
            # with it.
            "no filter": ([], ["--open"]),
            "a project and a metadata key": (
                ["--project", "app", "--has-metadata", "review"],
                ["--open", "--project", "app", "--has-metadata", "review"],
            ),
            "a filter with an equals sign": (
                ["--metadata", "review=pending"],
                ["--open", "--metadata", "review=pending"],
            ),
            # The parser knows --help, which starts with the same letters.
            "a flag that starts as a flag of the parser": (
                ["--has-metadata", "review"],
                ["--open", "--has-metadata", "review"],
            ),
            # aven list refuses --open beside each of these filters.
            "deleted tasks too": (
                ["--project", "app", "--all"],
                ["--project", "app", "--all"],
            ),
            "deleted tasks too with an attached project": (
                ["--project=app", "--all"],
                ["--project=app", "--all"],
            ),
            "only deleted tasks": (["--deleted"], ["--deleted"]),
            "tasks that start later": (["--upcoming"], ["--upcoming"]),
            "open tasks": (["--project", "app", "--open"], ["--project", "app", "--open"]),
            # The command applies the limit itself.
            "a limit": (
                ["--project", "app", "--limit", "3"],
                ["--open", "--project", "app"],
            ),
            "a limit with its value attached": (
                ["--limit=3", "--project", "app"],
                ["--open", "--project", "app"],
            ),
            "a limit and deleted tasks too": (
                ["--all", "--limit", "3"],
                ["--all"],
            ),
        }
        for name, (filters, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                ultraclose("init", "--run", str(Path(tmp, "run")), cwd=repo, env=env)
                aven_listed_tasks(env)
                ultraclose("untriaged", *filters, cwd=repo, env=env)
                args = Path(env["AVEN_ANSWERS"], "list.args").read_text().splitlines()
                self.assertEqual(args, ["list", "--json", *want])

    def test_limit_counts_printed_rows(self):
        # aven lists the task of the run, an epic, and a done task before
        # the new tasks. None of these tasks counts toward the limit.
        listed = [
            {"ref": REF},
            {"ref": "APP-0002", "is_epic": True},
            {"ref": "APP-0003", "status": "done"},
            {"ref": "APP-0004"},
            {"ref": "APP-0005"},
            {"ref": "APP-0006"},
        ]
        # name: (the filters of the command, the refs that it prints)
        cases = {
            "no limit": ([], ["APP-0004", "APP-0005", "APP-0006"]),
            "a limit": (["--limit", "2"], ["APP-0004", "APP-0005"]),
            "a limit with its value attached": (["--limit=2"], ["APP-0004", "APP-0005"]),
            "a limit beside another filter": (
                ["--project", "app", "--limit", "1"],
                ["APP-0004"],
            ),
            "a limit larger than the list": (
                ["--limit", "9"],
                ["APP-0004", "APP-0005", "APP-0006"],
            ),
        }
        for name, (filters, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                ultraclose("init", "--run", str(Path(tmp, "run")), cwd=repo, env=env)
                triage(tmp, repo, env, {"ref": REF})
                aven_listed_tasks(env, *listed)
                rows = json.loads(ultraclose("untriaged", *filters, cwd=repo, env=env))
                self.assertEqual([row["ref"] for row in rows], want)

    def test_refuses_limit_that_is_not_a_count(self):
        cases = {
            "zero": ["--limit", "0"],
            "zero attached": ["--limit=0"],
            "a negative number": ["--limit", "-1"],
            "a word": ["--limit", "some"],
            "no value": ["--project", "app", "--limit"],
            "another flag": ["--limit", "--project", "app"],
        }
        for name, filters in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                ultraclose("init", "--run", str(Path(tmp, "run")), cwd=repo, env=env)
                aven_listed_tasks(env)
                message = refused("untriaged", *filters, cwd=repo, env=env)
                self.assertIn("--limit takes a whole number of at least 1", message)
                self.assertFalse(Path(env["AVEN_ANSWERS"], "list.args").exists())

    def test_other_commands_refuse_filters(self):
        commands = (
            ["status"],
            ["next"],
            ["triage", "rows.json"],
            set_args(REF, "noted"),
        )
        for command in commands:
            with self.subTest(command[0]), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                run = Path(tmp, "run")
                ultraclose("init", "--run", str(run), cwd=repo, env=env)
                triage(tmp, repo, env, {"ref": REF})
                before = state_of(run)
                message = refused(*command, "--project", "app", cwd=repo, env=env)
                self.assertIn("unrecognized arguments: --project app", message)
                self.assertEqual(state_of(run), before)

    def test_help_names_filters(self):
        with tempfile.TemporaryDirectory() as tmp:
            text = ultraclose("untriaged", "--help", cwd=tmp, env=clean_env())
            # The help wraps its lines at the width of the terminal.
            text = " ".join(text.split())
            self.assertIn("untriaged [-h] [FILTER]...", text)
            self.assertIn("Each FILTER is an argument of aven list", text)
            self.assertIn("that the queue filters of the run let in", text)
            self.assertIn(
                "The command refuses a --status, --priority, --label, or --epic FILTER",
                text,
            )


# The labels that aven knows in the tests of the queue filters.
LABELS = ("bug", "docs", "self-improve", "good first")
# The epics that aven knows in the tests of the queue filters.
EPICS = ("APP-0101", "APP-0102")


def filtered_run(tmp, *flags):
    """Start a run with the given queue filter flags of init.

    aven knows the LABELS and the EPICS. Return the repository, the
    environment, and the run directory.
    """
    repo, env = new_repo(tmp)
    aven_labels(env, *LABELS)
    for ref in EPICS:
        aven_shown_task(env, ref, is_epic=True)
    run = Path(tmp, "run")
    ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
    return repo, env, run


def filters_line(repo, env):
    """What status prints after "filters: "."""
    [line] = status_values(repo, env, "filters")
    return line


class QueueFilterTest(unittest.TestCase):
    """The queue filters of a run decide which aven tasks join the run."""

    def test_init_records_filters(self):
        # name: (the init flags, the filters of the run config, what the
        # filters line of status prints)
        cases = {
            "no filter": ([], {}, "none"),
            "several statuses": (
                ["--status", "todo", "--status", "inbox"],
                {"status": {"only": ["todo", "inbox"]}},
                "--status todo --status inbox",
            ),
            "a skipped status": (
                ["--skip-status", "backlog"],
                {"status": {"skip": ["backlog"]}},
                "--skip-status backlog",
            ),
            "several priorities and a skipped priority": (
                [
                    "--priority",
                    "high",
                    "--priority",
                    "urgent",
                    "--skip-priority",
                    "high",
                ],
                {"priority": {"only": ["high", "urgent"], "skip": ["high"]}},
                "--priority high --priority urgent --skip-priority high",
            ),
            "a lowest priority": (
                ["--min-priority", "medium"],
                {"priority": {"min": "medium"}},
                "--min-priority medium",
            ),
            "the last lowest priority applies": (
                ["--min-priority", "low", "--min-priority", "high"],
                {"priority": {"min": "high"}},
                "--min-priority high",
            ),
            "several labels": (
                ["--label", "bug", "--label", "docs"],
                {"label": {"only": ["bug", "docs"]}},
                "--label bug --label docs",
            ),
            "a skipped label": (
                ["--skip-label", "self-improve"],
                {"label": {"skip": ["self-improve"]}},
                "--skip-label self-improve",
            ),
            # A task that carries docs and not bug passes.
            "a label that another label flag skips": (
                ["--label", "bug", "--label", "docs", "--skip-label", "bug"],
                {"label": {"only": ["bug", "docs"], "skip": ["bug"]}},
                "--label bug --label docs --skip-label bug",
            ),
            "a repeated value": (
                ["--label", "bug", "--label", "bug"],
                {"label": {"only": ["bug"]}},
                "--label bug",
            ),
            "a label with a space": (
                ["--label", "good first"],
                {"label": {"only": ["good first"]}},
                "--label 'good first'",
            ),
            "several epics": (
                ["--epic", "APP-0101", "--epic", "APP-0102"],
                {"epic": {"only": ["APP-0101", "APP-0102"]}},
                "--epic APP-0101 --epic APP-0102",
            ),
            "a skipped epic": (
                ["--skip-epic", "APP-0101"],
                {"epic": {"skip": ["APP-0101"]}},
                "--skip-epic APP-0101",
            ),
            # The line names the dimensions in the order status, priority,
            # label, and epic, whatever the order of the flags.
            "every dimension": (
                [
                    "--epic",
                    "APP-0101",
                    "--skip-label",
                    "self-improve",
                    "--min-priority",
                    "low",
                    "--status",
                    "todo",
                ],
                {
                    "status": {"only": ["todo"]},
                    "priority": {"min": "low"},
                    "label": {"skip": ["self-improve"]},
                    "epic": {"only": ["APP-0101"]},
                },
                "--status todo --min-priority low --skip-label self-improve"
                " --epic APP-0101",
            ),
        }
        for name, (flags, want, line) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run = filtered_run(tmp, *flags)
                self.assertEqual(state_of(run)["config"]["filters"], want)
                self.assertEqual(filters_line(repo, env), line)

    def test_config_replaces_filters_of_each_named_dimension(self):
        init = [
            "--status",
            "todo",
            "--min-priority",
            "low",
            "--label",
            "bug",
            "--skip-label",
            "docs",
        ]
        held = {
            "status": {"only": ["todo"]},
            "priority": {"min": "low"},
            "label": {"only": ["bug"], "skip": ["docs"]},
        }
        # name: (the config flags, the filters after the command)
        cases = {
            "no filter flag": ([], held),
            "a status flag": (
                ["--status", "inbox", "--status", "active"],
                {**held, "status": {"only": ["inbox", "active"]}},
            ),
            "a skipped label replaces every label filter": (
                ["--skip-label", "self-improve"],
                {**held, "label": {"skip": ["self-improve"]}},
            ),
            "--any-status": (
                ["--any-status"],
                {k: held[k] for k in ("priority", "label")},
            ),
            "--any-priority": (
                ["--any-priority"],
                {k: held[k] for k in ("status", "label")},
            ),
            "--any-label": (
                ["--any-label"],
                {k: held[k] for k in ("status", "priority")},
            ),
            "two dimensions": (
                ["--priority", "high", "--any-label"],
                {"status": held["status"], "priority": {"only": ["high"]}},
            ),
            "every --any flag": (
                ["--any-status", "--any-priority", "--any-label", "--any-epic"],
                {},
            ),
            "an epic flag": (
                ["--epic", "APP-0101"],
                {**held, "epic": {"only": ["APP-0101"]}},
            ),
        }
        for name, (flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run = filtered_run(tmp, *init)
                printed = json.loads(ultraclose("config", *flags, cwd=repo, env=env))
                self.assertEqual(state_of(run)["config"]["filters"], want)
                self.assertEqual(printed["filters"], want)

    def test_refuses_filters_that_close_no_task(self):
        # name: (the flags, what the refusal says)
        cases = {
            "a closed status": (["--status", "done"], "invalid choice: 'done'"),
            "a skipped closed status": (
                ["--skip-status", "canceled"],
                "invalid choice: 'canceled'",
            ),
            "an unknown priority": (["--priority", "critical"], "invalid choice"),
            "an unknown lowest priority": (
                ["--min-priority", "critical"],
                "invalid choice",
            ),
            "an empty label": (["--label", ""], "give the name of a label"),
            "an unknown label": (
                ["--label", "bug", "--label", "bgu"],
                "aven knows no label bgu. The labels of aven are bug docs",
            ),
            "an unknown skipped label": (
                ["--skip-label", "slef-improve"],
                "aven knows no label slef-improve.",
            ),
            "a status that the run skips": (
                ["--status", "todo", "--skip-status", "todo"],
                "the status filters --status todo --skip-status todo let no task",
            ),
            "every status skipped": (
                [f"--skip-status={s}" for s in ("inbox", "backlog", "todo", "active")],
                "let no task into the queue",
            ),
            "a priority lower than the lowest priority": (
                ["--priority", "low", "--min-priority", "high"],
                "the priority filters --priority low --min-priority high let no task",
            ),
            "every priority skipped": (
                [
                    f"--skip-priority={p}"
                    for p in ("none", "low", "medium", "high", "urgent")
                ],
                "let no task into the queue",
            ),
            "a label that the run skips": (
                ["--label", "bug", "--skip-label", "bug"],
                "the label filters --label bug --skip-label bug let no task",
            ),
            "an empty epic": (["--epic", ""], "give the ref of an epic"),
            "an unknown epic": (["--epic", "NOPE-0001"], "unknown-ref"),
            "a task that is not an epic": (
                ["--epic", "APP-0001"],
                "APP-0001 is not an epic.",
            ),
            "a skipped task that is not an epic": (
                ["--skip-epic", "APP-0001"],
                "APP-0001 is not an epic.",
            ),
            "an epic that the run skips": (
                ["--epic", "APP-0101", "--skip-epic", "APP-0101"],
                "the epic filters --epic APP-0101 --skip-epic APP-0101 let no task",
            ),
        }
        for name, (flags, text) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = new_repo(tmp)
                aven_labels(env, "bug", "docs")
                aven_shown_task(env, "APP-0101", is_epic=True)
                run = Path(tmp, "run")
                message = refused("init", "--run", str(run), *flags, cwd=repo, env=env)
                self.assertIn(text, " ".join(message.split()))
                self.assertFalse(run.exists())
                ultraclose("init", "--run", str(run), cwd=repo, env=env)
                before = state_of(run)
                message = refused("config", *flags, cwd=repo, env=env)
                self.assertIn(text, " ".join(message.split()))
                self.assertEqual(state_of(run), before)

    def test_config_refuses_any_flag_beside_its_dimension(self):
        cases = {
            "--any-status": (["--any-status", "--status", "todo"], "status"),
            "--any-priority": (["--min-priority", "low", "--any-priority"], "priority"),
            "--any-label": (["--any-label", "--skip-label", "bug"], "label"),
            "--any-epic": (["--any-epic", "--epic", "APP-0101"], "epic"),
        }
        for name, (flags, dim) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run = filtered_run(tmp, "--label", "docs")
                before = state_of(run)
                message = refused("config", *flags, cwd=repo, env=env)
                self.assertIn(f"--any-{dim} removes the {dim} filters", message)
                self.assertEqual(state_of(run), before)

    def test_asks_aven_for_labels_only_for_label_flags(self):
        # aven knows no label, so a label flag fails, and every other
        # flag passes without the labels of aven.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            run = Path(tmp, "run")
            ultraclose("init", "--run", str(run), "--status", "todo", cwd=repo, env=env)
            ultraclose("config", "--any-label", "--limit", "3", cwd=repo, env=env)
            message = refused("config", "--label", "bug", cwd=repo, env=env)
            self.assertIn(
                "aven knows no label bug. The labels of aven are none", message
            )

    def test_epic_flags_record_the_ref_that_aven_prints(self):
        # aven also takes a ref in lowercase or without its prefix.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, run = filtered_run(tmp)
            answers = Path(env["AVEN_ANSWERS"])
            for ref in ("app-0101", "0101"):
                shutil.copy(answers / "APP-0101.show.json", answers / f"{ref}.show.json")
            ultraclose(
                "config", "--epic", "app-0101", "--epic", "0101", cwd=repo, env=env
            )
            self.assertEqual(
                state_of(run)["config"]["filters"], {"epic": {"only": ["APP-0101"]}}
            )

    def test_untriaged_applies_filters(self):
        first, second = ({"ref": ref} for ref in EPICS)
        listed = [
            {"ref": "APP-0001", "status": "inbox", "priority": "none"},
            {
                "ref": "APP-0002",
                "status": "backlog",
                "priority": "low",
                "labels": ["docs"],
                "epic_parent": None,
            },
            {
                "ref": "APP-0003",
                "status": "todo",
                "priority": "medium",
                "labels": ["bug"],
                "epic_parent": first,
            },
            {
                "ref": "APP-0004",
                "status": "active",
                "priority": "high",
                "labels": ["bug", "self-improve"],
                "epic_parent": second,
            },
            {
                "ref": "APP-0005",
                "status": "todo",
                "priority": "urgent",
                "labels": ["self-improve"],
            },
        ]
        every = [1, 2, 3, 4, 5]
        # name: (the filter flags, the numbers of the refs that untriaged
        # prints)
        cases = {
            "no filter": ([], every),
            "several statuses": (["--status", "todo", "--status", "inbox"], [1, 3, 5]),
            "a skipped status": (["--skip-status", "backlog"], [1, 3, 4, 5]),
            "several priorities": (
                ["--priority", "low", "--priority", "urgent"],
                [2, 5],
            ),
            "a lowest priority": (["--min-priority", "medium"], [3, 4, 5]),
            "the lowest priority none": (["--min-priority", "none"], every),
            "a skipped priority": (["--skip-priority", "none"], [2, 3, 4, 5]),
            "several labels": (["--label", "bug", "--label", "docs"], [2, 3, 4]),
            "a skipped label": (["--skip-label", "self-improve"], [1, 2, 3]),
            "a label and a skipped label": (
                ["--label", "bug", "--skip-label", "self-improve"],
                [3],
            ),
            "an epic": (["--epic", "APP-0101"], [3]),
            "several epics": (["--epic", "APP-0101", "--epic", "APP-0102"], [3, 4]),
            "a skipped epic": (["--skip-epic", "APP-0101"], [1, 2, 4, 5]),
            "an epic and a skipped label": (
                ["--epic", "APP-0102", "--skip-label", "self-improve"],
                [],
            ),
            "every dimension": (
                [
                    "--status",
                    "todo",
                    "--status",
                    "active",
                    "--min-priority",
                    "medium",
                    "--skip-label",
                    "self-improve",
                ],
                [3],
            ),
        }
        for name, (flags, want) in cases.items():
            # The filters of init and the filters of config apply alike.
            # The run config keeps them, so the untriaged command of
            # another session applies them too.
            for command in ("init", "config"):
                with (
                    self.subTest(name, command=command),
                    tempfile.TemporaryDirectory() as tmp,
                ):
                    repo, env, _ = filtered_run(
                        tmp, *(flags if command == "init" else [])
                    )
                    if command == "config":
                        ultraclose("config", *flags, cwd=repo, env=env)
                    aven_listed_tasks(env, *listed)
                    later = in_session(env, "later")
                    rows = json.loads(
                        ultraclose("untriaged", "--project", "app", cwd=repo, env=later)
                    )
                    self.assertEqual(
                        [row["ref"] for row in rows], [f"APP-000{n}" for n in want]
                    )
                    # aven list gets no filter of the run.
                    args = Path(env["AVEN_ANSWERS"], "list.args").read_text()
                    self.assertEqual(
                        args.splitlines(),
                        ["list", "--json", "--open", "--project", "app"],
                    )

    def test_limit_counts_rows_that_filters_let_in(self):
        listed = [
            {"ref": "APP-0001", "labels": ["self-improve"]},
            {"ref": "APP-0002"},
            {"ref": "APP-0003", "labels": ["self-improve"]},
            {"ref": "APP-0004"},
            {"ref": "APP-0005"},
        ]
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = filtered_run(tmp, "--skip-label", "self-improve")
            aven_listed_tasks(env, *listed)
            rows = json.loads(
                ultraclose("untriaged", "--limit", "2", cwd=repo, env=env)
            )
            self.assertEqual([row["ref"] for row in rows], ["APP-0002", "APP-0004"])

    def test_untriaged_refuses_filters_of_queue_dimensions(self):
        # name: (the filters of the command, the flag that the refusal
        # names)
        cases = {
            "a status": (["--project", "app", "--status", "todo"], "--status"),
            "a status with its value attached": (["--status=todo"], "--status"),
            "a priority": (["--priority", "high"], "--priority"),
            "a label": (["--label", "bug"], "--label"),
            "a label with its value attached": (
                ["--project", "app", "--label=bug"],
                "--label",
            ),
            "a label and a priority": (
                ["--label", "bug", "--priority", "high"],
                "--label or --priority",
            ),
            "an epic": (["--epic", "APP-0101"], "--epic"),
        }
        for name, (filters, flag) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, _ = filtered_run(tmp)
                aven_listed_tasks(env)
                message = refused("untriaged", *filters, cwd=repo, env=env)
                self.assertIn(f"untriaged takes no {flag} filter", message)
                self.assertIn("Set them with config", message)
                self.assertFalse(Path(env["AVEN_ANSWERS"], "list.args").exists())

    def test_triage_applies_filters_to_each_task_that_joins(self):
        flags = ["--min-priority", "medium", "--skip-label", "self-improve"]
        passes = {"priority": "high", "labels": ["bug"]}
        # name: (the aven task of each row, the reasons that the refusal
        # gives, or None when the triage loads every row)
        cases = {
            "a task that passes": ({"APP-0001": passes}, None),
            "a task of a lower priority": (
                {"APP-0001": {"priority": "none"}},
                ["APP-0001: its priority none is lower than medium"],
            ),
            "a task with a skipped label": (
                {"APP-0001": {"priority": "high", "labels": ["self-improve"]}},
                ["APP-0001: the run skips the label self-improve"],
            ),
            "a task that fails two filters": (
                {"APP-0001": {"priority": "low", "labels": ["bug", "self-improve"]}},
                [
                    (
                        "APP-0001: its priority low is lower than medium, and the"
                        " run skips the label self-improve"
                    )
                ],
            ),
            "a list with a task that fails": (
                {"APP-0001": passes, "APP-0002": {"priority": "low"}},
                ["APP-0002: its priority low is lower than medium"],
            ),
        }
        for name, (tasks, reasons) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run = filtered_run(tmp, *flags)
                for ref, fields in tasks.items():
                    aven_shown_task(env, ref, **fields)
                rows = [{"ref": ref} for ref in tasks]
                if reasons is None:
                    triage(tmp, repo, env, *rows)
                    self.assertEqual(sorted(state_of(run)["tasks"]), sorted(tasks))
                    continue
                file = Path(tmp, "rows.json")
                file.write_text(
                    json.dumps([{"title": "t", "files": [], **r} for r in rows])
                )
                before = state_of(run)
                message = refused("triage", str(file), cwd=repo, env=env)
                self.assertIn(
                    "the triage refuses 1 task of the list because of the queue"
                    " filters of the run, --min-priority medium --skip-label"
                    " self-improve, so it loads no task:\n"
                    + "\n".join(reasons)
                    + "\nRemove the rows of those tasks, or change the filters with"
                    " config\n",
                    message,
                )
                self.assertEqual(state_of(run), before)

    def test_triage_names_each_value_that_a_task_lacks(self):
        # name: (the filters of init, the fields of the aven task, the
        # text of the filters and the reasons in the refusal)
        cases = {
            "one value of each filter": (
                ["--status", "todo", "--priority", "high", "--label", "bug"],
                {"status": "inbox", "priority": "low"},
                "--status todo --priority high --label bug, so it loads no"
                " task:\nAPP-0001: its status inbox is not todo, and its priority"
                " low is not high, and it carries no label bug\n",
            ),
            "an epic, for a task without one": (
                ["--epic", "APP-0101"],
                {"epic_parent": None},
                "--epic APP-0101, so it loads no task:\nAPP-0001: it is not a child"
                " of the epic APP-0101\n",
            ),
            "two epics, for a child of another epic": (
                ["--epic", "APP-0101", "--epic", "APP-0102"],
                {"epic_parent": {"ref": "APP-0103"}},
                "--epic APP-0101 --epic APP-0102, so it loads no task:\nAPP-0001:"
                " it is not a child of the epic APP-0101 or APP-0102\n",
            ),
            "a skipped epic": (
                ["--skip-epic", "APP-0101"],
                {"epic_parent": {"ref": "APP-0101"}},
                "--skip-epic APP-0101, so it loads no task:\nAPP-0001: the run"
                " skips the epic APP-0101\n",
            ),
            "two values of each filter": (
                ["--status", "todo", "--status", "active"]
                + ["--priority", "high", "--priority", "urgent"]
                + ["--label", "bug", "--label", "docs"],
                {"status": "backlog", "priority": "none", "labels": ["good first"]},
                "--status todo --status active --priority high --priority urgent"
                " --label bug --label docs, so it loads no task:\nAPP-0001: its"
                " status backlog is not todo or active, and its priority none is"
                " not high or urgent, and it carries no label bug or docs\n",
            ),
        }
        for name, (flags, fields, text) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run = filtered_run(tmp, *flags)
                aven_shown_task(env, "APP-0001", **fields)
                file = Path(tmp, "rows.json")
                file.write_text(
                    json.dumps([{"ref": "APP-0001", "title": "t", "files": []}])
                )
                message = refused("triage", str(file), cwd=repo, env=env)
                self.assertIn(
                    "the triage refuses 1 task of the list because of the queue"
                    f" filters of the run, {text}",
                    message,
                )
                self.assertEqual(state_of(run)["tasks"], {})

    def test_triage_refuses_task_whose_blocker_filters_leave_out(self):
        # APP-0001 waits for its open aven blocker APP-0002. The next
        # command waits only for the tasks that the run holds.
        task, blocker = "APP-0001", "APP-0002"
        waits = f"it waits for {blocker}, which the queue filters leave out"
        # Each case gives the aven status of each task, the refs of the
        # rows, and whether the run holds the blocker before the triage.
        # It ends with the reasons of the refusal for the task, or None
        # when the triage loads the task.
        cases = {
            "a blocker that the filters leave out": (
                {task: "todo", blocker: "inbox"},
                [task],
                False,
                [waits],
            ),
            "a task and its blocker that the filters leave out": (
                {task: "inbox", blocker: "inbox"},
                [task],
                False,
                ["its status inbox is not todo", waits],
            ),
            "a blocker that the filters let in": (
                {task: "todo", blocker: "todo"},
                [task],
                False,
                None,
            ),
            "a blocker that the list adds": (
                {task: "todo", blocker: "todo"},
                [task, blocker],
                False,
                None,
            ),
            "a blocker that the run holds": (
                {task: "todo", blocker: "active"},
                [task],
                True,
                None,
            ),
        }
        for name, (statuses, refs, holds, reasons) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run = filtered_run(tmp, "--status", "todo")
                if holds:
                    triage(tmp, repo, env, {"ref": blocker})
                aven_dependencies(env, task, unresolved=[blocker])
                for ref, status in statuses.items():
                    aven_shown_task(env, ref, status=status)
                rows = [{"ref": ref} for ref in refs]
                if reasons is None:
                    triage(tmp, repo, env, *rows)
                    self.assertIn(task, state_of(run)["tasks"])
                    self.assertEqual(state_of(run)["tasks"][task]["after"], [blocker])
                    continue
                file = Path(tmp, "rows.json")
                file.write_text(
                    json.dumps([{"title": "t", "files": [], **r} for r in rows])
                )
                message = refused("triage", str(file), cwd=repo, env=env)
                self.assertIn(
                    "the triage refuses 1 task of the list because of the queue"
                    " filters of the run, --status todo, so it loads no task:\n"
                    f"{task}: {', and '.join(reasons)}\nRemove the rows",
                    message,
                )
                self.assertEqual(aven_shown(env), [task, blocker])
                self.assertEqual(state_of(run)["tasks"], {})

    def test_triage_refuses_task_whose_chain_of_blockers_filters_leave_out(self):
        # APP-0001 waits for APP-0002, which waits for APP-0003. The
        # triage command refuses a blocker whose own blocker the filters
        # leave out, so that blocker never joins the run.
        task, blocker, last = "APP-0001", "APP-0002", "APP-0003"
        chain = (
            f"it waits for {blocker}, which waits for {last}, which the queue"
            " filters leave out"
        )
        # Each case gives the aven status and the open aven blockers of
        # each task. Then it gives the refs of the rows and the refs that
        # the run holds before the triage. It ends with the lines of the
        # refusal, or None when the triage loads each row.
        cases = {
            "a blocker that waits for a task that the filters leave out": (
                {task: "todo", blocker: "todo", last: "inbox"},
                {task: [blocker], blocker: [last]},
                [task],
                [],
                [f"{task}: {chain}"],
            ),
            "a list that holds that blocker": (
                {task: "todo", blocker: "todo", last: "inbox"},
                {task: [blocker], blocker: [last]},
                [task, blocker],
                [],
                [
                    f"{task}: {chain}",
                    f"{blocker}: it waits for {last}, which the queue filters leave"
                    " out",
                ],
            ),
            "a chain that the filters let in": (
                {task: "todo", blocker: "todo", last: "todo"},
                {task: [blocker], blocker: [last]},
                [task],
                [],
                None,
            ),
            "a chain that ends at a task that the run holds": (
                {task: "todo", blocker: "todo", last: "inbox"},
                {task: [blocker], blocker: [last]},
                [task, blocker],
                [last],
                None,
            ),
            "a cycle of blockers": (
                {task: "todo", blocker: "todo", last: "todo"},
                {task: [blocker], blocker: [last], last: [blocker]},
                [task],
                [],
                None,
            ),
        }
        for name, (statuses, deps, refs, held, lines) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, run = filtered_run(tmp, "--status", "todo")
                for ref in held:
                    triage(tmp, repo, env, {"ref": ref})
                for ref, blockers in deps.items():
                    aven_dependencies(env, ref, unresolved=blockers)
                for ref, status in statuses.items():
                    aven_shown_task(env, ref, status=status)
                asked = len(aven_shown(env))
                rows = [{"ref": ref} for ref in refs]
                if lines is None:
                    triage(tmp, repo, env, *rows)
                    self.assertEqual(
                        sorted(state_of(run)["tasks"]), sorted(refs + held)
                    )
                    self.assertEqual(state_of(run)["tasks"][task]["after"], [blocker])
                    # The triage asks aven about each task of the chain
                    # up to the tasks that the run holds.
                    chained = [r for r in (task, blocker, last) if r not in held]
                    self.assertEqual(aven_shown(env)[asked:], chained)
                    continue
                file = Path(tmp, "rows.json")
                file.write_text(
                    json.dumps([{"title": "t", "files": [], **r} for r in rows])
                )
                before = state_of(run)
                message = refused("triage", str(file), cwd=repo, env=env)
                self.assertIn(
                    f"the triage refuses {len(lines)} task"
                    f"{'s' if len(lines) > 1 else ''} of the list because of the"
                    " queue filters of the run, --status todo, so it loads no"
                    " task:\n" + "\n".join(lines) + "\nRemove the rows of those"
                    " tasks, or change the filters with config\n",
                    message,
                )
                self.assertEqual(aven_shown(env)[asked:], [task, blocker, last])
                self.assertEqual(state_of(run), before)

    def test_triage_refuses_pending_task_that_run_holds_for_its_blocker(self):
        # The run holds the task, and aven then records an open blocker of
        # the task that the filters leave out. The next command starts
        # each pending task, and it waits only for the tasks that the run
        # holds. Each case gives the aven status of the task at the
        # reload, and whether the run started the task before it.
        task, blocker = "APP-0001", "APP-0002"
        cases = {
            "a pending task": ("todo", False),
            "a pending task that the filters leave out now": ("inbox", False),
            "an inflight task": ("todo", True),
        }
        for name, (status, started) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = launchable_repo(tmp)
                run = Path(tmp, "run")
                ultraclose(
                    "init", "--run", str(run), "--status", "todo", cwd=repo, env=env
                )
                triage(tmp, repo, env, {"ref": task})
                if started:
                    ultraclose("next", cwd=repo, env=env)
                aven_shown_task(env, task, status=status)
                aven_shown_task(env, blocker, status="inbox")
                aven_dependencies(env, task, unresolved=[blocker])
                if started:
                    triage(tmp, repo, env, {"ref": task})
                    self.assertEqual(state_of(run)["tasks"][task]["after"], [blocker])
                    self.assertEqual(aven_shown(env), [task])
                    continue
                before = state_of(run)
                file = Path(tmp, "rows.json")
                file.write_text(json.dumps([{"ref": task, "title": "t", "files": []}]))
                message = refused("triage", str(file), cwd=repo, env=env)
                self.assertIn(
                    "the triage refuses 1 task of the list because of the queue"
                    " filters of the run, --status todo, so it loads no task:\n"
                    f"{task}: it waits for {blocker}, which the queue filters leave"
                    " out\nRemove the rows of those tasks, or change the filters with"
                    f" config. The run holds {task}, and next starts it before its"
                    " blocker lands. So also set it to noted with set REF noted"
                    " --note TEXT, unless config lets the blocker in\n",
                    message,
                )
                # The triage asks aven only about the blocker, because the
                # run keeps each task that it holds.
                self.assertEqual(aven_shown(env), [task, blocker])
                self.assertEqual(state_of(run), before)
                # The noted task does not start.
                ultraclose(*set_args(task, "noted"), cwd=repo, env=env)
                self.assertEqual(json.loads(ultraclose("next", cwd=repo, env=env)), [])

    def test_triage_refuses_pending_tasks_that_run_holds_for_their_blockers(self):
        # The run holds two pending tasks. Then aven records an open
        # blocker of APP-0001 that the filters leave out. It also records
        # a chain of blockers from APP-0003 to a task that the filters
        # leave out.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            run = Path(tmp, "run")
            ultraclose("init", "--run", str(run), "--status", "todo", cwd=repo, env=env)
            triage(tmp, repo, env, {"ref": "APP-0001"}, {"ref": "APP-0003"})
            aven_dependencies(env, "APP-0001", unresolved=["APP-0002"])
            aven_dependencies(env, "APP-0003", unresolved=["APP-0004"])
            aven_dependencies(env, "APP-0004", unresolved=["APP-0005"])
            for ref in ("APP-0002", "APP-0005"):
                aven_shown_task(env, ref, status="inbox")
            before = state_of(run)
            file = Path(tmp, "rows.json")
            file.write_text(
                json.dumps(
                    [{"ref": r, "title": "t", "files": []} for r in before["tasks"]]
                )
            )
            message = refused("triage", str(file), cwd=repo, env=env)
            self.assertIn(
                "the triage refuses 2 tasks of the list because of the queue filters"
                " of the run, --status todo, so it loads no task:\nAPP-0001: it"
                " waits for APP-0002, which the queue filters leave out\nAPP-0003:"
                " it waits for APP-0004, which waits for APP-0005, which the queue"
                " filters leave out\nRemove the rows of those tasks, or change the"
                " filters with config. The run holds APP-0001 APP-0003, and next"
                " starts each of them before its blocker lands. So also set each of"
                " them to noted with set REF noted --note TEXT, unless config lets"
                " the blocker in\n",
                message,
            )
            self.assertEqual(state_of(run), before)
            # next leaves out each noted task.
            for ref in before["tasks"]:
                ultraclose(*set_args(ref, "noted"), cwd=repo, env=env)
            self.assertEqual(json.loads(ultraclose("next", cwd=repo, env=env)), [])

    def test_triage_keeps_tasks_that_run_holds(self):
        # The run holds a task that passed the filters when it joined.
        # Its aven task then fails them, and a triage updates its row.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, run = filtered_run(tmp, "--min-priority", "medium")
            aven_shown_task(env, REF, priority="high")
            triage(tmp, repo, env, {"ref": REF})
            self.assertEqual(aven_shown(env), [REF])
            aven_shown_task(env, REF, priority="none")
            ultraclose("config", "--min-priority", "urgent", cwd=repo, env=env)
            triage(tmp, repo, env, {"ref": REF, "files": ["a.go"]})
            self.assertEqual(state_of(run)["tasks"][REF]["files"], ["a.go"])
            self.assertEqual(aven_shown(env), [REF])

    def test_triage_asks_aven_for_no_task_without_filters(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, run = filtered_run(tmp)
            triage(tmp, repo, env, {"ref": REF}, {"ref": "APP-0002"})
            self.assertEqual(sorted(state_of(run)["tasks"]), ["APP-0002", REF])
            self.assertEqual(aven_shown(env), [])

    def earlier_run(self, tmp, started, rows):
        """Start a run of an earlier session and an earlier version of the skill.

        The run has no queue filter. It started the task of each ref of
        started, and then it took one pending task per row. aven knows the
        LABELS. Return the repository, an environment of another session,
        and the run directory.
        """
        repo, env = launchable_repo(tmp)
        aven_labels(env, *LABELS)
        earlier = in_session(env, "first")
        first = Path(tmp, "first").resolve()
        script = earlier_skill(tmp)
        ultraclose("init", "--run", str(first), cwd=repo, env=earlier, script=script)
        if started:
            triage(tmp, repo, earlier, *({"ref": ref} for ref in started))
            ultraclose("next", cwd=repo, env=earlier)
        triage(tmp, repo, earlier, *rows)
        return repo, in_session(env, "second"), first

    def test_init_leaves_pending_tasks_that_filters_leave_out(self):
        # The earlier run stopped before its end with two pending tasks,
        # and neither carries the label of the new run.
        refs = ("APP-0001", "APP-0002")
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = self.earlier_run(tmp, (), [{"ref": r} for r in refs])
            for ref in refs:
                aven_shown_task(env, ref, labels=["docs"])
            before = state_of(first)["tasks"]
            second = Path(tmp, "second").resolve()
            out = ultraclose(
                "init", "--run", str(second), "--label", "bug", cwd=repo, env=env
            )
            self.assertEqual(
                out.splitlines()[:4],
                [
                    f"replaced the run at {first}",
                    "left 2 pending tasks that the queue filters leave out in that"
                    " run:",
                    "APP-0001: it carries no label bug",
                    "APP-0002: it carries no label bug",
                ],
            )
            self.assertEqual(aven_shown(env), list(refs))
            self.assertEqual(state_of(second)["tasks"], {})
            self.assertEqual(state_of(second)["replaces"], [str(first)])
            self.assertEqual(state_of(first)["tasks"], before)
            self.assertEqual(json.loads(ultraclose("next", cwd=repo, env=env)), [])
            # Each task remains open in aven, and untriaged lists it
            # after a change of the filters lets it in.
            aven_listed_tasks(env, *({"ref": r, "labels": ["docs"]} for r in refs))
            self.assertEqual(json.loads(ultraclose("untriaged", cwd=repo, env=env)), [])
            ultraclose("config", "--label", "docs", cwd=repo, env=env)
            rows = json.loads(ultraclose("untriaged", cwd=repo, env=env))
            self.assertEqual([row["ref"] for row in rows], list(refs))

    def test_init_moves_started_tasks_whatever_the_filters(self):
        # The earlier run started a docs task and noted a docs task. Of its
        # two pending tasks, only the bug task passes the filters.
        inflight, skipped, passing, noted = (
            "APP-0001",
            "APP-0002",
            "APP-0003",
            "APP-0004",
        )
        labels = {inflight: "docs", skipped: "docs", passing: "bug", noted: "docs"}
        rows = [{"ref": skipped}, {"ref": passing}, {"ref": noted}]
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = self.earlier_run(tmp, [inflight], rows)
            ultraclose(
                *set_args(noted, "noted"), cwd=repo, env=in_session(env, "first")
            )
            for ref, name in labels.items():
                aven_shown_task(env, ref, labels=[name])
            second = Path(tmp, "second").resolve()
            out = ultraclose(
                "init", "--run", str(second), "--label", "bug", cwd=repo, env=env
            )
            self.assertEqual(
                out.splitlines()[:7],
                [
                    f"replaced the run at {first}",
                    "moved 2 unfinished tasks of that run to the new run:",
                    f"{inflight} (inflight) {passing} (pending)",
                    "moved 1 noted task of that run to the new run:",
                    noted,
                    "left 1 pending task that the queue filters leave out in that run:",
                    f"{skipped}: it carries no label bug",
                ],
            )
            # Init asks aven only about the pending tasks.
            self.assertEqual(aven_shown(env), [skipped, passing])
            self.assertEqual(
                sorted(state_of(second)["tasks"]), [inflight, passing, noted]
            )
            self.assertTrue((second / "tasks" / inflight / "task.md").is_file())
            self.assertEqual(
                {r: t["state"] for r, t in state_of(first)["tasks"].items()},
                {skipped: "pending"},
            )
            launches = json.loads(ultraclose("next", cwd=repo, env=env))
            self.assertEqual([t["task"]["ref"] for t in launches], [passing])

    def test_init_moves_pending_task_that_earlier_run_started(self):
        # The earlier run started the task and set it back to pending, so
        # its worktree holds work of the batch. The start set the aven
        # status of the task to active, which the filters leave out.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = self.earlier_run(tmp, [REF], [])
            ultraclose(
                *set_args(REF, "pending"), cwd=repo, env=in_session(env, "first")
            )
            wt = task_worktree(repo)
            (wt / "work.txt").write_text("work\n")
            aven_shown_task(env, REF, status="active")
            second = Path(tmp, "second").resolve()
            out = ultraclose(
                "init", "--run", str(second), "--status", "todo", cwd=repo, env=env
            )
            self.assertEqual(
                out.splitlines()[:3],
                [
                    f"replaced the run at {first}",
                    "moved 1 unfinished task of that run to the new run:",
                    f"{REF} (pending)",
                ],
            )
            self.assertNotIn("queue filters", out)
            self.assertEqual(aven_shown(env), [])
            self.assertEqual(state_of(first)["tasks"], {})
            self.assertEqual(state_of(second)["tasks"][REF]["state"], "pending")
            self.assertTrue((second / "tasks" / REF / "task.md").is_file())
            # The new run resumes the worktree of the task.
            launches = json.loads(ultraclose("next", cwd=repo, env=env))
            self.assertEqual([t["task"]["ref"] for t in launches], [REF])
            self.assertEqual((wt / "work.txt").read_text(), "work\n")

    def test_init_moves_each_task_that_a_moved_task_waits_for(self):
        # Only the bug task passes the filters, and it waits for the docs
        # tasks. So the docs tasks move too, and they land first.
        skipped, middle, passing = "APP-0001", "APP-0002", "APP-0003"
        labels = {skipped: "docs", middle: "docs", passing: "bug"}
        # name: (the triage rows of the earlier run, the aven blockers of
        # each task, the tasks that the earlier run noted, the tasks that
        # move only for the order)
        cases = {
            "a row orders the tasks": (
                [{"ref": skipped}, {"ref": passing, "after": [skipped]}],
                {},
                [],
                [skipped],
            ),
            "aven records the blockers": (
                [{"ref": r} for r in (skipped, middle, passing)],
                {passing: [middle], middle: [skipped]},
                [],
                [skipped, middle],
            ),
            "a noted task waits for the task": (
                [{"ref": skipped}, {"ref": passing, "after": [skipped]}],
                {},
                [passing],
                [skipped],
            ),
        }

        def counted(n, noun):
            return f"{n} {noun}{'s' if n > 1 else ''}"

        for name, (rows, deps, noted, waited) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first = self.earlier_run(tmp, (), [])
                for ref, blockers in deps.items():
                    aven_dependencies(env, ref, unresolved=blockers)
                triage(tmp, repo, in_session(env, "first"), *rows)
                for ref in noted:
                    ultraclose(
                        *set_args(ref, "noted"), cwd=repo, env=in_session(env, "first")
                    )
                for ref in labels:
                    aven_shown_task(env, ref, labels=[labels[ref]])
                second = Path(tmp, "second").resolve()
                out = ultraclose(
                    "init", "--run", str(second), "--label", "bug", cwd=repo, env=env
                )
                pending = sorted(set(waited + [passing]) - set(noted))
                lines = [
                    f"replaced the run at {first}",
                    f"moved {counted(len(pending), 'unfinished task')} of that run to"
                    " the new run:",
                    " ".join(f"{r} (pending)" for r in pending),
                ]
                if noted:
                    lines += [
                        f"moved {counted(len(noted), 'noted task')} of that run to the"
                        " new run:",
                        " ".join(noted),
                    ]
                why = "a moved task waits for it"
                if len(waited) > 1:
                    why = "moved tasks wait for them"
                lines += [
                    f"moved {counted(len(waited), 'pending task')} that the queue"
                    f" filters leave out, because {why}:",
                ] + [f"{r}: it carries no label bug" for r in waited]
                self.assertEqual(out.splitlines()[: len(lines)], lines)
                self.assertNotIn("in that run:", out)
                self.assertEqual(
                    sorted(state_of(second)["tasks"]), sorted(pending + noted)
                )
                self.assertEqual(state_of(first)["tasks"], {})
                launches = json.loads(ultraclose("next", cwd=repo, env=env))
                self.assertEqual([t["task"]["ref"] for t in launches], [skipped])

    def test_init_moves_blocker_that_aven_recorded_after_the_triage(self):
        # The earlier run took both tasks with no order. Then aven recorded
        # that the bug task waits for the docs task, so the after list of
        # the bug task lacks the docs task.
        passing, skipped = "APP-0001", "APP-0002"
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = self.earlier_run(
                tmp, (), [{"ref": passing}, {"ref": skipped}]
            )
            self.assertEqual(state_of(first)["tasks"][passing]["after"], [])
            aven_dependencies(env, passing, unresolved=[skipped])
            aven_shown_task(env, passing, labels=["bug"])
            aven_shown_task(env, skipped, labels=["docs"])
            second = Path(tmp, "second").resolve()
            out = ultraclose(
                "init", "--run", str(second), "--label", "bug", cwd=repo, env=env
            )
            self.assertEqual(
                out.splitlines()[:5],
                [
                    f"replaced the run at {first}",
                    "moved 2 unfinished tasks of that run to the new run:",
                    f"{passing} (pending) {skipped} (pending)",
                    "moved 1 pending task that the queue filters leave out, because"
                    " a moved task waits for it:",
                    f"{skipped}: it carries no label bug",
                ],
            )
            self.assertNotIn("in that run:", out)
            self.assertEqual(state_of(first)["tasks"], {})
            # The new run orders the tasks by the aven blocker, so next
            # starts the blocker first.
            tasks = state_of(second)["tasks"]
            self.assertEqual(
                {r: t["after"] for r, t in tasks.items()},
                {passing: [skipped], skipped: []},
            )
            launches = json.loads(ultraclose("next", cwd=repo, env=env))
            self.assertEqual([t["task"]["ref"] for t in launches], [skipped])

    def test_init_asks_aven_for_no_task_without_filters(self):
        # aven records a blocker of the pending task after its triage. An
        # init without filters moves the task with its stored after list.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = self.earlier_run(tmp, (), [{"ref": "APP-0001"}])
            aven_dependencies(env, "APP-0001", unresolved=["APP-0009"])
            second = Path(tmp, "second").resolve()
            out = ultraclose("init", "--run", str(second), cwd=repo, env=env)
            self.assertEqual(aven_shown(env), [])
            self.assertEqual(state_of(second)["tasks"]["APP-0001"]["after"], [])
            self.assertNotIn("queue filters", out)

    def test_init_leaves_pending_task_whose_blocker_filters_leave_out(self):
        # aven records an open blocker of the bug task, and the earlier
        # run never took that blocker. The next command waits only for the
        # tasks that the run holds.
        task, blocker, later = "APP-0001", "APP-0002", "APP-0003"
        waits = f"it waits for {blocker}, which the queue filters leave out"
        left = "left 1 pending task that the queue filters leave out in that run:"
        # Each case gives the label of the task, the label of the blocker,
        # and the triage rows of the earlier run. It ends with the lines
        # that init prints after the line that names the earlier run, the
        # tasks that move, and the tasks that next starts in the new run.
        # None skips the check of next.
        cases = {
            "a blocker that the filters leave out": (
                "bug",
                "docs",
                [{"ref": task}],
                [left, f"{task}: {waits}"],
                [],
                [],
            ),
            "a task and its blocker that the filters leave out": (
                "docs",
                "docs",
                [{"ref": task}],
                [left, f"{task}: it carries no label bug, and {waits}"],
                [],
                [],
            ),
            "a blocker that the filters let in": (
                "bug",
                "bug",
                [{"ref": task}],
                [
                    "moved 1 unfinished task of that run to the new run:",
                    f"{task} (pending)",
                ],
                [task],
                [task],
            ),
            # Init moves the task so that it lands before the task that
            # waits for it, and it prints the blocker that the task waits
            # for.
            "a moved task waits for the task": (
                "bug",
                "docs",
                [{"ref": task}, {"ref": later, "after": [task]}],
                [
                    "moved 2 unfinished tasks of that run to the new run:",
                    f"{task} (pending) {later} (pending)",
                    "moved 1 pending task that the queue filters leave out, because"
                    " a moved task waits for it:",
                    f"{task}: {waits}",
                ],
                [task, later],
                None,
            ),
        }
        for name, (mine, theirs, rows, lines, moved, starts) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first = self.earlier_run(tmp, (), [])
                aven_dependencies(env, task, unresolved=[blocker])
                triage(tmp, repo, in_session(env, "first"), *rows)
                aven_shown_task(env, task, labels=[mine])
                aven_shown_task(env, blocker, labels=[theirs])
                aven_shown_task(env, later, labels=["bug"])
                second = Path(tmp, "second").resolve()
                out = ultraclose(
                    "init", "--run", str(second), "--label", "bug", cwd=repo, env=env
                )
                self.assertEqual(
                    out.splitlines()[: 1 + len(lines)],
                    [f"replaced the run at {first}", *lines],
                )
                self.assertEqual(
                    aven_shown(env), [row["ref"] for row in rows] + [blocker]
                )
                self.assertEqual(sorted(state_of(second)["tasks"]), moved)
                self.assertEqual(
                    sorted(state_of(first)["tasks"]),
                    sorted({row["ref"] for row in rows} - set(moved)),
                )
                if starts is not None:
                    launches = json.loads(ultraclose("next", cwd=repo, env=env))
                    self.assertEqual([t["task"]["ref"] for t in launches], starts)

    def test_init_leaves_pending_task_whose_chain_of_blockers_filters_leave_out(self):
        # The bug task APP-0001 waits for the bug task APP-0002, which no
        # run holds. The triage command refuses APP-0002 when the filters
        # leave out a task on the chain of its blockers.
        task, blocker, other = "APP-0001", "APP-0002", "APP-0003"
        left = "that the queue filters leave out in that run:"
        chain = (
            f"it waits for {blocker}, which waits for {other}, which the queue"
            " filters leave out"
        )
        # APP-0002 waits for the docs task APP-0003. Each case gives the
        # tasks that the earlier run started and the refs of its pending
        # rows. It ends with the lines that init prints after the line
        # that names the earlier run. Then it gives the refs that init asks
        # aven to show, and the refs that remain in the earlier run.
        cases = {
            "a blocker that waits for a task outside both runs": (
                [],
                [task],
                [f"left 1 pending task {left}", f"{task}: {chain}"],
                [task, blocker, other],
                [task],
            ),
            "a blocker that waits for a pending task of the earlier run": (
                [],
                [task, other],
                [
                    f"left 2 pending tasks {left}",
                    f"{task}: {chain}",
                    f"{other}: it carries no label bug",
                ],
                [task, other, blocker],
                [task, other],
            ),
            "a chain that ends at a task that moves": (
                [other],
                [task],
                [
                    "moved 2 unfinished tasks of that run to the new run:",
                    f"{task} (pending) {other} (inflight)",
                ],
                [task, blocker],
                [],
            ),
        }
        labels = {task: "bug", blocker: "bug", other: "docs"}
        for name, (started, rows, lines, shown, stays) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first = self.earlier_run(
                    tmp, started, [{"ref": r} for r in rows]
                )
                aven_dependencies(env, task, unresolved=[blocker])
                aven_dependencies(env, blocker, unresolved=[other])
                for ref, label in labels.items():
                    aven_shown_task(env, ref, labels=[label])
                second = Path(tmp, "second").resolve()
                out = ultraclose(
                    "init", "--run", str(second), "--label", "bug", cwd=repo, env=env
                )
                self.assertEqual(
                    out.splitlines()[: 1 + len(lines)],
                    [f"replaced the run at {first}", *lines],
                )
                self.assertEqual(aven_shown(env), shown)
                self.assertEqual(sorted(state_of(first)["tasks"]), stays)
                moved = sorted(set(rows + started) - set(stays))
                self.assertEqual(sorted(state_of(second)["tasks"]), moved)
                if stays:
                    self.assertEqual(
                        json.loads(ultraclose("next", cwd=repo, env=env)), []
                    )

    def test_init_moves_task_that_starts_while_init_asks_aven(self):
        # The earlier session changes the task while init asks aven about
        # it, and init reads the earlier run again under its landing lock.
        # A start sets the task to inflight and creates its task directory.
        # Each case makes one of the two changes, and each change alone
        # moves the task. The value of each case is the state of the task
        # in the new run.
        cases = {
            "the earlier run starts it": "inflight",
            "the earlier run starts it and sets it back to pending": "pending",
        }
        for name, moved in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first = self.earlier_run(tmp, (), [{"ref": REF}])
                aven_shown_task(env, REF, labels=["docs"])
                if moved == "inflight":
                    st = state_of(first)
                    st["tasks"][REF]["state"] = "inflight"
                    changed = Path(tmp, "changed.json")
                    changed.write_text(json.dumps(st))
                    command = ["cp", str(changed), str(first / "state.json")]
                else:
                    command = ["mkdir", "-p", str(first / "tasks" / REF)]
                hook = Path(env["AVEN_ANSWERS"], f"{REF}.show.sh")
                hook.write_text(shlex.join(command) + "\n")
                second = Path(tmp, "second").resolve()
                out = ultraclose(
                    "init", "--run", str(second), "--label", "bug", cwd=repo, env=env
                )
                self.assertEqual(aven_shown(env), [REF])
                self.assertEqual(
                    out.splitlines()[:3],
                    [
                        f"replaced the run at {first}",
                        "moved 1 unfinished task of that run to the new run:",
                        f"{REF} ({moved})",
                    ],
                )
                self.assertNotIn("queue filters", out)
                self.assertEqual(state_of(first)["tasks"], {})
                self.assertEqual(state_of(second)["tasks"][REF]["state"], moved)

    def test_init_records_pull_request_branch_of_task_that_stays(self):
        # The earlier run records the branch of a pull request for a
        # pending task that has no task directory, such as a task that an
        # earlier version of the skill wrote. Init counts that task as a
        # task that the earlier run has not started.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, first = self.earlier_run(tmp, (), [{"ref": REF}])
            st = state_of(first)
            st["tasks"][REF].update(branch="fix/docs", pr="https://example.com/pr/1")
            (first / "state.json").write_text(json.dumps(st))
            # The earlier run did not start a task, so no command has created
            # the work clone, which holds the branch.
            git("branch", "fix/docs", cwd=cloned(repo, env), env=env)
            aven_shown_task(env, REF, labels=["docs"])
            second = Path(tmp, "second").resolve()
            out = ultraclose(
                "init", "--run", str(second), "--label", "bug", cwd=repo, env=env
            )
            self.assertEqual(
                out.splitlines()[1:3],
                [
                    "left 1 task with the branch of a pull request in that run:",
                    f"{REF} fix/docs pr=https://example.com/pr/1",
                ],
            )
            self.assertEqual(
                state_of(second)["left"],
                {REF: {"branch": "fix/docs", "pr": "https://example.com/pr/1"}},
            )

    def test_state_without_filters_key(self):
        # A run can continue from a state file that init wrote without the
        # filters key. That run has no queue filter.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, run = filtered_run(tmp)
            st = state_of(run)
            del st["config"]["filters"]
            (run / "state.json").write_text(json.dumps(st))
            self.assertEqual(filters_line(repo, env), "none")
            aven_listed_tasks(env, {"ref": "APP-0002", "labels": ["bug"]})
            rows = json.loads(ultraclose("untriaged", cwd=repo, env=env))
            self.assertEqual([row["ref"] for row in rows], ["APP-0002"])
            triage(tmp, repo, env, {"ref": "APP-0002"})
            self.assertEqual(aven_shown(env), [])
            ultraclose("config", "--skip-label", "bug", cwd=repo, env=env)
            self.assertEqual(filters_line(repo, env), "--skip-label bug")


def stale(copy):
    copy.write_text("// an older close-task.js\n")


def hard_linked(copy):
    os.link(copy, copy.with_name("second-link.js"))


def symlinked(copy):
    target = copy.with_name("target.js")
    copy.rename(target)
    copy.symlink_to(target)


def task_copy(run, ref):
    """The copy of close-task.js that the Workflow of a task loads."""
    return Path(run, "tasks", ref, "close-task.js")


def copy_text(ref, title, source=WORKFLOW):
    """The text of the copy of close-task.js that names one task.

    The copy matches the source script, except for two lines of its meta.
    The name line holds the ref, and the description line holds the
    title. With the title None, the copy keeps the description of the
    source.
    """
    lines = source.read_text().splitlines(keepends=True)
    values = {"name": f"close {ref}", "description": title}
    for n, (key, value) in enumerate(values.items(), 1):
        if not lines[n].startswith(f"  {key}: "):
            raise AssertionError(f"line {n + 1} of {source} does not hold the {key}")
        if value is not None:
            lines[n] = f"  {key}: {json.dumps(value)},\n"
    return "".join(lines)


def meta_of(script):
    """The meta that Node reads from the text of a Workflow script.

    Node runs the meta without the rest of the script, so a meta that
    reads the input of the script fails.
    """
    meta, end, _ = script.partition("\n}\n")
    program = meta.replace("export const meta", "const meta", 1) + end
    p = subprocess.run(
        [NODE, "-"],
        input=program + "process.stdout.write(JSON.stringify(meta))\n",
        capture_output=True,
        encoding="utf-8",
        check=True,
    )
    return json.loads(p.stdout)


class WorkflowCopyTest(unittest.TestCase):
    """Each task launches from its own copy of close-task.js.

    The meta of the copy names the task, so the Workflow list shows which
    task each Workflow closes.
    """

    # The title that the triage helper gives a task.
    TITLE = "t"
    # A second task of the run.
    OTHER = "APP-0002"
    # The commands that print the Workflow input of the first task, each
    # with the function that reads the input from the output.
    LAUNCHES = {
        "next": (["next"], lambda out: json.loads(out)[0]),
        "args": (["args", REF], json.loads),
    }
    # Titles that must reach the description of the meta unchanged.
    TITLES = {
        "a plain title": "The list shows one name for every task",
        "quotes": """It's a "quoted" `title`""",
        "backslashes": "C:\\new\\table\\x41 and a last \\",
        "an interpolation": "${args.run} #{x} $(id) \\1 \\g<0>",
        "the end of a comment and of a script": "*/ }; // </script>",
        "several lines": "one\ntwo\r\nthree",
        "line separators": "one\u2028two\u2029three",
        "control characters": "a\x00b\x1bc",
        "characters outside ASCII": "na\u00efve \u65e5\u672c\u8a9e \U0001f600",
    }
    # Titles that hold no text. The Workflow tool refuses an empty
    # description, so each copy keeps the description of close-task.js.
    BLANK = {"an empty title": "", "a title of spaces": "   "}

    def start_run(self, tmp, script=SCRIPT):
        """Start a run with one pending task, and return the repo and the env."""
        repo, env = launchable_repo(tmp)
        run = Path(tmp, "run")
        ultraclose("init", "--run", str(run), cwd=repo, env=env, script=script)
        triage(tmp, repo, env, {"ref": REF})
        return repo, env

    def assert_loadable(self, copy, text):
        """The Workflow tool loads only a regular file with one hard link."""
        self.assertFalse(copy.is_symlink(), "the copy is a symlink")
        self.assertTrue(copy.is_file(), "the copy is not a regular file")
        self.assertEqual(copy.stat().st_nlink, 1)
        self.assertEqual(copy.read_text(), text)

    def installed_skill(self, tmp):
        """Lay the scripts out as home-manager installs them.

        The skill directory holds symlinks into a store, and each store
        file has a second hard link, as Nix store optimisation leaves it.
        """
        store, skill = Path(tmp, "store"), Path(tmp, "skill")
        store.mkdir()
        skill.mkdir()
        for source in (SCRIPT, WORKFLOW):
            stored = store / source.name
            shutil.copyfile(source, stored)
            os.link(stored, store / f"{source.name}.link")
            (skill / source.name).symlink_to(stored)
        return skill / SCRIPT.name

    def titled_copies(self, tmp):
        """Start one task per title of TITLES and BLANK in one run.

        Return the ref and the title of each task and the text of its
        copy, by the name of the title.
        """
        titles = {**self.TITLES, **self.BLANK}
        refs = {name: f"APP-{n:04}" for n, name in enumerate(titles)}
        rows = [{"ref": refs[name], "title": title} for name, title in titles.items()]
        repo, env = launchable_repo(tmp)
        run = Path(tmp, "run")
        limit = str(len(rows))
        ultraclose("init", "--run", str(run), "--limit", limit, cwd=repo, env=env)
        triage(tmp, repo, env, *rows)
        started = json.loads(ultraclose("next", cwd=repo, env=env))
        texts = {t["task"]["ref"]: Path(t["script"]).read_text() for t in started}
        return {
            name: (refs[name], title, texts[refs[name]])
            for name, title in titles.items()
        }

    def test_next_writes_copy_of_each_task(self):
        layouts = {
            "plain files": lambda tmp: SCRIPT,
            "symlinks to hard-linked store files": self.installed_skill,
        }
        for name, layout in layouts.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                script = layout(tmp)
                repo, env = self.start_run(tmp, script)
                triage(tmp, repo, env, {"ref": self.OTHER, "title": "u"})
                run = Path(tmp, "run").resolve()
                copies = {ref: task_copy(run, ref) for ref in (REF, self.OTHER)}
                started = json.loads(
                    ultraclose("next", cwd=repo, env=env, script=script)
                )
                # The script field of each input names the copy of its task.
                self.assertEqual(
                    {t["task"]["ref"]: Path(t["script"]) for t in started}, copies
                )
                self.assert_loadable(copies[REF], copy_text(REF, self.TITLE))
                self.assert_loadable(copies[self.OTHER], copy_text(self.OTHER, "u"))
                # The run holds no other copy of the script.
                self.assertEqual(
                    sorted(run.rglob("close-task.js*")), sorted(copies.values())
                )

    def test_launch_replaces_copy_that_workflow_refuses(self):
        damages = {
            "a missing copy": Path.unlink,
            "a stale copy": stale,
            "a copy with a second hard link": hard_linked,
            "a symlink to a file that holds the text of the copy": symlinked,
        }
        for command, (args, workflow_input) in self.LAUNCHES.items():
            for name, damage in damages.items():
                with (
                    self.subTest(f"{command} replaces {name}"),
                    tempfile.TemporaryDirectory() as tmp,
                ):
                    repo, env = self.start_run(tmp)
                    copy = task_copy(Path(tmp, "run").resolve(), REF)
                    copy.parent.mkdir()
                    copy.write_text(copy_text(REF, self.TITLE))
                    damage(copy)
                    task = workflow_input(ultraclose(*args, cwd=repo, env=env))
                    # SKILL.md names the copy by the script field of the input.
                    self.assertEqual(Path(task["script"]), copy)
                    self.assert_loadable(copy, copy_text(REF, self.TITLE))

    def test_launch_keeps_loadable_copy(self):
        # Workflow refuses a script that a command replaces during the load.
        # name: the commands that start the running task again
        relaunches = {
            "args": [["args", REF]],
            "next": [set_args(REF, "noted"), ["set", REF, "pending"], ["next"]],
        }
        for name, commands in relaunches.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp)
                copy = Path(launch["script"])
                before = copy.stat()
                for command in commands:
                    ultraclose(*command, cwd=repo, env=env)
                after = copy.stat()
                self.assertEqual(
                    (after.st_ino, after.st_mtime_ns),
                    (before.st_ino, before.st_mtime_ns),
                )

    def test_relaunch_follows_script_and_title(self):
        # A later version of the skill changes close-task.js, and a later
        # triage changes the title of the task.
        with tempfile.TemporaryDirectory() as tmp:
            script = self.installed_skill(tmp)
            source = script.with_name("close-task.js")
            repo, env = self.start_run(tmp, script)
            launch = json.loads(ultraclose("next", cwd=repo, env=env, script=script))
            copy = Path(launch[0]["script"])
            self.assert_loadable(copy, copy_text(REF, self.TITLE))
            with source.open("a") as f:
                f.write("// a later line\n")
            triage(tmp, repo, env, {"ref": REF, "title": "a later title"})
            relaunch = json.loads(
                ultraclose("args", REF, cwd=repo, env=env, script=script)
            )
            self.assertEqual(Path(relaunch["script"]), copy)
            self.assertTrue(copy.read_text().endswith("// a later line\n"))
            self.assert_loadable(copy, copy_text(REF, "a later title", source))

    def test_launch_refuses_script_whose_meta_value_spans_lines(self):
        # Each copy differs from close-task.js in one line per value. So
        # the commands refuse a script whose value takes two lines.
        # name: the two lines that replace the line of the value
        splits = {
            "after the key": lambda head, value: f"{head}:\n    {value}",
            "inside the value": lambda head, value: f"{head}: 'a ' +\n    {value}",
        }
        # A task without a title keeps the description of close-task.js,
        # and the commands refuse its script all the same.
        titles = {"a title": self.TITLE, "an empty title": ""}
        # A titled task that the next command picks after the first task.
        later = "APP-9000"
        cases = itertools.product(
            self.LAUNCHES.items(),
            enumerate(("name", "description"), 1),
            splits.items(),
            titles.items(),
        )
        for (command, (args, _)), (n, key), (split, join), (named, title) in cases:
            with (
                self.subTest(f"{command} with a {key} split {split} for {named}"),
                tempfile.TemporaryDirectory() as tmp,
            ):
                script = self.installed_skill(tmp)
                source = script.with_name("close-task.js")
                lines = source.read_text().splitlines(keepends=True)
                head, value = lines[n].split(": ", 1)
                self.assertEqual(head, f"  {key}")
                lines[n] = join(head, value)
                source.write_text("".join(lines))
                repo, env = launchable_repo(tmp)
                run = Path(tmp, "run")
                ultraclose(
                    *("init", "--run", str(run), "--limit", "2"),
                    cwd=repo,
                    env=env,
                    script=script,
                )
                rows = [{"ref": REF, "title": title}, {"ref": later, "title": "u"}]
                triage(tmp, repo, env, *rows)
                message = refused(*args, cwd=repo, env=env, script=script)
                self.assertIn(
                    f"the meta of close-task.js must hold its {key} on one line",
                    message,
                )
                # The command fails before it starts any task.
                tasks = state_of(run)["tasks"]
                self.assertEqual(
                    {ref: t["state"] for ref, t in tasks.items()},
                    {REF: "pending", later: "pending"},
                )
                self.assertEqual(list(work_of(repo).glob("t-*")), [])
                self.assertEqual(list(run.rglob("close-task.js*")), [])

    def test_copy_differs_from_script_only_in_name_and_description(self):
        with tempfile.TemporaryDirectory() as tmp:
            for name, (ref, title, text) in self.titled_copies(tmp).items():
                with self.subTest(name):
                    kept = None if name in self.BLANK else title
                    self.assertEqual(text, copy_text(ref, kept))
                    # The Workflow tool refuses a script file that holds a
                    # control character.
                    self.assertNotRegex(text, r"[^\n -~]")

    @unittest.skipUnless(NODE, "node is not on PATH")
    def test_meta_of_copy_names_task(self):
        source = meta_of(WORKFLOW.read_text())
        with tempfile.TemporaryDirectory() as tmp:
            for name, (ref, title, text) in self.titled_copies(tmp).items():
                with self.subTest(name):
                    description = source["description"] if name in self.BLANK else title
                    self.assertEqual(
                        meta_of(text),
                        {**source, "name": f"close {ref}", "description": description},
                    )


class ArgsTest(unittest.TestCase):
    """The args command prints the Workflow input that relaunches a task."""

    def test_resume_carries_stored_summary_and_notes(self):
        both = {"summary": "a summary\n", "notes": "a note\n"}
        kept = {"summary": "a summary", "notes": "a note"}
        # name: (the text of each stored file, the commits of the task
        # branch, the flags, the resume field)
        cases = {
            "both files": (both, 1, [], {"round": 1, "lastRound": 2, **kept}),
            "no file": (
                {},
                1,
                [],
                {"round": 1, "lastRound": 2, "summary": "", "notes": ""},
            ),
            "only the summary": (
                {"summary": "a summary\n"},
                1,
                [],
                {"round": 1, "lastRound": 2, "summary": "a summary", "notes": ""},
            ),
            "an empty notes file": (
                {"summary": "a summary\n", "notes": ""},
                1,
                [],
                {"round": 1, "lastRound": 2, "summary": "a summary", "notes": ""},
            ),
            "text of several paragraphs": (
                {"summary": "one\n\ntwo\n", "notes": "\nthree\nfour\n\n"},
                1,
                [],
                {
                    "round": 1,
                    "lastRound": 2,
                    "summary": "one\n\ntwo",
                    "notes": "three\nfour",
                },
            ),
            "--final": (both, 1, ["--final"], {"round": 1, "lastRound": 1, **kept}),
            "--sync": (
                both,
                1,
                ["--sync", "the merge conflicts"],
                {
                    "round": 1,
                    "lastRound": 2,
                    "sync": "the merge conflicts",
                    **kept,
                },
            ),
            "--sync and a branch without a commit": (
                both,
                0,
                ["--sync", "the merge conflicts"],
                {
                    "round": 1,
                    "lastRound": 2,
                    "sync": "the merge conflicts",
                    **kept,
                },
            ),
            # The task starts again at the implementer. StoredTextTest
            # covers the files that this launch leaves.
            "a branch without a commit": (both, 0, [], None),
        }
        for name, (files, commits, flags, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp, commits)
                for key, text in files.items():
                    Path(launch["task"]["dir"], STORED_FILES[key]).write_text(text)
                relaunch = json.loads(
                    ultraclose("args", REF, *flags, cwd=repo, env=env)
                )
                self.assertEqual(relaunch["task"].get("resume"), want)
                # The rest of the input matches the first launch.
                relaunch["task"].pop("resume", None)
                self.assertEqual(relaunch, launch)


# The error of an agent that a usage limit stopped, as Claude Code 2.1
# writes it.
LIMIT = "You've hit your weekly limit \u00b7 resets Nov 26, 8am (America/New_York)"
# The error of an agent that an expired login stopped, as Claude Code 2.1
# writes it.
LOGIN = "Login expired \u00b7 Please run /login"
# The error of an agent that no usage limit and no expired login stopped.
BROKEN = "API Error: Connection error."


def progress(*errors, model=FABLE):
    """The workflowProgress list of the output file of a Workflow.

    One agent finished, and then one agent per error ran. An error of None
    stands for an agent that finished.
    """
    rows = [{"type": "workflow_phase", "index": 1, "title": "Implement"}]
    for n, error in enumerate((None, *errors), 1):
        row = {
            "type": "workflow_agent",
            "index": n,
            "label": f"agent {n}",
            "model": model,
            "state": "error" if error else "done",
        }
        rows.append({**row, "error": error} if error else row)
    return rows


def output_file(tmp, *errors, **fields):
    """Write the output file of a Workflow of REF, and return its path.

    The last agents of the Workflow failed with the errors. The fields
    replace the fields of a result whose implementer returned nothing.
    """
    result = {
        "ref": REF,
        "status": "error",
        "relaunch": f"ultraclose.py args {REF}",
        **fields,
    }
    path = Path(tmp, "workflow.output")
    path.write_text(json.dumps({"result": result, "workflowProgress": progress(*errors)}))
    return str(path)


class StoppedLaunchTest(unittest.TestCase):
    """A usage limit or an expired login stops the launches of the run."""

    # The start of each action that holds the launches back.
    WAIT = "Do not launch a Workflow, because a usage limit stopped an agent"
    RESET = "`ultraclose.py next --usage-reset`"
    SIGN_IN = "Do not launch a Workflow, because an expired login stopped an agent"
    SIGNED_IN = "`ultraclose.py next --signed-in`"
    STEP = "Relaunch each task that a usage limit or an expired login stopped"

    def action(self, repo, env):
        """The text of the ACTION line of status."""
        return ultraclose("status", cwd=repo, env=env).rpartition("\nACTION ")[2]

    def test_only_a_limit_or_a_login_that_ends_the_launch_counts(self):
        # Each text of an error, with the cause that the script finds.
        texts = {
            LIMIT: "usageLimit",
            f"{LIMIT} \u00b7 out of usage credits": "usageLimit",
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
            BROKEN: None,
        }
        stop_of = load_script().stop_of
        for text, cause in texts.items():
            with self.subTest(text):
                stop = stop_of({"workflowProgress": progress("x", text)})
                self.assertEqual(stop, cause and (cause, {"text": text, "model": FABLE}))
        # The retry of the agent finished, so the error did not end the
        # launch.
        for text in (LIMIT, LOGIN):
            self.assertIsNone(stop_of({"workflowProgress": progress(text, None)}))
        self.assertIsNone(stop_of({}))

    def test_an_expired_login_stops_the_launches_until_the_user_signs_in(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = running_task(tmp)
            triage(tmp, repo, env, {"ref": "APP-0001"})
            file = output_file(tmp, LOGIN, LOGIN)
            out = ultraclose("stopped", REF, file, cwd=repo, env=env)
            self.assertIn("does not count as the one relaunch of the task", out)
            action = out.rpartition("\nACTION ")[2].strip()
            for part in (self.SIGN_IN, LOGIN, "ask the user to run `/login`", self.SIGNED_IN):
                self.assertIn(part, action)
            self.assertIn(str(REFERENCES / "resume.md"), action)
            # The reset of a usage limit does not renew the login.
            for flags in ([], ["--usage-reset"]):
                idle = finished("next", *flags, cwd=repo, env=env)
                self.assertEqual(json.loads(idle.stdout), [])
                self.assertEqual(idle.stderr.strip(), f"ACTION {action}")
            self.assertIn(self.SIGN_IN, refused("args", REF, cwd=repo, env=env))
            self.assertEqual(status_values(repo, env, "expired login"), [LOGIN])
            self.assertEqual(self.action(repo, env).strip(), action)
            signed_in = finished("next", "--signed-in", cwd=repo, env=env)
            [launch] = json.loads(signed_in.stdout)
            self.assertEqual(launch["task"]["ref"], "APP-0001")
            self.assertIn(self.STEP, signed_in.stderr)
            self.assertIn(f"`ultraclose.py args {REF}`", signed_in.stderr)
            self.assertEqual(status_values(repo, env, "expired login"), [])
            ultraclose("args", REF, cwd=repo, env=env)
            self.assertNotIn(self.STEP, self.action(repo, env))

    def test_a_usage_limit_outlasts_an_expired_login(self):
        # The check of the limit needs a login, so the login comes first,
        # whichever error the run recorded last.
        for errors in ((LIMIT, LOGIN), (LOGIN, LIMIT)):
            with self.subTest(errors), tempfile.TemporaryDirectory() as tmp:
                repo, env, _ = running_task(tmp)
                for error in errors:
                    file = output_file(tmp, error)
                    out = ultraclose("stopped", REF, file, cwd=repo, env=env)
                self.assertIn(self.SIGN_IN, out)
                signed_in = finished("next", "--signed-in", cwd=repo, env=env)
                self.assertIn(self.WAIT, signed_in.stderr)
                reset = finished("next", "--usage-reset", cwd=repo, env=env)
                self.assertIn(f"`ultraclose.py args {REF}`", reset.stderr)

    def test_a_usage_limit_stops_the_launches_until_its_reset(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = running_task(tmp)
            triage(tmp, repo, env, {"ref": "APP-0001"})
            relaunch = f"ultraclose.py args {REF} --final"
            out = ultraclose(
                "stopped",
                REF,
                output_file(tmp, LIMIT, LIMIT, relaunch=relaunch),
                cwd=repo,
                env=env,
            )
            self.assertIn("does not count as the one relaunch of the task", out)
            action = out.rpartition("\nACTION ")[2].strip()
            for part in (self.WAIT, LIMIT, f"on the model {FABLE}", self.RESET):
                self.assertIn(part, action)
            self.assertIn(str(REFERENCES / "resume.md"), action)
            # The pending task does not start, and the stopped task does
            # not relaunch.
            idle = finished("next", cwd=repo, env=env)
            self.assertEqual(json.loads(idle.stdout), [])
            self.assertEqual(idle.stderr.strip(), f"ACTION {action}")
            before = state_of(Path(tmp, "run"))
            self.assertIn(self.WAIT, refused("args", REF, cwd=repo, env=env))
            self.assertEqual(state_of(Path(tmp, "run")), before)
            self.assertEqual(
                status_values(repo, env, "usage limit"), [f"{LIMIT} model={FABLE}"]
            )
            status = ultraclose("status", cwd=repo, env=env)
            self.assertRegex(status, rf"(?m)^inflight {REF} \S+ waits for its relaunch \|")
            self.assertEqual(self.action(repo, env).strip(), action)
            # The reset starts the pending task, and it names the relaunch
            # of the stopped task until that relaunch.
            reset = finished("next", "--usage-reset", cwd=repo, env=env)
            [launch] = json.loads(reset.stdout)
            self.assertEqual(launch["task"]["ref"], "APP-0001")
            self.assertIn("Launch one Workflow per object", reset.stderr)
            for text in (reset.stderr, self.action(repo, env)):
                self.assertIn(self.STEP, text)
                self.assertIn(f"`{relaunch}`", text)
            self.assertEqual(status_values(repo, env, "usage limit"), [])
            ultraclose("args", REF, "--final", cwd=repo, env=env)
            status = ultraclose("status", cwd=repo, env=env)
            self.assertNotIn("waits for its relaunch", status)
            self.assertNotIn(self.STEP, status)

    def test_the_reset_names_the_relaunch_when_no_task_starts(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = running_task(tmp)
            ultraclose("stopped", REF, output_file(tmp, LIMIT), cwd=repo, env=env)
            reset = finished("next", "--usage-reset", cwd=repo, env=env)
            self.assertEqual(json.loads(reset.stdout), [])
            self.assertIn(f"`ultraclose.py args {REF}`", reset.stderr)
            self.assertNotIn("untriaged", reset.stderr)

    def test_an_approved_task_lands_during_a_usage_limit(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = running_task(tmp)
            triage(tmp, repo, env, {"ref": "APP-0001"})
            ultraclose("set", "APP-0001", "approved", cwd=repo, env=env)
            ultraclose("stopped", REF, output_file(tmp, LIMIT), cwd=repo, env=env)
            action = self.action(repo, env)
            self.assertTrue(action.startswith("Land each approved task"), action)
            self.assertIn(self.WAIT, action)

    def test_a_noted_task_needs_no_relaunch_after_the_reset(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = running_task(tmp)
            ultraclose("stopped", REF, output_file(tmp, LIMIT), cwd=repo, env=env)
            ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)
            reset = finished("next", "--usage-reset", cwd=repo, env=env)
            self.assertNotIn(self.STEP, reset.stderr)

    def test_another_end_of_a_launch_changes_nothing(self):
        # name: (the errors of the last agents, the fields of the result)
        cases = {
            "another error": ((BROKEN, BROKEN), {}),
            "a result that no agent failure ended": (
                (LIMIT,),
                {"status": "rejected", "relaunch": None},
            ),
        }
        for name, (errors, fields) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, _ = running_task(tmp)
                before = state_of(Path(tmp, "run"))
                file = output_file(tmp, *errors, **fields)
                out = ultraclose("stopped", REF, file, cwd=repo, env=env)
                self.assertEqual(
                    out,
                    "ACTION Neither a usage limit nor an expired login stopped the"
                    f" Workflow of {REF}. Take the rest of the action of its result.\n",
                )
                self.assertEqual(state_of(Path(tmp, "run")), before)

    def test_stopped_refuses_a_file_or_a_task_that_does_not_fit(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = running_task(tmp)

            def refusal(file):
                return refused("stopped", REF, file, cwd=repo, env=env)

            before = state_of(Path(tmp, "run"))
            self.assertIn("does not exist", refusal(str(Path(tmp, "missing"))))
            other = output_file(tmp, LIMIT, ref="APP-0001")
            self.assertIn("does not hold the result", refusal(other))
            empty = Path(tmp, "empty.output")
            empty.write_text("")
            self.assertIn("does not hold JSON", refusal(str(empty)))
            self.assertEqual(state_of(Path(tmp, "run")), before)
            ultraclose("set", REF, "approved", cwd=repo, env=env)
            before = state_of(Path(tmp, "run"))
            self.assertIn(f"{REF} is approved", refusal(output_file(tmp, LIMIT)))
            self.assertEqual(state_of(Path(tmp, "run")), before)

    def test_a_new_run_takes_the_usage_limit_and_the_expired_login(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            earlier, script = in_session(env, "first"), earlier_skill(tmp)
            first = str(Path(tmp, "first"))
            ultraclose("init", "--run", first, cwd=repo, env=earlier, script=script)
            triage(tmp, repo, earlier, {"ref": REF})
            ultraclose("next", cwd=repo, env=earlier)
            for error in (LIMIT, LOGIN):
                file = output_file(tmp, error)
                ultraclose("stopped", REF, file, cwd=repo, env=earlier)
            later = in_session(env, "second")
            second = str(Path(tmp, "second"))
            ultraclose("init", "--run", second, cwd=repo, env=later)
            self.assertIn(self.SIGN_IN, self.action(repo, later))
            signed_in = finished("next", "--signed-in", cwd=repo, env=later)
            self.assertIn(self.WAIT, signed_in.stderr)
            reset = finished("next", "--usage-reset", cwd=repo, env=later)
            self.assertIn(f"`ultraclose.py args {REF}`", reset.stderr)


class FileTest(unittest.TestCase):
    """The file command files the entries of a Workflow result as aven tasks."""

    MISC = "APP-0100"
    EPIC = "APP-0200"
    # A title that opens as a flag does, and a description that a shell
    # would change.
    FIX = {
        "title": "--force deletes a file",
        "type": "fix",
        "description": "A summary.\n\n## Observed\nIt runs `rm $HOME` \u2026",
    }
    FEAT = {"title": "Add a flag", "type": "feat", "description": "Another summary."}

    def reported(self, tmp, *flags, **fields):
        """A run whose task reported entries, and the output file of its Workflow."""
        repo, env, _ = running_task(tmp, flags=flags)
        aven_labels(env, "fix", "feat")
        aven_listed_tasks(
            env, {"ref": self.MISC, "title": "Miscellaneous", "is_epic": True}
        )
        fields = {"defects": [self.FIX, self.FEAT], "followups": [], **fields}
        return repo, env, output_file(tmp, status="approved", **fields)

    def filing(self, env):
        """The arguments of each aven command that files, labels, or links a task."""
        record = Path(env["AVEN_ANSWERS"], "filing.args")
        return record.read_text().splitlines() if record.exists() else []

    def fails(self, env, command, on=True):
        """Make the epic add or the related add command of aven fail, or repair it."""
        file = Path(env["AVEN_ANSWERS"], f"{command}.fails")
        file.touch() if on else file.unlink()

    def notes(self, tmp):
        file = Path(tmp, "run", "notes.md")
        return file.read_text().splitlines() if file.exists() else []

    def add(self, e):
        """The aven add command that creates the task of an entry."""
        flags = f"--project app --label {e['type']} --description-stdin"
        return f"add {flags} -- {e['title']}"

    def filed(self, ref, e, epic=MISC):
        """Each aven command of an entry whose task gets the given ref."""
        return [
            self.add(e),
            f"epic add {ref} {epic}",
            f"related add {ref} {REF}",
        ]

    def test_files_each_entry_with_its_label_epic_link_and_note(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp)
            out = ultraclose("file", REF, file, "D1", "d2", cwd=repo, env=env)
            self.assertEqual(
                self.filing(env),
                self.filed("APP-N001", self.FIX) + self.filed("APP-N002", self.FEAT),
            )
            text = Path(env["AVEN_ANSWERS"], "APP-N001.description").read_text()
            self.assertEqual(text, self.FIX["description"])
            self.assertEqual(
                out.splitlines(),
                [
                    'FILED APP-N001 for D1 type=fix epic=APP-0100 "--force deletes a file".',
                    'FILED APP-N002 for D2 type=feat epic=APP-0100 "Add a flag".',
                ],
            )
            self.assertEqual(
                self.notes(tmp),
                [
                    '- Filed APP-N001 (fix, epic APP-0100), "--force deletes a file",'
                    f" for a defect that {REF} reported.",
                    '- Filed APP-N002 (feat, epic APP-0100), "Add a flag", for a'
                    f" defect that {REF} reported.",
                ],
            )

    def test_creates_a_label_that_aven_does_not_know(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp)
            aven_labels(env, "fix")
            ultraclose("file", REF, file, "D1", "D2", cwd=repo, env=env)
            self.assertEqual(self.filing(env)[0], "label create feat")
            self.assertEqual(sum("label" in c.split()[0] for c in self.filing(env)), 1)

    def test_gives_each_task_the_labels_of_the_flags(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp)
            aven_labels(env, "fix", "feat", "self-improve")
            ultraclose("config", "--skip-label", "self-improve", cwd=repo, env=env)
            aven_labels(env, "fix", "feat")
            for ref in ("APP-N001", "APP-N002"):
                aven_shown_task(env, ref, labels=["fix", "self-improve"])
            flags = ["--label", "self-improve", "--label", "fix"]
            ultraclose("file", REF, file, "D1", "D2", *flags, cwd=repo, env=env)
            calls = self.filing(env)
            self.assertEqual(calls[0], "label create self-improve")
            labels = [c.split(" --description")[0] for c in calls if c.startswith("add")]
            self.assertEqual(
                labels,
                [
                    "add --project app --label fix --label self-improve",
                    "add --project app --label feat --label self-improve --label fix",
                ],
            )
            for line in self.notes(tmp):
                self.assertIn("the run skips the label self-improve", line)

    def test_epic_of_each_entry(self):
        moved = "APP-0400"
        # name: (the epic of the reporting task, whether that epic is open,
        # the flags, the epic of the defect, the epic of the follow-up)
        cases = {
            "an open epic": (self.EPIC, True, [], self.MISC, self.EPIC),
            "a closed epic": (self.EPIC, False, [], self.MISC, self.MISC),
            "an epic of another project": (moved, True, [], self.MISC, self.MISC),
            "no epic": (None, False, [], self.MISC, self.MISC),
            "the flag": (
                self.EPIC,
                True,
                ["--epic", "APP-0300"],
                "APP-0300",
                "APP-0300",
            ),
        }
        for name, (epic, is_open, flags, defect_epic, follow_epic) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, file = self.reported(tmp, followups=[self.FEAT])
                parent = {"ref": epic, "open": is_open} if epic else None
                aven_shown_task(env, REF, epic_parent=parent)
                aven_shown_task(env, "APP-0300", is_epic=True)
                aven_shown_task(env, moved, is_epic=True, project="x")
                ultraclose("file", REF, file, "D1", "F1", *flags, cwd=repo, env=env)
                self.assertEqual(
                    self.filing(env),
                    self.filed("APP-N001", self.FIX, defect_epic)
                    + self.filed("APP-N002", self.FEAT, follow_epic),
                )
                self.assertIn("for a follow-up that", self.notes(tmp)[1])

    def test_note_names_the_filters_that_leave_out_the_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp, "--status", "todo")
            aven_shown_task(env, "APP-N001", status="inbox")
            out = ultraclose("file", REF, file, "D1", "D2", cwd=repo, env=env)
            why = (
                " The queue filters of the run leave it out: its status inbox is"
                " not todo."
            )
            first, second = self.notes(tmp)
            self.assertTrue(first.endswith(why), first)
            self.assertNotIn("filters", second)
            self.assertIn(why, out)

    def test_filters_read_the_epic_that_the_command_gives(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp)
            aven_shown_task(env, self.EPIC, is_epic=True)
            ultraclose("config", "--skip-epic", self.EPIC, cwd=repo, env=env)
            ultraclose("file", REF, file, "D1", "--epic", self.EPIC, cwd=repo, env=env)
            self.assertIn(f"the run skips the epic {self.EPIC}", self.notes(tmp)[0])

    def test_second_call_finishes_the_task_of_a_failed_call(self):
        for command in ("epic", "related"):
            with self.subTest(command), tempfile.TemporaryDirectory() as tmp:
                repo, env, file = self.reported(tmp)
                self.fails(env, command)
                call = ("file", REF, file, "D1", "D2")
                message = refused(*call, cwd=repo, env=env)
                self.assertIn("the database is locked", message)
                self.assertEqual(self.notes(tmp), [])
                self.fails(env, command, on=False)
                if command == "related":
                    aven_shown_task(env, "APP-N001", epic_parent={"ref": self.MISC})
                ultraclose(*call, cwd=repo, env=env)
                self.assertEqual(
                    self.filing(env),
                    self.filed("APP-N001", self.FIX) + self.filed("APP-N002", self.FEAT),
                )
                self.assertEqual(len(self.notes(tmp)), 2)

    def test_files_no_entry_twice(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp)
            ultraclose("file", REF, file, "D1", "D1", cwd=repo, env=env)
            before = self.filing(env)
            self.assertEqual(before, self.filed("APP-N001", self.FIX))
            # The result of a relaunch lists the entry at another place.
            again = output_file(tmp, defects=[self.FEAT, self.FIX])
            out = ultraclose("file", REF, again, "D2", cwd=repo, env=env)
            self.assertEqual(
                out.strip(), "KEPT APP-N001, which an earlier call filed for D2"
            )
            self.assertEqual(self.filing(env), before)
            ultraclose("file", REF, again, "D1", cwd=repo, env=env)
            self.assertEqual(
                self.filing(env), before + self.filed("APP-N002", self.FEAT)
            )

    def test_files_an_entry_again_after_its_task_was_deleted(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp)
            ultraclose("file", REF, file, "D1", cwd=repo, env=env)
            aven_shown_task(env, "APP-N001", deleted=True)
            out = ultraclose("file", REF, file, "D1", cwd=repo, env=env)
            self.assertIn("FILED APP-N002 for D1", out)

    def test_refusals_file_nothing(self):
        # name: (the arguments after the ref, part of the message)
        cases = {
            "an entry past the end": (["D1", "D3"], "its defects list has the length 2"),
            "an entry of an empty list": (["F1"], "its followups list has the length 0"),
            "the entry 0": (["D0"], "give D1 for the first entry"),
            "a bare number": (["1"], "give D1 for the first entry"),
            "no entry": ([], "ENTRY"),
            "a task as the epic": (["D1", "--epic", "APP-0001"], "is not an open epic"),
            "a closed epic": (["D1", "--epic", "APP-0002"], "is not an open epic"),
            "a deleted epic": (["D1", "--epic", "APP-0003"], "is not an open epic"),
            "an epic of another project": (
                ["D1", "--epic", "APP-0004"],
                "belongs to the project x",
            ),
            "an unknown epic": (["D1", "--epic", "NOPE-0001"], "unknown-ref"),
        }
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp)
            aven_shown_task(env, "APP-0002", is_epic=True, status="done")
            aven_shown_task(env, "APP-0003", is_epic=True, deleted=True)
            aven_shown_task(env, "APP-0004", is_epic=True, project="x")
            for name, (args, part) in cases.items():
                with self.subTest(name):
                    self.assertIn(
                        part, refused("file", REF, file, *args, cwd=repo, env=env)
                    )
            with self.subTest("the result of another task"):
                message = refused("file", "APP-0001", file, "D1", cwd=repo, env=env)
                self.assertIn("does not hold the result of a Workflow", message)
            self.assertEqual(self.filing(env), [])
            self.assertEqual(self.notes(tmp), [])

    def test_a_project_without_an_open_miscellaneous_epic(self):
        misc = {"ref": self.MISC, "title": "Miscellaneous", "is_epic": True}
        # name: (the epics of the project, the command that the error gives)
        cases = {
            "no epic": ([], "`aven add --project app Miscellaneous --epic`"),
            "another epic": (
                [{**misc, "title": "Other"}],
                "`aven add --project app Miscellaneous --epic`",
            ),
            "a deleted epic": (
                [{**misc, "deleted": True}],
                "`aven add --project app Miscellaneous --epic`",
            ),
            "a closed epic": (
                [{**misc, "status": "done"}],
                f"`aven edit {self.MISC} --status inbox`",
            ),
        }
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, file = self.reported(tmp)
            for name, (epics, command) in cases.items():
                with self.subTest(name):
                    aven_listed_tasks(env, *epics)
                    message = refused("file", REF, file, "D1", cwd=repo, env=env)
                    self.assertIn(command, message)
                    self.assertEqual(self.filing(env), [])


class StoredTextTest(unittest.TestCase):
    """A launch at the implementer starts with no stored summary or notes.

    The text of an earlier attempt describes work that the new implementer
    replaces. An implementer can commit and stop before it stores its own
    text, and the relaunch after it must not carry the earlier text.
    """

    def test_launch_at_implementer_removes_stored_text(self):
        earlier = {"summary": "an earlier attempt", "notes": "its caveat"}
        # name: (the commits of the task branch, the commands that launch
        # the task again, whether that launch starts at the implementer)
        cases = {
            "args on a branch without a commit": (0, [["args", REF]], True),
            "next after the task returns to pending": (
                1,
                [set_args(REF, "noted"), ["set", REF, "pending"], ["next"]],
                True,
            ),
            "args on a branch with a commit": (1, [["args", REF]], False),
            "--sync on a branch without a commit": (
                0,
                [["args", REF, "--sync", "the merge conflicts"]],
                False,
            ),
        }
        for name, (commits, commands, fresh) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp, commits)
                d = Path(launch["task"]["dir"])
                for key, text in earlier.items():
                    (d / STORED_FILES[key]).write_text(text + "\n")
                for command in commands:
                    ultraclose(*command, cwd=repo, env=env)
                self.assertEqual(
                    {key: (d / file).exists() for key, file in STORED_FILES.items()},
                    dict.fromkeys(STORED_FILES, not fresh),
                )
                # The agent of that launch commits and stops before it
                # stores its text. The next relaunch resumes at a review
                # round.
                empty_commit(launch["task"]["wt"], env, "wip of the launch")
                relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
                resume = relaunch["task"]["resume"]
                self.assertEqual(
                    {key: resume[key] for key in STORED_FILES},
                    dict.fromkeys(STORED_FILES, "") if fresh else earlier,
                )


# The branch of the task, and the name that keeps the branch of an earlier
# run as a reference.
BRANCH = f"task/{REF}"
KEPT = f"kept/{REF}"
# The word that stands for the path of the task worktree in a test case.
WT = "WORKTREE"
# A second task, which no run has started.
OTHER = "APP-0001"
# What the refusal says about a run and the work of an earlier run.
OWN_WORK = "a run resumes only its own work"
# The command that the refusal names for the work of an earlier run.
LEFTOVER = "ultraclose.py leftover <ref>"
# The sentence of the refusal that names the command to run after the
# cleanup, with the words of that command.
RETRY = "Then run ultraclose.py {}."
# What the leftover command prints for each step that it takes. A line
# about a branch takes the branch as its format argument. RENAMED also
# takes the branch that keeps the commits, and the count of those commits
# with its noun.
COMMITTED = "committed the uncommitted changes of the worktree {}"
REMOVED = "removed the worktree {}"
EMPTY_BRANCH = "deleted the branch {}, which held no commit that main lacks"
MERGED_BRANCH = "deleted the branch {}, whose change main holds"
RENAMED = (
    "renamed the branch {} to {}, which keeps its {} as a reference, and"
    " added a note to the aven task"
)
MOVED = f"{REF} has no leftover work. A new attempt starts on a new branch from main"
# The note that the leftover command adds to the aven task for a branch
# that it renames. The format arguments are the new name of the branch, its
# work clone, and its old name.
KEPT_NOTE = (
    "The branch {} of the clone {} holds an earlier attempt at this task. It"
    " had the name {} before. The branch stays as a reference only, so do not"
    " merge it and do not rebase onto it. A new attempt starts on a new branch"
    " from main."
)


def with_identity(tmp, env):
    """Give the commits of an environment a name and an email address.

    The leftover command commits with the git config of its caller, and
    the global config of clean_env() holds no identity. The file becomes
    the global config of the environment.
    """
    config = Path(tmp, "gitconfig")
    config.write_text("[user]\n\tname = test\n\temail = test@example.com\n")
    env["GIT_CONFIG_GLOBAL"] = str(config)


def kept_branches(repo, env):
    """The branches that the leftover command named, with the date of today.

    The branches live in the work clone of the repository.
    """
    names = "--format=%(refname:lstrip=2)"
    found = git(
        "for-each-ref", names, f"refs/heads/kept/{REF}-*", cwd=work_clone(repo), env=env
    )
    return found.splitlines()
# The line that set prints for the worktree of an earlier run, with the
# path of that worktree.
NOT_CREATED = "kept worktree {}, which this run did not create"


def noted(tmp, repo, env, wt):
    """The first run notes its task, which removes the clean worktree."""
    ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)


def dirty(tmp, repo, env, wt):
    """The first run notes its task, and the worktree keeps a new file."""
    Path(wt, "work.txt").write_text("work\n")
    noted(tmp, repo, env, wt)


def lost(tmp, repo, env, wt):
    """The first run stops with its task running, and its directory is lost."""
    shutil.rmtree(Path(tmp, "run"))


def dirty_lost(tmp, repo, env, wt):
    """The first run stops before its task commits, and its directory is lost."""
    Path(wt, "work.txt").write_text("work\n")
    lost(tmp, repo, env, wt)


def renamed(tmp, repo, env, wt):
    """The first run is lost, and its task branch then takes another name."""
    lost(tmp, repo, env, wt)
    git("branch", "-m", BRANCH, KEPT, cwd=work_clone(repo), env=env)


class LeftoverTest(unittest.TestCase):
    """A run resumes only the branches and the worktrees that it created.

    The set command also removes only those branches and those worktrees.
    """

    def ahead(self, repo, env, name):
        """The count of the commits of a branch that main lacks."""
        return int(git("rev-list", "--count", f"main..{name}", cwd=work_clone(repo), env=env))

    def second_run(self, tmp, commits=1, end=noted, rows=({"ref": REF},)):
        """Start a second run after a first run left work for its task.

        The first run starts the task, and the task branch gets the given
        number of commits. The end argument ends the first run. The
        second run holds one task per row. Return the repository, the
        environment, the directory of the second run, and the path of the
        task worktree.
        """
        repo, env, launch = running_task(tmp, commits)
        with_identity(tmp, env)
        wt = launch["task"]["wt"]
        end(tmp, repo, env, wt)
        second = Path(tmp, "second")
        ultraclose("init", "--run", str(second), cwd=repo, env=env)
        triage(tmp, repo, env, *rows)
        return repo, env, second, wt

    def test_refuses_work_of_earlier_run(self):
        # name: (the commits of the task branch, what ends the first run,
        # the line that names the leftover work, what the leftover command
        # prints, the commits of the kept branch). WT stands for the path
        # of the task worktree, and NEW for the name that the command
        # gives the task branch. The commits of the kept branch are None
        # when the command keeps no branch.
        cases = {
            "the branch of a noted task": (
                1,
                noted,
                f"{REF}: the branch {BRANCH}, 1 commit ahead of main",
                [RENAMED.format(BRANCH, "NEW", "1 commit")],
                1,
            ),
            "a branch without a commit": (
                0,
                noted,
                f"{REF}: the branch {BRANCH}, 0 commits ahead of main",
                [EMPTY_BRANCH.format(BRANCH)],
                None,
            ),
            "the dirty worktree of a noted task": (
                1,
                dirty,
                f"{REF}: the branch {BRANCH}, 1 commit ahead of main,"
                f" and the worktree {WT}",
                [
                    COMMITTED.format(WT),
                    REMOVED.format(WT),
                    RENAMED.format(BRANCH, "NEW", "2 commits"),
                ],
                2,
            ),
            # The refusal counts 0 commits, and the commit of the
            # uncommitted changes puts the branch 1 commit ahead. So the
            # command renames the branch, which it counts after that
            # commit.
            "the dirty worktree of a lost task without a commit": (
                0,
                dirty_lost,
                f"{REF}: the branch {BRANCH}, 0 commits ahead of main,"
                f" and the worktree {WT}",
                [
                    COMMITTED.format(WT),
                    REMOVED.format(WT),
                    RENAMED.format(BRANCH, "NEW", "1 commit"),
                ],
                1,
            ),
            "the branch and the worktree of a lost run": (
                2,
                lost,
                f"{REF}: the branch {BRANCH}, 2 commits ahead of main,"
                f" and the worktree {WT}",
                [REMOVED.format(WT), RENAMED.format(BRANCH, "NEW", "2 commits")],
                2,
            ),
            # The worktree has the branch KEPT checked out, which the
            # command leaves alone.
            "the worktree of a branch with another name": (
                2,
                renamed,
                f"{REF}: the worktree {WT}",
                [REMOVED.format(WT)],
                None,
            ),
        }
        for name, (commits, end, line, printed, kept) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, second, wt = self.second_run(tmp, commits, end)
                before = state_of(second)
                notes = len(aven_notes(env))
                # A refused command does not record the task as started,
                # so each later command refuses the task again. Each
                # refusal names the command that it refused.
                commands = (
                    (["next"], "next"),
                    (["args", REF], f"args {REF} again"),
                    (["next"], "next"),
                )
                for command, retry in commands:
                    message = refused(*command, cwd=repo, env=env)
                    self.assertIn(line.replace(WT, wt), message.splitlines())
                    self.assertIn(OWN_WORK, message)
                    self.assertIn(LEFTOVER, message)
                    self.assertIn(RETRY.format(retry), message)
                self.assertEqual(state_of(second), before)
                out = ultraclose("leftover", REF, cwd=repo, env=env)
                new = kept_branches(repo, env)
                self.assertEqual(len(new), 0 if kept is None else 1)
                name = new[0] if new else ""
                want = [text.replace(WT, wt).replace("NEW", name) for text in printed]
                self.assertEqual(out.splitlines(), [*want, MOVED])
                self.assertEqual(state_of(second), before)
                self.assertFalse(Path(wt).exists())
                # The command names each branch that it renames in a note
                # on the aven task, with the old name of the branch.
                added = aven_notes(env)[notes:]
                if kept is None:
                    self.assertEqual(added, [])
                else:
                    self.assertRegex(new[0], rf"^kept/{REF}-\d{{8}}$")
                    want = KEPT_NOTE.format(new[0], work_clone(repo), BRANCH)
                    self.assertEqual(added, [(REF, want)])
                    # The branch keeps each commit and each uncommitted
                    # change of the earlier run.
                    self.assertEqual(self.ahead(repo, env, new[0]), kept)
                if end is renamed:
                    self.assertEqual(self.ahead(repo, env, KEPT), commits)
                # The task starts on a new branch from the base branch.
                launch = json.loads(ultraclose("next", cwd=repo, env=env))[0]
                self.assertEqual(launch["task"]["ref"], REF)
                self.assertEqual(self.ahead(repo, env, BRANCH), 0)
                self.assertEqual(
                    git("branch", "--show-current", cwd=wt, env=env), BRANCH
                )

    def test_leftover_keeps_uncommitted_changes(self):
        # The worktree of the lost run holds a file that git does not
        # track. The branch that the command keeps holds the file.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _, _ = self.second_run(tmp, 1, dirty_lost)
            ultraclose("leftover", REF, cwd=repo, env=env)
            [kept] = kept_branches(repo, env)
            self.assertEqual(
                git("show", f"{kept}:work.txt", cwd=work_clone(repo), env=env), "work"
            )

    def test_leftover_keeps_work_when_aven_fails(self):
        # The command adds the note before it renames the branch. So a
        # failed aven command leaves the branch for a second run of the
        # command.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, second, _ = self.second_run(tmp)
            before = state_of(second)
            notes = len(aven_notes(env))
            failing = Path(env["AVEN_ANSWERS"], "note.fails")
            failing.touch()
            message = refused("leftover", REF, cwd=repo, env=env)
            self.assertIn(f"aven note {REF} --stdin failed", message)
            self.assertEqual(self.ahead(repo, env, BRANCH), 1)
            self.assertEqual(kept_branches(repo, env), [])
            self.assertEqual(state_of(second), before)
            failing.unlink()
            ultraclose("leftover", REF, cwd=repo, env=env)
            [kept] = kept_branches(repo, env)
            want = KEPT_NOTE.format(kept, work_clone(repo), BRANCH)
            self.assertEqual(aven_notes(env)[notes:], [(REF, want)])

    def test_leftover_names_free_branch(self):
        # A branch has the name that the command gives the task branch on
        # this day, so the command adds a counter.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _, _ = self.second_run(tmp)
            taken = f"kept/{REF}-{time.strftime('%Y%m%d')}"
            git("branch", taken, "main", cwd=work_clone(repo), env=env)
            out = ultraclose("leftover", REF, cwd=repo, env=env)
            if f"{taken}-2" not in kept_branches(repo, env):
                # The date changed between the two commands of the test.
                self.skipTest("the day ended during the test")
            self.assertIn(RENAMED.format(BRANCH, f"{taken}-2", "1 commit"), out)
            self.assertEqual(self.ahead(repo, env, taken), 0)
            self.assertEqual(self.ahead(repo, env, f"{taken}-2"), 1)

    def test_leftover_keeps_commits_of_detached_head(self):
        # The worktree of the lost run has no branch checked out, and its
        # HEAD holds a commit that no branch holds.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _, wt = self.second_run(tmp, 1, lost)
            git("switch", "-q", "--detach", cwd=wt, env=env)
            empty_commit(wt, env, "detached")
            tip = git("rev-parse", "HEAD", cwd=wt, env=env)
            notes = len(aven_notes(env))
            out = ultraclose("leftover", REF, cwd=repo, env=env).splitlines()
            kept = kept_branches(repo, env)
            self.assertEqual(len(kept), 2)
            # The first branch keeps the commits of the detached HEAD, and
            # the second branch keeps the task branch.
            self.assertEqual(git("rev-parse", kept[0], cwd=work_clone(repo), env=env), tip)
            self.assertEqual(self.ahead(repo, env, kept[1]), 1)
            self.assertIn(REMOVED.format(wt), out)
            self.assertIn(RENAMED.format(BRANCH, kept[1], "1 commit"), out)
            added = aven_notes(env)[notes:]
            self.assertEqual([ref for ref, _ in added], [REF, REF])
            self.assertIn(
                f"The branch {kept[0]} of the clone {work_clone(repo)} holds an earlier"
                " attempt",
                added[0][1],
            )
            self.assertIn("the detached HEAD of the worktree", added[0][1])

    def test_leftover_takes_only_work_of_earlier_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            # The run created the branch and the worktree of its task.
            repo, env, launch = running_task(tmp, 2)
            before = state_of(Path(tmp, "run"))
            message = refused("leftover", REF, cwd=repo, env=env)
            self.assertIn(f"{REF} has no branch and no worktree of an earlier", message)
            self.assertIn("the command changed nothing", message)
            self.assertIn(
                f"unknown task {OTHER}", refused("leftover", OTHER, cwd=repo, env=env)
            )
            self.assertEqual(state_of(Path(tmp, "run")), before)
            self.assertEqual(self.ahead(repo, env, BRANCH), 2)
            self.assertTrue(Path(launch["task"]["wt"]).is_dir())
            # Only the branch of a pull request takes the --pr flag.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, second, _ = self.second_run(tmp)
            before = state_of(second)
            message = refused("leftover", REF, "--pr", "closed", cwd=repo, env=env)
            self.assertIn("has no branch that a landing proposed", message)
            self.assertEqual(state_of(second), before)
            self.assertEqual(self.ahead(repo, env, BRANCH), 1)

    def test_leftover_leaves_directory_that_is_no_worktree(self):
        # A directory has the path of the task worktree. In that
        # directory, git acts on the repository that holds the directory,
        # if any.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _, wt = self.second_run(tmp)
            Path(wt).mkdir(parents=True)
            Path(wt, "file.txt").write_text("f\n")
            message = refused("leftover", REF, cwd=repo, env=env)
            self.assertIn(f"{wt} is not a git worktree", message)
            self.assertTrue(Path(wt, "file.txt").is_file())
            self.assertEqual(self.ahead(repo, env, BRANCH), 1)
            self.assertEqual(
                git("log", "--format=%s", "main", cwd=repo, env=env), "init"
            )

    def test_next_reports_work_for_waiting_task(self):
        # The task with the leftover work waits for the other task. The
        # first next reports the work, and it starts no task.
        with tempfile.TemporaryDirectory() as tmp:
            rows = ({"ref": OTHER}, {"ref": REF, "after": [OTHER]})
            repo, env, second, _ = self.second_run(tmp, rows=rows)
            before = state_of(second)
            message = refused("next", cwd=repo, env=env)
            self.assertEqual(
                [line for line in message.splitlines() if line.startswith("APP-")],
                [f"{REF}: the branch {BRANCH}, 1 commit ahead of main"],
            )
            self.assertEqual(state_of(second), before)
            self.assertEqual(
                git("branch", "--list", f"task/{OTHER}", cwd=work_clone(repo), env=env),
                "",
            )
            # Only a pending task starts, so next ignores the leftover
            # work of a task in another state.
            ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)
            started = json.loads(ultraclose("next", cwd=repo, env=env))
            self.assertEqual([t["task"]["ref"] for t in started], [OTHER])
            self.assertEqual(self.ahead(repo, env, BRANCH), 1)

    def test_args_checks_only_its_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            rows = ({"ref": OTHER}, {"ref": REF})
            repo, env, _, _ = self.second_run(tmp, rows=rows)
            launch = json.loads(ultraclose("args", OTHER, cwd=repo, env=env))
            self.assertEqual(launch["task"]["ref"], OTHER)
            self.assertIn(OWN_WORK, refused("args", REF, cwd=repo, env=env))

    def test_run_resumes_its_own_work(self):
        # name: the commands that launch the task of the run again
        cases = {
            "next after a noted task returns to pending": [
                set_args(REF, "noted"),
                ["set", REF, "pending"],
                ["next"],
            ],
            "args of a noted task": [set_args(REF, "noted"), ["args", REF]],
            "args of a running task": [["args", REF]],
        }
        for name, commands in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp, 2)
                for command in commands:
                    ultraclose(*command, cwd=repo, env=env)
                # The task keeps the commits of its branch.
                self.assertEqual(self.ahead(repo, env, BRANCH), 2)
                wt = launch["task"]["wt"]
                self.assertEqual(
                    git("branch", "--show-current", cwd=wt, env=env), BRANCH
                )
                state = state_of(Path(tmp, "run"))["tasks"][REF]["state"]
                self.assertEqual(state, "inflight")

    def test_next_starts_task_again_after_failed_start(self):
        # The first next creates the worktree, and then aven fails. The
        # command ends before it saves the state, so the state does not
        # show that the run created the worktree.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            run = Path(tmp, "run")
            ultraclose("init", "--run", str(run), cwd=repo, env=env)
            triage(tmp, repo, env, {"ref": REF})
            failing = Path(env["AVEN_ANSWERS"], "edit.fails")
            failing.touch()
            self.assertIn("aven edit", refused("next", cwd=repo, env=env))
            self.assertEqual(state_of(run)["tasks"][REF]["state"], "pending")
            self.assertEqual(self.ahead(repo, env, BRANCH), 0)
            failing.unlink()
            launch = json.loads(ultraclose("next", cwd=repo, env=env))[0]
            self.assertEqual(launch["task"]["ref"], REF)
            self.assertTrue(Path(launch["task"]["wt"]).is_dir())

    def test_next_resumes_branch_of_failed_worktree_add(self):
        # git worktree add creates the task branch, and then it fails to
        # create the worktree. The run created that branch, so the next
        # call starts the task on it.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            run = Path(tmp, "run")
            ultraclose("init", "--run", str(run), cwd=repo, env=env)
            triage(tmp, repo, env, {"ref": REF})
            # A work directory that nobody can write makes git fail to
            # create the worktree there. The work clone exists before.
            cloned(repo, env)
            with unwritable_dir(work_of(repo)):
                self.assertIn("git worktree add", refused("next", cwd=repo, env=env))
            self.assertEqual(self.ahead(repo, env, BRANCH), 0)
            launch = json.loads(ultraclose("next", cwd=repo, env=env))[0]
            self.assertEqual(launch["task"]["ref"], REF)
            self.assertEqual(
                git("branch", "--show-current", cwd=launch["task"]["wt"], env=env),
                BRANCH,
            )

    def test_set_keeps_work_of_earlier_run(self):
        # The second run does not start the task. A lost run leaves a
        # clean worktree, and a run that notes the task leaves only the
        # branch.
        # name: (what ends the first run, the state that the second run
        # sets, whether the first run leaves the worktree)
        cases = {
            "noted, and the worktree of a lost run": (lost, "noted", True),
            "closed, and the worktree of a lost run": (lost, "closed", True),
            "closed, and the branch of a noted task": (noted, "closed", False),
        }
        for name, (end, task_state, has_worktree) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, second, wt = self.second_run(tmp, 2, end)
                printed = ultraclose(*set_args(REF, task_state), cwd=repo, env=env)
                self.assertEqual(Path(wt).is_dir(), has_worktree)
                self.assertEqual(self.ahead(repo, env, BRANCH), 2)
                kept = []
                if has_worktree:
                    self.assertEqual(
                        git("branch", "--show-current", cwd=wt, env=env), BRANCH
                    )
                    kept = [NOT_CREATED.format(wt)]
                self.assertEqual(printed.splitlines(), [*kept, f"{REF} {task_state}"])
                self.assertEqual(state_of(second)["tasks"][REF]["state"], task_state)
                # The command does not record the work as the work of the
                # run, so the run still refuses to resume it.
                ultraclose(*set_args(REF, "pending"), cwd=repo, env=env)
                self.assertIn(OWN_WORK, refused("next", cwd=repo, env=env))

    def test_set_removes_work_of_its_run(self):
        # name: (the commands that end the task of the run, the state that
        # the last command sets, whether the branch remains)
        cases = {
            "a noted task": ([set_args(REF, "noted")], "noted", True),
            "a closed task": ([set_args(REF, "closed")], "closed", False),
            # The worktree of the task does not exist, so the command
            # keeps the branch.
            "a noted task that the run closes": (
                [set_args(REF, "noted"), set_args(REF, "closed")],
                "closed",
                True,
            ),
            "a noted task that the run starts again and closes": (
                [set_args(REF, "noted"), ["args", REF], set_args(REF, "closed")],
                "closed",
                False,
            ),
        }
        for name, (commands, task_state, keeps_branch) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp, 2)
                for command in commands:
                    printed = ultraclose(*command, cwd=repo, env=env)
                self.assertEqual(printed.splitlines(), [f"{REF} {task_state}"])
                self.assertFalse(Path(launch["task"]["wt"]).exists())
                branches = git("branch", "--list", BRANCH, cwd=work_clone(repo), env=env)
                self.assertEqual(bool(branches), keeps_branch)

    def test_set_keeps_dirty_worktree_of_its_run(self):
        for task_state in ("noted", "closed"):
            with self.subTest(task_state), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp, 2)
                wt = launch["task"]["wt"]
                Path(wt, "dirty.txt").write_text("dirty\n")
                printed = ultraclose(*set_args(REF, task_state), cwd=repo, env=env)
                self.assertEqual(
                    printed.splitlines(),
                    [f"kept dirty worktree {wt}", f"{REF} {task_state}"],
                )
                self.assertTrue(Path(wt, "dirty.txt").is_file())
                self.assertEqual(self.ahead(repo, env, BRANCH), 2)

    def test_init_leaves_directory_that_holds_tasks(self):
        # The first run loses its state file, and its directory keeps its
        # tasks directory.
        # name: whether the first run started its task
        cases = {"the directory of a started task": True, "no task directory": False}
        for name, started in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = launchable_repo(tmp)
                first = Path(tmp, "first").resolve()
                ultraclose("init", "--run", str(first), cwd=repo, env=env)
                triage(tmp, repo, env, {"ref": REF})
                if started:
                    ultraclose("next", cwd=repo, env=env)
                (first / "state.json").unlink()
                out = ultraclose("init", "--run", str(first), cwd=repo, env=env)
                # The new run takes the next free directory, so it does
                # not treat the work of the first run as its own.
                second = first.with_name("first-2")
                self.assertIn(f"run={second} ", out)
                self.assertFalse((first / "state.json").exists())
                self.assertEqual(state_of(second)["tasks"], {})
                triage(tmp, repo, env, {"ref": REF})
                if started:
                    self.assertIn(OWN_WORK, refused("next", cwd=repo, env=env))
                else:
                    launched = json.loads(ultraclose("next", cwd=repo, env=env))
                    self.assertEqual([t["task"]["ref"] for t in launched], [REF])

    def test_run_after_lost_state_file(self):
        # The first run loses its state file while its task runs, and its
        # directory keeps the directory of the task.
        # name: (the directory of the second run, the flags of its init,
        # whether the second run resumes the work of the first run)
        cases = {
            "a new directory": ("second", [], False),
            "the directory of the first run with --force": ("first", ["--force"], True),
        }
        for name, (directory, flags, resumes) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, launch = running_task(tmp, 2)
                runs = {"first": Path(tmp, "run"), "second": Path(tmp, "second")}
                (runs["first"] / "state.json").unlink()
                run = runs[directory].resolve()
                ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
                self.assertEqual(state_of(run)["tasks"], {})
                triage(tmp, repo, env, {"ref": REF})
                if resumes:
                    # The run treats the directory of the task as its own,
                    # so it resumes the branch and the worktree.
                    started = json.loads(ultraclose("next", cwd=repo, env=env))
                    self.assertEqual([t["task"]["ref"] for t in started], [REF])
                    self.assertEqual(started[0]["task"]["wt"], launch["task"]["wt"])
                else:
                    self.assertIn(OWN_WORK, refused("next", cwd=repo, env=env))
                self.assertEqual(self.ahead(repo, env, BRANCH), 2)


# How long HANG and MANAGER hang, in seconds. Each of them waits for a
# process that sleeps that long.
HANG_SECONDS = 30
# How long ends() waits for a process to end, in seconds.
END_SECONDS = 10
# How long the second process of STUBBORN and the process of
# OUTLASTS_SIGINT sleep, in seconds. Each of them outlasts the SIGINT of
# a stop. A test lands a step that runs one of them, and ends() then
# waits for the process to end. The sleep lasts longer than the stop and
# that wait together for each step timeout of LandCase.TIMEOUTS. So a
# process that ends() finds ended did not end with its sleep.
OUTLAST_SECONDS = 60


# A program that stands in for lefthook. It runs a process in a process
# group of its own, and it ends that process only after SIGINT. The
# process file of the environment records the ID of the process.
MANAGER = f"""\
import os
import signal
import subprocess
import sys

child = subprocess.Popen(["sleep", "{HANG_SECONDS}"], start_new_session=True)


def stop(signum, frame):
    child.kill()
    sys.exit(1)


signal.signal(signal.SIGINT, stop)
with open(os.environ["PROCESS"], "w") as f:
    f.write(f"{{child.pid}}\\n")
child.wait()
"""


# A shell script that hangs, and whose processes ignore SIGINT. After
# SIGTERM, its first process creates the stopped file of the environment
# and ends. That process waits for a second process, which ignores
# SIGTERM as well. The process file of the environment records the ID of
# the second process.
STUBBORN = f"""\
trap "" INT
trap 'touch "$STOPPED"; exit 1' TERM
(trap "" TERM; exec sleep {OUTLAST_SECONDS}) &
echo $! >"$PROCESS"
wait
"""


# A program that hangs. It keeps running after SIGINT, and it records
# each SIGINT that it gets in the interrupted file of the environment.
# The process file of the environment records the ID of its process.
OUTLASTS_SIGINT = f"""\
import os
import signal
import time


def interrupted(signum, frame):
    with open(os.environ["INTERRUPTED"], "a") as f:
        f.write("SIGINT\\n")


signal.signal(signal.SIGINT, interrupted)
with open(os.environ["PROCESS"], "w") as f:
    f.write(f"{{os.getpid()}}\\n")
time.sleep({OUTLAST_SECONDS})
"""


def ends(process):
    """Whether a process ends within END_SECONDS seconds.

    A process that ended keeps its ID until its parent reads its exit
    status, so the function waits for the ID to leave.
    """
    deadline = time.monotonic() + END_SECONDS
    while time.monotonic() < deadline:
        try:
            os.kill(process, 0)
        except ProcessLookupError:
            return True
        time.sleep(0.05)
    return False


# What the ACTION line of a landing holds when aven did not set the aven
# task of the landing to done.
STILL_OPEN = (
    "The aven task is still open, because its aven command failed. Run aven"
    f" edit {REF} --status done. "
)


def kept_worktree(wt, clone):
    """What the ACTION line of a landing holds when git did not remove the worktree.

    The arguments are the worktree of the task and the work clone that
    holds it. Each command of the text quotes the worktree for a shell.
    """
    path = shlex.quote(str(wt))
    return (
        f"git did not remove the worktree {wt}. Repair the cause that the error"
        f" of git names, and run git worktree remove --force {path} again in the"
        f" clone {clone}. When git then answers that {wt} is not a"
        f" working tree, delete the directory with rm -rf {path}. "
    )


def kept_directory(wt):
    """What the ACTION line of a landing holds for a kept worktree directory.

    git deleted its record of the worktree of the task, but the directory
    remains. The command of the text quotes the worktree for a shell.
    """
    return (
        f"git deleted its record of the worktree {wt}, but the directory stays."
        " Repair the cause that the error of git names, and delete the directory"
        f" with rm -rf {shlex.quote(str(wt))}. "
    )


# What the ACTION line of a landing holds when git did not delete the
# branch of the task. The format arguments are the first step of the
# repair and the work clone.
KEPT_BRANCH = (
    f"git did not delete the branch task/{REF}. {{0}}, and then run git branch"
    f" -q -D task/{REF} in the clone {{1}}. "
)
# The first steps of KEPT_BRANCH, after a failed removal of the worktree
# of the task and after a removal that passed.
FIRST_REMOVE = "Remove the worktree first, because it keeps the branch"
FIRST_REPAIR = "Repair the cause that the error of git names"
# The action of a landing with the result OK and without --next.
RUN_NEXT = (
    "Run ultraclose.py next, which starts each task that this landing lets start."
)


class LandCase(unittest.TestCase):
    """The base of each test that lands a task."""

    SUBJECT = "feat: add a file"
    # The file that the task of start_task changes.
    FILE = "a.txt"
    # A second task, which is pending when the landing starts.
    OTHER = "APP-0002"
    # The engine file stands in for a service that the check and the
    # commit hook require. The environment of the test names the file.
    HEALTH = 'test -e "$ENGINE" || { echo no engine; exit 1; }'
    # A step that stops the service, prints the cause, and fails.
    CAUSE = "the step killed the engine"
    STOP = f'rm "$ENGINE"; echo "{CAUSE}"; exit 1'
    # A step that passes and records that it ran.
    RECORD = 'touch "$RAN"'
    # A step that passes, and whose first run stops the service.
    STOP_ONCE = 'test -e "$RAN" || { touch "$RAN"; rm "$ENGINE"; }'
    # What a step that hangs prints before it hangs.
    WAITS = "the step waits for the engine"
    # A step that hangs. It prints a line and waits for a process that
    # it starts. The process file of the environment records the ID of
    # that process.
    HANG = f'echo "{WAITS}"; sh -c \'echo $$ >"$PROCESS"; exec sleep {HANG_SECONDS}\''
    # A step whose first run hangs, and whose later runs pass.
    HANG_ONCE = f'test -e "$RAN" || {{ touch "$RAN"; {HANG}; }}'
    # The step timeouts that hung_landing tries in turn, in seconds. Each is
    # less than a minute, so the output of a landing gives it in seconds,
    # such as 8s. Each step timeout plus GRACE is less than HANG_SECONDS.
    # So the step still hangs when the landing stops it. The bound of the
    # step timeout plus GRACE then tells a step that SIGINT ended from a
    # step whose sleep ran out.
    TIMEOUTS = (2, 8, 20)
    # A step that records that it ran, and that passes after the test
    # removes the record. Its landing holds the landing lock until then.
    HOLD = 'touch "$RAN"; while test -e "$RAN"; do sleep 0.05; done'
    # The Claude Code session of the second command of land_twice.
    QUEUED = "queued"
    # What a landing tells its caller to do about a git command that failed
    # after the landing committed or named the branch of its task.
    AGAIN = "Repair the cause of the error, and run the git command again."

    def start_task(self, tmp, *flags, hook="exit 0", checkout=None, base=None):
        """Start a run with one task that is ready to land.

        The flags go to init. The task branch holds one commit. The
        pre-commit hook of the repository runs the hook argument, and
        only the landing commits with hooks on. Return the repository
        and the environment.

        The base argument maps the name of each file that the first
        commit of main holds to its content. That commit holds no file
        when the argument is None.

        The main checkout has main checked out. The checkout argument
        names another branch, which the main checkout creates and checks
        out before the run starts. That branch holds one commit that main
        lacks.
        """
        # The output names each path by its real path, which is the path
        # that git prints. A temporary directory can sit behind a symbolic
        # link, so the tests compare the output with real paths.
        repo, run = Path(tmp, "repo").resolve(), Path(tmp, "run").resolve()
        # The landing commits with the git config of its caller, and the
        # global config of clean_env() holds no identity. This file
        # becomes the global config of the environment.
        config = Path(tmp, "gitconfig")
        config.write_text("[user]\n\tname = test\n\temail = test@example.com\n")
        env = clean_env()
        stub_aven(tmp, env)
        env["GIT_CONFIG_GLOBAL"] = str(config)
        env["ENGINE"] = str(Path(tmp, "engine"))
        env["RAN"] = str(Path(tmp, "ran"))
        env["PROCESS"] = str(Path(tmp, "process"))
        git("init", "-q", "-b", "main", str(repo), cwd=tmp, env=env)
        for name, content in (base or {}).items():
            Path(repo, name).write_text(content)
            git("add", name, cwd=repo, env=env)
        git("commit", "-q", "--allow-empty", "-m", "init", cwd=repo, env=env)
        if checkout:
            git("switch", "-q", "-c", checkout, cwd=repo, env=env)
            git("commit", "-q", "--allow-empty", "-m", "branch", cwd=repo, env=env)
        ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
        triage(tmp, repo, env, {"ref": REF})
        task = json.loads(ultraclose("next", cwd=repo, env=env))[0]["task"]
        Path(task["wt"], self.FILE).write_text("a\n")
        git("add", "-A", cwd=task["wt"], env=env)
        git("commit", "-q", "--no-verify", "-m", "wip", cwd=task["wt"], env=env)
        Path(task["dir"], "msg.txt").write_text(self.SUBJECT + "\n")
        hooks = Path(repo, ".git", "hooks")
        hooks.mkdir(exist_ok=True)
        (hooks / "pre-commit").write_text(f"#!/bin/sh\n{hook}\n")
        (hooks / "pre-commit").chmod(0o755)
        return repo, env

    def land(self, repo, env, *flags, stderr=subprocess.PIPE, timeout=None):
        """Land the task. Return the exit status and the printed lines.

        The flags go to the land command. The lines come from the standard
        output. Pass subprocess.STDOUT as stderr to add the lines of the
        standard error in the order that the command writes both. A
        timeout in seconds fails the test when the landing keeps running,
        such as a landing that does not stop a step that hangs.
        """
        p = subprocess.run(
            [sys.executable, str(SCRIPT), "land", REF, *flags],
            cwd=repo,
            env=env,
            check=False,
            stdout=subprocess.PIPE,
            stderr=stderr,
            text=True,
            timeout=timeout,
        )
        # A RESULT line of a proposal names the work clone as path. Each
        # test that reads that line expects the work clone of the
        # repository, so the line drops exactly that path.
        named = f" path={work_clone(repo)}"
        lines = [
            line.replace(named, "", 1) if line.startswith(f"RESULT {REF} PR") else line
            for line in p.stdout.splitlines()
        ]
        return p.returncode, lines

    @contextmanager
    def hung_landing(self, top, start):
        """Run a land command whose step hangs until the landing stops the step.

        The start argument is a function that starts a run with one task
        that is ready to land, as start_task does. It takes a directory
        and the step timeout of the run in seconds, and it returns the
        repository and the environment. Yield that directory, the
        repository, the environment, the step timeout, and the land
        command, which still runs. On exit, the method kills a land
        command that still runs.

        A landing stops its step one step timeout after the step starts.
        On a loaded host, the step might still be starting at that time.
        The SIGINT of the stop then ends the step before the step records
        its process, or the step keeps running until the SIGTERM that
        follows. A SIGINT that comes while bash 5.3 starts a command
        might leave the shell or the command running. Neither landing
        shows how a landing stops a step that hangs.

        So the method tries each step timeout of TIMEOUTS in turn, with a
        new task in a directory of its own inside top. It yields the
        first land command whose step recorded its process in the first
        half of the step timeout, counted from the start of the command.
        The landing stops a step no sooner than one step timeout after
        that start. So the step had the other half of the step timeout to
        start the wait that follows the record. The method waits for the
        end of each land command that it does not yield. It fails the
        test when no step timeout of TIMEOUTS gives a land command to
        yield.

        The caller of the test might ignore SIGINT, as a shell without job
        control does for a command that ends in an ampersand. A step that
        inherits the ignored SIGINT keeps running until the SIGTERM of the
        stop. So the method starts each land command with the default
        action of SIGINT.
        """
        for limit in self.TIMEOUTS:
            tmp = Path(top, f"timeout-{limit}")
            tmp.mkdir()
            repo, env = start(tmp, limit)
            record = Path(env["PROCESS"])
            half = time.monotonic() + limit / 2
            p = subprocess.Popen(
                [sys.executable, str(SCRIPT), "land", REF],
                cwd=repo,
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                preexec_fn=lambda: signal.signal(signal.SIGINT, signal.SIG_DFL),
            )
            try:
                while (
                    not record.exists() and p.poll() is None and time.monotonic() < half
                ):
                    time.sleep(0.05)
                # The method reads the clock after it finds the record,
                # so the step recorded its process before that time.
                if record.exists() and time.monotonic() < half:
                    yield tmp, repo, env, limit, p
                    return
                output = p.communicate(timeout=limit + 60)[0]
            finally:
                p.kill()
                p.wait()
            landing = p.returncode, output.splitlines()
        self.fail(
            f"the step did not hang in the first {limit / 2:g} seconds of a"
            f" landing, and the last landing was {landing}"
        )

    def land_hung(self, top, *flags, hook="exit 0", start=None):
        """Land a task whose step hangs until the landing stops the step.

        The method waits for the end of the land command that
        hung_landing yields. Return the directory that the start
        function filled, the repository, the environment, the step
        timeout in seconds, and the landing.

        Without the start argument, start_task starts each task with the
        flags, the hook, and the step timeout. A test that changes the
        environment or the config of the run before the landing passes
        the start function of hung_landing, and it passes no flag and no
        hook.
        """
        if start is None:

            def start(tmp, limit):
                return self.start_task(
                    tmp, *flags, "--step-timeout", str(limit), hook=hook
                )

        with self.hung_landing(top, start) as (tmp, repo, env, limit, p):
            output = p.communicate(timeout=limit + 60)[0]
        return tmp, repo, env, limit, (p.returncode, output.splitlines())

    def land_twice(self, tmp, repo, env):
        """Land the task with two commands that run at the same time.

        The run has the check HOLD. The first command holds the landing
        lock while its check runs, and the second command starts in that
        time. The check passes after the second command sets the task to
        approved. So the second command takes the lock after the first
        landing ends. The second command has the --next flag.

        Return the exit status, the standard output, and the standard
        error of each command.
        """
        run, ran = Path(tmp, "run"), Path(env["RAN"])
        land = [sys.executable, str(SCRIPT), "land", REF]
        pipes = {"stdout": subprocess.PIPE, "stderr": subprocess.PIPE, "text": True}
        landings, results = [], []

        def wait_for(done, problem):
            deadline = time.monotonic() + 60
            while not done():
                self.assertLess(time.monotonic(), deadline, problem)
                time.sleep(0.05)

        try:
            landings.append(subprocess.Popen(land, cwd=repo, env=env, **pipes))
            wait_for(ran.exists, "the check of the first command did not start")
            queued = in_session(env, self.QUEUED)
            landings.append(
                subprocess.Popen([*land, "--next"], cwd=repo, env=queued, **pipes)
            )
            # A landing saves the state of the run when it sets its task
            # to approved, and the state then records its session.
            wait_for(
                lambda: state_of(run)["session"] == self.QUEUED,
                "the second command did not set the task to approved",
            )
            ran.unlink()
            for p in landings:
                output, error = p.communicate(timeout=60)
                results.append((p.returncode, output, error))
        finally:
            # A check that still runs ends without its record.
            ran.unlink(missing_ok=True)
            for p in landings:
                p.kill()
                p.wait()
        return results

    def hung_process(self, env):
        """The ID of the process that a step that hangs waits for.

        Wait until the step records the process.
        """
        record = Path(env["PROCESS"])
        deadline = time.monotonic() + 60
        while not (record.exists() and record.read_text().endswith("\n")):
            self.assertLess(time.monotonic(), deadline, "the step did not start")
            time.sleep(0.05)
        return int(record.read_text())

    def assert_ended(self, process):
        """The process that a step waited for ended with the step.

        The test kills a process that still runs, so that the process
        does not outlive the test.
        """
        if not ends(process):
            os.kill(process, signal.SIGKILL)
            self.fail(f"the process {process} of the step still runs")

    def add_other(self, tmp, repo, env, **row):
        """Add the second task to the run, with the fields of the row.

        The task of start_task takes the file that it changes, so the
        second task can wait for that file.
        """
        triage(
            tmp,
            repo,
            env,
            {"ref": REF, "files": [self.FILE]},
            {"ref": self.OTHER, **row},
        )

    def task_states(self, tmp):
        """The state of each task of the run, by ref."""
        tasks = state_of(Path(tmp, "run"))["tasks"]
        return {ref: t["state"] for ref, t in tasks.items()}

    def next_refs(self, repo, env):
        """Run the next command, and return the refs of the tasks that start."""
        started = json.loads(ultraclose("next", cwd=repo, env=env))
        return [t["task"]["ref"] for t in started]

    def action(self, lines):
        """The action that a landing prints in the line before its RESULT line."""
        at = max(n for n, line in enumerate(lines) if line.startswith("RESULT "))
        self.assertTrue(lines[at - 1].startswith("ACTION "), lines)
        return lines[at - 1].removeprefix("ACTION ")

    def detail(self, lines):
        """The lines that a failed landing prints before its TIMES line and
        its ACTION line."""
        return [line for line in lines[:-2] if not line.startswith("TIMES ")]

    def assert_failed(self, repo, env, landing, result):
        """The landing printed the result last and left the base branch alone.

        The ACTION line comes right before the RESULT line.
        """
        status, lines = landing
        self.assertEqual(status, 2, lines)
        self.assertEqual(lines[-1], f"RESULT {REF} {result}")
        self.assertTrue(lines[-2].startswith("ACTION "), lines)
        self.assertEqual(git("log", "--format=%s", cwd=repo, env=env), "init")
        self.assertEqual(git("status", "--porcelain", cwd=repo, env=env), "")

    def assert_landed(self, repo, env, landing):
        status, lines = landing
        self.assertEqual(status, 0, lines)
        self.assertTrue(lines[-1].startswith(f"RESULT {REF} OK "), lines)
        self.assertTrue(lines[-2].startswith("ACTION "), lines)
        self.assertEqual(
            git("log", "-1", "--format=%s", cwd=repo, env=env), self.SUBJECT
        )
        # The landing fetched the task branch into the main checkout for
        # the squash, and it deleted that ref after the commit.
        self.assertEqual(
            git("for-each-ref", "refs/ultraclose", cwd=repo, env=env), ""
        )

    def after_result(self, lines):
        """The lines that follow the RESULT line of a landing with the result OK.

        The landing prints its TIMES line and its ACTION line right before
        the RESULT line, so the RESULT line is the third line.
        """
        self.assertRegex(lines[0], r"^TIMES ", lines)
        self.assertRegex(lines[1], r"^ACTION ", lines)
        self.assertTrue(lines[2].startswith(f"RESULT {REF} OK "), lines)
        return lines[3:]

    def failed_commands(self, lines):
        """Split the reports of failed commands from the output of a landing.

        A landing prints the reports first. Each report starts with the
        line "COMMAND failed:", and the error of the command follows. The
        last line of the report says what the command left, and it starts
        with what the landing did with the task.

        Return the command, the error, and the last line of each report.
        Also return the lines that follow the reports.
        """
        did = ("The task landed", "The landing proposed the task")
        reports, rest = [], list(lines)
        while rest and rest[0].endswith(" failed:"):
            ends = [i for i, line in enumerate(rest) if line.startswith(did)]
            self.assertTrue(ends, lines)
            command, error = rest[0].removesuffix(" failed:"), rest[1 : ends[0]]
            reports.append((command, "\n".join(error), rest[ends[0]]))
            rest = rest[ends[0] + 1 :]
        return reports, rest

    @contextmanager
    def removed_in_part(self, repo):
        """Keep git from a full removal of the worktree of the task.

        The worktree gets a read-only directory that git ignores, with one
        file in it. git worktree remove --force then deletes its record of
        the worktree, and it fails on the file. Yield the real path of the
        worktree, because git prints real paths. On exit, the directory is
        writable again, so that TemporaryDirectory can delete it.
        """
        if os.geteuid() == 0:
            self.skipTest("root deletes a file in a directory that it cannot write")
        wt = task_worktree(repo).resolve()
        # The worktree reads the exclude file of the work clone.
        info = work_clone(repo) / "info"
        info.mkdir(exist_ok=True)
        with open(info / "exclude", "a") as f:
            f.write("ro/\n")
        (wt / "ro").mkdir()
        (wt / "ro" / "f").write_text("x\n")
        (wt / "ro").chmod(0o555)
        try:
            yield wt
        finally:
            if (wt / "ro").exists():
                (wt / "ro").chmod(0o755)

    def assert_removed_in_part(self, repo, env, wt):
        """Assert that only the directory of the worktree remains.

        git lists no worktree at the path, and a second run of the git
        command that removes the worktree fails. After the directory is
        writable again, the caller can delete it.
        """
        self.assertTrue(wt.exists())
        listed = git("worktree", "list", "--porcelain", cwd=work_clone(repo), env=env)
        self.assertNotIn(f"worktree {wt}", listed.splitlines())
        again = subprocess.run(
            ["git", "worktree", "remove", "--force", str(wt)],
            cwd=work_clone(repo),
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertNotEqual(again.returncode, 0)
        self.assertIn("is not a working tree", again.stderr)


class LandTest(LandCase):
    """What a landing prints, and how it tells a down service from a fault.

    A failed landing prints its result last. A landing with --next and the
    result OK then starts the next tasks. A landing that finds a change in
    the main checkout after its commit lands its task and then fails. A
    landing whose commit is on the base branch also lands its task when a
    later command fails. That command is the git command that removes the
    worktree, the git command that deletes the branch, or the aven command
    that sets the aven task to done. A landing that fails on uncommitted
    changes lists them as git status --porcelain prints them. A landing
    also records how long its check and its commit took. It stops a check
    or a commit that runs longer than the step timeout.
    """

    def test_result_line_comes_last(self):
        # name: (the init flags, the hook, the result, a line of the failing output)
        cases = {
            "a failed check": (
                ["--check", "echo 'test: FAIL'; exit 1"],
                "exit 0",
                "CHECKFAIL",
                "test: FAIL",
            ),
            "a failed commit hook": (
                [],
                "echo 'lint: FAIL'; exit 1",
                "COMMITFAIL",
                "lint: FAIL",
            ),
        }
        for name, (flags, hook, result, output) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, *flags, hook=hook)
                landing = self.land(repo, env)
                self.assert_failed(repo, env, landing, result)
                self.assertIn(output, self.detail(landing[1]))

    def test_landing_starts_no_task_during_a_usage_limit(self):
        # The list and the action write to one file, as the output of a
        # background Bash call does. The action keeps the caller from
        # reading the empty list as a queue without a task that can start.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--limit", "2")
            stopped = "APP-0003"
            triage(tmp, repo, env, {"ref": stopped})
            self.assertEqual(self.next_refs(repo, env), [stopped])
            self.add_other(tmp, repo, env)
            file = output_file(
                tmp, LIMIT, ref=stopped, relaunch=f"ultraclose.py args {stopped}"
            )
            ultraclose("stopped", stopped, file, cwd=repo, env=env)
            status, lines = self.land(repo, env, "--next", stderr=subprocess.STDOUT)
            self.assertEqual(status, 0, lines)
            listed, action = self.after_result(lines)
            self.assertEqual(listed, "[]")
            self.assertTrue(action.startswith(f"ACTION {StoppedLaunchTest.WAIT}"), action)
            self.assertEqual(
                self.task_states(tmp),
                {REF: "landed", stopped: "inflight", self.OTHER: "pending"},
            )

    def test_next_starts_tasks_after_landing(self):
        # The second task cannot start while the first task runs.
        # name: (the init flags, the fields of the second task, or None
        # for a run without a second task)
        cases = {
            "a task that waits for the slot": (["--limit", "1"], {}),
            "a task that waits for a file of the landed task": (
                [],
                {"files": [self.FILE]},
            ),
            "a task that waits for the landed task": ([], {"after": [REF]}),
            "no pending task": ([], None),
        }
        for name, (flags, row) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, *flags)
                others = []
                if row is not None:
                    self.add_other(tmp, repo, env, **row)
                    others = [self.OTHER]
                self.assertEqual(self.next_refs(repo, env), [])
                status, lines = self.land(repo, env, "--next")
                self.assertEqual(status, 0, lines)
                listed = self.after_result(lines)
                self.assertEqual(
                    git("log", "-1", "--format=%s", cwd=repo, env=env),
                    self.SUBJECT,
                )
                # The list of Workflow inputs follows the RESULT line.
                started = json.loads("\n".join(listed))
                self.assertEqual([t["task"]["ref"] for t in started], others)
                self.assertEqual(
                    self.task_states(tmp),
                    {REF: "landed", **dict.fromkeys(others, "inflight")},
                )
                # Each input names a task that is ready for its Workflow,
                # as an input of the next command does.
                run = Path(tmp, "run").resolve()
                for t in started:
                    self.assertTrue(Path(t["task"]["wt"], ".git").exists())
                    self.assertTrue(Path(t["task"]["dir"], "task.md").exists())
                    self.assertEqual(Path(t["run"]), run)
                    # The landing writes the copy of close-task.js that the
                    # Workflow of the task loads.
                    copy = Path(t["script"])
                    self.assertEqual(copy, task_copy(run, self.OTHER))
                    self.assertEqual(copy.read_text(), copy_text(self.OTHER, "t"))

    def test_next_after_landing_names_models(self):
        # The input of a task that a landing starts names the models of
        # the run, as an input of the next command does.
        with tempfile.TemporaryDirectory() as tmp:
            flags = model_flags({"implementer": FABLE, DEFAULT_ROLE: OPUS})
            repo, env = self.start_task(tmp, *flags)
            self.add_other(tmp, repo, env, after=[REF])
            status, lines = self.land(repo, env, "--next")
            self.assertEqual(status, 0, lines)
            started = json.loads("\n".join(self.after_result(lines)))
            self.assertEqual([t["task"]["ref"] for t in started], [self.OTHER])
            self.assertEqual(
                started[0]["models"],
                {**dict.fromkeys(ROLES, OPUS), "implementer": FABLE},
            )

    def test_landing_starts_no_task(self):
        # A next command can start the second task after each landing.
        # name: (the check, the land flags, the result)
        cases = {
            "a landing without --next": ("exit 0", [], "OK"),
            "a failed landing with --next": ("exit 1", ["--next"], "CHECKFAIL"),
        }
        for name, (check, flags, result) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, "--check", check)
                self.add_other(tmp, repo, env)
                landing = self.land(repo, env, *flags)
                if result == "OK":
                    self.assert_landed(repo, env, landing)
                else:
                    self.assert_failed(repo, env, landing, result)
                self.assertEqual(self.task_states(tmp)[self.OTHER], "pending")
                self.assertEqual(self.next_refs(repo, env), [self.OTHER])

    def test_landing_with_dirty_checkout_after_commit_lands_task(self):
        # The commit hook leaves a file in the main checkout. The base
        # branch holds the commit of the task by then.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, hook="touch left.txt")
            self.add_other(tmp, repo, env, after=[REF])
            status, lines = self.land(repo, env, "--next")
            self.assertEqual(status, 2, lines)
            subjects = git("log", "--format=%s", cwd=repo, env=env)
            self.assertEqual(subjects.splitlines(), [self.SUBJECT, "init"])
            # The output names the commit and the file. The RESULT line
            # comes last.
            commit = git("log", "-1", "--format=%h %s", cwd=repo, env=env)
            self.assertIn(f"{REF} landed as {commit}", lines[0])
            self.assertEqual(lines[1], "?? left.txt")
            self.assertRegex(lines[2], r"^TIMES commit=\S+$")
            self.assertEqual(
                lines[3],
                f"ACTION The task landed, and the main checkout {repo} then held"
                " a change that the commit did not record. Stop landing, find the"
                " cause, and repair the checkout before the next landing. Then"
                " run ultraclose.py next, because this landing did not run it. Do"
                " not land the task again.",
            )
            self.assertEqual(lines[4:], [f"RESULT {REF} POSTDIRTY"])
            # The landing finished its task as a landing with the result OK
            # does, and it did not run next.
            self.assertFalse(task_worktree(repo).exists())
            self.assertEqual(branches(work_clone(repo), env), ["main"])
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
            self.assertEqual(
                self.task_states(tmp), {REF: "landed", self.OTHER: "pending"}
            )
            [entry] = state_of(Path(tmp, "run"))["landings"]
            self.assertEqual((entry["ref"], entry["result"]), (REF, "POSTDIRTY"))
            # The task landed, so the run counts no failed landing for it.
            self.assertNotIn("failures", state_of(Path(tmp, "run"))["tasks"][REF])
            # The landing keeps the file for the caller, and the land
            # command refuses the landed task.
            self.assertEqual(
                git("status", "--porcelain", cwd=repo, env=env), "?? left.txt"
            )
            self.assertIn(f"{REF} is landed", refused("land", REF, cwd=repo, env=env))
            # The task that waited for the landed task can start.
            self.assertEqual(self.next_refs(repo, env), [self.OTHER])

    def test_landing_lists_changes_as_git_prints_them(self):
        # git status --porcelain starts the line of a tracked file with a
        # space when the change of the file is not staged. An M in the
        # first column marks a staged change, so the list keeps the space.
        change = f"echo changed >{self.FILE}"
        # name: (the init flags, the hook, the checkout where the test
        # changes the file before the landing, the result). The checkout
        # is None when a step of the landing changes the file.
        cases = {
            "a change of the main checkout": ([], "exit 0", "main", "DIRTY"),
            "a change of the worktree": ([], "exit 0", "worktree", "WTDIRTY"),
            "a change that the check makes": (
                ["--check", change],
                "exit 0",
                None,
                "WTDIRTY",
            ),
            "a change that the commit hook makes": ([], change, None, "POSTDIRTY"),
        }
        for name, (flags, hook, before, result) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, *flags, hook=hook)
                if before == "main":
                    # The main checkout tracks the file before the change.
                    Path(repo, self.FILE).write_text("b\n")
                    git("add", self.FILE, cwd=repo, env=env)
                    git("commit", "-q", "--no-verify", "-m", "b", cwd=repo, env=env)
                    Path(repo, self.FILE).write_text("changed\n")
                elif before == "worktree":
                    wt = task_worktree(repo)
                    Path(wt, self.FILE).write_text("changed\n")
                status, lines = self.land(repo, env)
                self.assertEqual(status, 2, lines)
                self.assertEqual(lines[-1], f"RESULT {REF} {result}")
                self.assertIn(f" M {self.FILE}", lines)

    def test_failed_next_keeps_result_of_landing(self):
        # The landing passes. Then the second task cannot start, because
        # aven does not print its task file.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            self.add_other(tmp, repo, env)
            Path(tmp, "bin", "aven").write_text('#!/bin/sh\ntest "$1" != context\n')
            status, lines = self.land(repo, env, "--next", stderr=subprocess.STDOUT)
            self.assertEqual(status, 1, lines)
            # The error of next follows the RESULT line.
            after = self.after_result(lines)
            self.assertIn(f"ultraclose: aven context {self.OTHER} failed", after[0])
            self.assertEqual(
                git("log", "-1", "--format=%s", cwd=repo, env=env), self.SUBJECT
            )
            self.assertEqual(
                self.task_states(tmp), {REF: "landed", self.OTHER: "pending"}
            )

    def test_lands_task_that_aven_does_not_set_to_done(self):
        # The aven stub fails each edit command of the task of the
        # landing, as aven does with a locked database. The base branch
        # holds the commit by then, so the task lands, and the second
        # task, which waits for it, can start.
        # name: (the land flags, the tasks that the landing starts)
        cases = {
            "a landing without --next": ([], []),
            "a landing with --next": (["--next"], [self.OTHER]),
        }
        for name, (flags, started) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                self.add_other(tmp, repo, env, after=[REF])
                Path(env["AVEN_ANSWERS"], f"{REF}.edit.fails").touch()
                status, lines = self.land(repo, env, *flags)
                # The failure status sends the caller to the report.
                self.assertEqual(status, 1, lines)
                # The report comes before the TIMES line. It names the
                # aven command, and it holds the error of aven.
                self.assertEqual(
                    lines[:3],
                    [
                        f"aven edit {REF} --status done failed:",
                        "Error: the database is locked",
                        "The task landed, but the aven task is still open. Run"
                        " the aven command again.",
                    ],
                )
                listed = self.after_result(lines[3:])
                # The ACTION line gives the aven command first.
                self.assertTrue(self.action(lines).startswith(STILL_OPEN), lines)
                self.assertEqual(
                    git("log", "-1", "--format=%s", cwd=repo, env=env),
                    self.SUBJECT,
                )
                # Only a landing with --next prints a list.
                self.assertEqual(bool(listed), bool(flags), lines)
                inputs = json.loads("\n".join(listed) or "[]")
                self.assertEqual([t["task"]["ref"] for t in inputs], started)
                self.assertEqual(
                    self.task_states(tmp),
                    {REF: "landed", self.OTHER: "inflight" if started else "pending"},
                )
                # The aven task of the landing is still active.
                active = [f"{ref} --status active" for ref in (REF, *started)]
                self.assertEqual(aven_edits(env), active)
                # A second landing finds a landed task. It does not look
                # for the worktree that the first landing removed.
                self.assertIn(
                    f"{REF} is landed", refused("land", REF, cwd=repo, env=env)
                )

    def test_dirty_checkout_lands_task_that_aven_does_not_set_to_done(self):
        # The commit hook leaves a file in the main checkout, and the aven
        # stub fails each edit command of the task of the landing. The
        # base branch holds the commit of the task by then.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, hook="touch left.txt")
            self.add_other(tmp, repo, env, after=[REF])
            Path(env["AVEN_ANSWERS"], f"{REF}.edit.fails").touch()
            status, lines = self.land(repo, env, "--next")
            self.assertEqual(status, 2, lines)
            # The report of the aven command comes first. The output then
            # names the commit and the file. The ACTION line gives the
            # aven command, and the RESULT line comes last.
            self.assertEqual(
                lines[:3],
                [
                    f"aven edit {REF} --status done failed:",
                    "Error: the database is locked",
                    "The task landed, but the aven task is still open. Run the"
                    " aven command again.",
                ],
            )
            commit = git("log", "-1", "--format=%h %s", cwd=repo, env=env)
            self.assertIn(f"{REF} landed as {commit}", lines[3])
            self.assertEqual(lines[4], "?? left.txt")
            self.assertRegex(lines[5], r"^TIMES commit=\S+$")
            self.assertEqual(
                lines[6:],
                [
                    f"ACTION The task landed, and the main checkout {repo} then"
                    " held a change that the commit did not record. Stop landing,"
                    " find the cause, and repair the checkout before the next"
                    f" landing. {STILL_OPEN}Then run ultraclose.py next, because"
                    " this landing did not run it. Do not land the task again.",
                    f"RESULT {REF} POSTDIRTY",
                ],
            )
            # The task landed, its aven task is still active, and the
            # landing did not run next.
            self.assertEqual(branches(work_clone(repo), env), ["main"])
            self.assertEqual(aven_edits(env), [f"{REF} --status active"])
            self.assertEqual(
                self.task_states(tmp), {REF: "landed", self.OTHER: "pending"}
            )
            self.assertIn(f"{REF} is landed", refused("land", REF, cwd=repo, env=env))

    def test_lands_task_whose_worktree_git_does_not_remove(self):
        # git does not remove a locked worktree, and it keeps the branch
        # that the worktree has checked out. The base branch holds the
        # commit by then, so the task lands, and the second task, which
        # waits for it, can start.
        # name: (the land flags, the tasks that the landing starts)
        cases = {
            "a landing without --next": ([], []),
            "a landing with --next": (["--next"], [self.OTHER]),
        }
        for name, (flags, started) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                self.add_other(tmp, repo, env, after=[REF])
                wt, clone = task_worktree(repo), work_clone(repo)
                git("worktree", "lock", wt, cwd=clone, env=env)
                status, lines = self.land(repo, env, *flags)
                # The failure status sends the caller to the reports.
                self.assertEqual(status, 1, lines)
                # The reports come before the TIMES line. Each report
                # names its git command and says what the command left.
                reports, rest = self.failed_commands(lines)
                landed = "The task landed, but"
                self.assertEqual(
                    [(command, left) for command, _, left in reports],
                    [
                        (
                            f"git worktree remove --force {wt}",
                            f"{landed} its worktree still exists. {self.AGAIN}",
                        ),
                        (
                            f"git branch -q -D task/{REF}",
                            f"{landed} its branch still exists. {self.AGAIN}",
                        ),
                    ],
                )
                # Each report holds the error of git. The second error
                # names the worktree that keeps the branch.
                self.assertIn("locked", reports[0][1])
                self.assertIn(str(wt), reports[1][1])
                listed = self.after_result(rest)
                # The ACTION line gives the repair of each failed command
                # first, in the order of the reports. The worktree keeps
                # the branch, so the repair of the branch removes the
                # worktree first.
                repairs = kept_worktree(wt, clone) + KEPT_BRANCH.format(
                    FIRST_REMOVE, clone
                )
                action = self.action(lines)
                self.assertTrue(action.startswith(repairs), action)
                if not flags:
                    self.assertEqual(action, repairs + RUN_NEXT)
                self.assertEqual(
                    git("log", "-1", "--format=%s", cwd=repo, env=env),
                    self.SUBJECT,
                )
                # Only a landing with --next prints a list.
                self.assertEqual(bool(listed), bool(flags), lines)
                inputs = json.loads("\n".join(listed) or "[]")
                self.assertEqual([t["task"]["ref"] for t in inputs], started)
                self.assertEqual(
                    self.task_states(tmp),
                    {REF: "landed", self.OTHER: "inflight" if started else "pending"},
                )
                # aven set the aven task of the landing to done.
                self.assertIn(f"{REF} --status done", aven_edits(env))
                # git kept the worktree and the branch, and the land
                # command refuses the landed task.
                self.assertTrue(wt.exists())
                self.assertIn(f"task/{REF}", branches(clone, env))
                self.assertIn(
                    f"{REF} is landed", refused("land", REF, cwd=repo, env=env)
                )
                # After the caller unlocks the worktree, the two commands
                # of the reports remove the worktree and the branch in the
                # work clone.
                git("worktree", "unlock", wt, cwd=clone, env=env)
                for command, _, _ in reports:
                    git(*command.split()[1:], cwd=clone, env=env)
                self.assertFalse(wt.exists())
                self.assertNotIn(f"task/{REF}", branches(clone, env))

    def test_lands_task_whose_branch_git_does_not_delete(self):
        # A second worktree has the task branch checked out. So git
        # removes the worktree of the task, and it keeps the branch.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            name, second = f"task/{REF}", Path(tmp, "second").resolve()
            clone = work_clone(repo)
            git("worktree", "add", "-q", "--force", second, name, cwd=clone, env=env)
            status, lines = self.land(repo, env)
            self.assertEqual(status, 1, lines)
            # The landing reports only the command that failed, and the
            # error of git names the second worktree.
            reports, rest = self.failed_commands(lines)
            self.assertEqual(len(reports), 1, lines)
            [(command, error, left)] = reports
            self.assertEqual(command, f"git branch -q -D {name}")
            self.assertIn(str(second), error)
            self.assertEqual(
                left, f"The task landed, but its branch still exists. {self.AGAIN}"
            )
            self.assertEqual(self.after_result(rest), [])
            # git removed the worktree, so the ACTION line repairs the
            # cause that the error names, and then deletes the branch.
            self.assertEqual(
                self.action(lines),
                KEPT_BRANCH.format(FIRST_REPAIR, clone) + RUN_NEXT,
            )
            self.assertEqual(self.task_states(tmp), {REF: "landed"})
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
            self.assertFalse(task_worktree(repo).exists())
            self.assertEqual(branches(clone, env), ["main", name])
            # After the second worktree leaves, the command of the report
            # deletes the branch.
            git("worktree", "remove", second, cwd=clone, env=env)
            git(*command.split()[1:], cwd=clone, env=env)
            self.assertEqual(branches(clone, env), ["main"])

    def test_dirty_checkout_lands_task_whose_worktree_git_does_not_remove(self):
        # The commit hook leaves a file in the main checkout, and git does
        # not remove the locked worktree. The base branch holds the commit
        # of the task by then.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, hook="touch left.txt")
            self.add_other(tmp, repo, env, after=[REF])
            wt, clone = task_worktree(repo), work_clone(repo)
            git("worktree", "lock", wt, cwd=clone, env=env)
            status, lines = self.land(repo, env, "--next")
            self.assertEqual(status, 2, lines)
            # The reports of the two git commands come first. The output
            # then names the commit and the file. The ACTION line gives the
            # repair of the two git commands after the repair of the main
            # checkout, and the RESULT line comes last.
            reports, rest = self.failed_commands(lines)
            self.assertEqual(
                [command for command, _, _ in reports],
                [f"git worktree remove --force {wt}", f"git branch -q -D task/{REF}"],
            )
            commit = git("log", "-1", "--format=%h %s", cwd=repo, env=env)
            self.assertIn(f"{REF} landed as {commit}", rest[0])
            self.assertEqual(rest[1], "?? left.txt")
            self.assertRegex(rest[2], r"^TIMES commit=\S+$")
            real = Path(repo).resolve()
            self.assertEqual(
                rest[3:],
                [
                    f"ACTION The task landed, and the main checkout {real} then"
                    " held a change that the commit did not record. Stop landing,"
                    " find the cause, and repair the checkout before the next"
                    f" landing. {kept_worktree(wt, clone)}"
                    f"{KEPT_BRANCH.format(FIRST_REMOVE, clone)}Then run"
                    " ultraclose.py next, because this landing did not run it. Do"
                    " not land the task again.",
                    f"RESULT {REF} POSTDIRTY",
                ],
            )
            # The task landed, aven set its aven task to done, and the
            # landing did not run next.
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
            self.assertEqual(
                self.task_states(tmp), {REF: "landed", self.OTHER: "pending"}
            )
            self.assertIn(f"{REF} is landed", refused("land", REF, cwd=repo, env=env))

    def test_lands_task_whose_worktree_git_removes_in_part(self):
        # git deletes its record of the worktree and fails on a file in
        # the worktree. So only the directory remains, git deletes the
        # branch, and the task lands.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            with self.removed_in_part(repo) as wt:
                status, lines = self.land(repo, env)
                self.assert_removed_in_part(repo, env, wt)
            self.assertEqual(status, 1, lines)
            # The landing reports only the git command that removes the
            # worktree. The report tells the caller to delete the
            # directory, because a second run of the command fails.
            reports, rest = self.failed_commands(lines)
            self.assertEqual(len(reports), 1, lines)
            [(command, error, left)] = reports
            self.assertEqual(command, f"git worktree remove --force {wt}")
            self.assertIn("Permission denied", error)
            self.assertEqual(
                left,
                "The task landed, and git no longer lists its worktree, but the"
                " directory of the worktree still exists. Repair the cause of the"
                " error, and delete the directory.",
            )
            self.assertEqual(self.after_result(rest), [])
            # The ACTION line gives the command that deletes the directory.
            self.assertEqual(self.action(lines), kept_directory(wt) + RUN_NEXT)
            self.assertEqual(self.task_states(tmp), {REF: "landed"})
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
            self.assertEqual(branches(work_clone(repo), env), ["main"])
            # After the caller removes the cause, it can delete the directory.
            shutil.rmtree(wt)

    def test_landing_updates_base_branch_of_work_clone(self):
        # The fixer of a running task merges the base branch of the work
        # clone, and no other command might run before that merge.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            status, lines = self.land(repo, env)
            self.assertEqual(status, 0, lines)
            landed = git("rev-parse", "main", cwd=repo, env=env)
            self.assertEqual(
                git("rev-parse", "main", cwd=work_clone(repo), env=env), landed
            )

    def test_lands_task_whose_work_clone_git_does_not_update(self):
        # The lock file of the branch stops git only when the branch
        # moves, so the sync at the start of the landing passes.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            clone = work_clone(repo)
            lock = clone / "refs" / "heads" / "main.lock"
            lock.touch()
            status, lines = self.land(repo, env)
            self.assertEqual(status, 0, lines)
            reports, rest = self.failed_commands(lines)
            [(command, error, left)] = reports
            self.assertTrue(command.startswith("git fetch -q"), command)
            self.assertIn("main.lock", error)
            self.assertEqual(
                left,
                "The task landed, but the main branch of the work clone lacks its"
                " commit. The next args or land command of ultraclose.py updates"
                " that branch.",
            )
            self.assertEqual(self.after_result(rest), [])
            self.assertEqual(self.task_states(tmp), {REF: "landed"})
            # The next command that starts a task updates the branch.
            lock.unlink()
            self.add_other(tmp, repo, env)
            self.assertEqual(self.next_refs(repo, env), [self.OTHER])
            landed = git("rev-parse", "main", cwd=repo, env=env)
            self.assertEqual(git("rev-parse", "main", cwd=clone, env=env), landed)

    def test_next_reports_leftover_work_after_landing(self):
        # An earlier run left the branch of the second task. The landing
        # passes, and its next starts no task.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            self.add_other(tmp, repo, env)
            other = f"task/{self.OTHER}"
            git("branch", other, cwd=work_clone(repo), env=env)
            status, lines = self.land(repo, env, "--next", stderr=subprocess.STDOUT)
            self.assertEqual(status, 1, lines)
            # The refusal of next follows the RESULT line.
            after = self.after_result(lines)
            self.assertIn(
                f"{self.OTHER}: the branch {other}, 0 commits ahead of main", after
            )
            message = "\n".join(after)
            self.assertIn(OWN_WORK, message)
            # The task of the landing has landed, so the refusal names next
            # and not the landing.
            self.assertIn(RETRY.format("next"), message)
            self.assertEqual(
                self.task_states(tmp), {REF: "landed", self.OTHER: "pending"}
            )
            # The refusal keeps the times that the landing recorded.
            [entry] = state_of(Path(tmp, "run"))["landings"]
            self.assertEqual((entry["ref"], entry["result"]), (REF, "OK"))
            git("branch", "-D", other, cwd=work_clone(repo), env=env)
            self.assertEqual(self.next_refs(repo, env), [self.OTHER])

    def test_result_reaches_output_before_next(self):
        # The aven stub holds the start of the second task until the test
        # creates the release file. The landing writes its output to a
        # file, so Python buffers it unless the landing flushes the
        # RESULT line.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            self.add_other(tmp, repo, env)
            waiting, release = Path(tmp, "waiting"), Path(tmp, "release")
            env = {k: v for k, v in env.items() if k != "PYTHONUNBUFFERED"}
            env.update(WAITING=str(waiting), RELEASE=str(release))
            Path(tmp, "bin", "aven").write_text(
                "#!/bin/sh\n"
                'if test "$1" = context; then\n'
                '  touch "$WAITING"\n'
                '  until test -e "$RELEASE"; do sleep 0.05; done\n'
                "fi\n"
                "echo stub\n"
            )
            output = Path(tmp, "output")
            with output.open("w") as f:
                p = subprocess.Popen(
                    [sys.executable, str(SCRIPT), "land", REF, "--next"],
                    cwd=repo,
                    env=env,
                    stdout=f,
                    stderr=subprocess.STDOUT,
                )
            try:
                deadline = time.monotonic() + 60
                while not waiting.exists():
                    self.assertIsNone(p.poll(), output.read_text())
                    self.assertLess(time.monotonic(), deadline, "next did not start")
                    time.sleep(0.05)
                # The next command is running, and the landing is done.
                self.assertEqual(
                    self.after_result(output.read_text().splitlines()), []
                )
            finally:
                release.touch()
                p.wait(timeout=60)
            self.assertEqual(p.returncode, 0, output.read_text())
            lines = output.read_text().splitlines()
            started = json.loads("\n".join(self.after_result(lines)))
            self.assertEqual([t["task"]["ref"] for t in started], [self.OTHER])

    def test_health(self):
        # name: (the service runs at the start, the check, the hook, the
        # result, when the health command failed)
        cases = {
            "the service is down before the merge": (
                False,
                self.RECORD,
                "exit 0",
                "HEALTHFAIL",
                "before the merge",
            ),
            "the service stops during the check": (
                True,
                self.STOP,
                "exit 0",
                "HEALTHFAIL",
                "after the check failed",
            ),
            "the service stops during the commit": (
                True,
                self.RECORD,
                self.STOP,
                "HEALTHFAIL",
                "after the commit failed",
            ),
            "the check fails and the service answers": (
                True,
                "exit 1",
                "exit 0",
                "CHECKFAIL",
                None,
            ),
            "the hook fails and the service answers": (
                True,
                self.RECORD,
                "exit 1",
                "COMMITFAIL",
                None,
            ),
        }
        for name, (up, check, hook, result, when) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(
                    tmp, "--check", check, "--health", self.HEALTH, hook=hook
                )
                if up:
                    Path(env["ENGINE"]).touch()
                landing = self.land(repo, env)
                self.assert_failed(repo, env, landing, result)
                output = self.detail(landing[1])
                if when:
                    self.assertIn("no engine", output)
                    found = [line for line in output if when in line]
                    self.assertTrue(found, output)
                    # After a failed step, the output names the log of
                    # that step, which shows whether the step stopped the
                    # service.
                    if when.startswith("after"):
                        log = Path(found[0].split(", see ", 1)[1])
                        self.assertIn(self.CAUSE, log.read_text())
                else:
                    self.assertNotIn("no engine", output)
                # A landing that starts with the service down skips the check.
                self.assertEqual(Path(env["RAN"]).exists(), up and check == self.RECORD)

    def test_land_again_after_repair(self):
        # The check passes and the service stops. Then the hook cannot run.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(
                tmp,
                "--check",
                self.STOP_ONCE,
                "--health",
                self.HEALTH,
                hook=self.HEALTH,
            )
            Path(env["ENGINE"]).touch()
            landing = self.land(repo, env)
            self.assert_failed(repo, env, landing, "HEALTHFAIL")
            self.assertTrue(
                any("after the commit failed" in line for line in landing[1]), landing
            )
            # The task did not change. The service runs again.
            Path(env["ENGINE"]).touch()
            self.assert_landed(repo, env, self.land(repo, env))

    def test_config_changes_health(self):
        # The service is down. name: (the init flags, the config flags,
        # whether the landing ends in HEALTHFAIL)
        cases = {
            "config sets a health command": ([], ["--health", self.HEALTH], True),
            "config removes the health command": (
                ["--health", self.HEALTH],
                ["--health", ""],
                False,
            ),
        }
        for name, (flags, config, fails) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, *flags)
                ultraclose("config", *config, cwd=repo, env=env)
                landing = self.land(repo, env)
                if fails:
                    self.assert_failed(repo, env, landing, "HEALTHFAIL")
                else:
                    self.assert_landed(repo, env, landing)

    def test_state_without_health_key(self):
        # A run can continue from a state file that init wrote without
        # the health key.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            state = Path(tmp, "run", "state.json")
            st = json.loads(state.read_text())
            del st["config"]["health"]
            state.write_text(json.dumps(st))
            self.assert_landed(repo, env, self.land(repo, env))

    def test_records_times(self):
        # A step that takes half a second.
        slow = "sleep 0.5"
        # name: (the init flags, the hook, the result, the timed steps
        # that ran, the step that takes half a second)
        cases = {
            "a slow check": (
                ["--check", slow],
                "exit 0",
                "OK",
                ["check", "commit"],
                "check",
            ),
            "a slow commit hook and no check": ([], slow, "OK", ["commit"], "commit"),
            "a failed check": (
                ["--check", "exit 1"],
                "exit 0",
                "CHECKFAIL",
                ["check"],
                None,
            ),
            "a failed commit hook": (
                ["--check", self.RECORD],
                "exit 1",
                "COMMITFAIL",
                ["check", "commit"],
                None,
            ),
            "a service that stops during the check": (
                ["--check", self.STOP, "--health", self.HEALTH],
                "exit 0",
                "HEALTHFAIL",
                ["check"],
                None,
            ),
        }
        for name, (flags, hook, result, steps, slow_step) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, *flags, hook=hook)
                Path(env["ENGINE"]).touch()
                _, lines = self.land(repo, env)
                # A run starts from a state file without the landings key.
                [entry] = state_of(Path(tmp, "run"))["landings"]
                self.assertEqual((entry["ref"], entry["result"]), (REF, result))
                self.assertEqual(sorted(entry["times"]), steps)
                if slow_step:
                    self.assertGreaterEqual(entry["times"][slow_step], 0.5)
                # The TIMES line comes after the failing output and before
                # the ACTION line and the RESULT line. The first landing has
                # no median.
                times = " ".join(rf"{step}=\S+" for step in steps)
                self.assertRegex(lines[-3], f"^TIMES {times}$")
                self.assertRegex(lines[-2], "^ACTION ")
                self.assertTrue(lines[-1].startswith(f"RESULT {REF} {result}"), lines)

    def test_records_time_of_both_commit_attempts(self):
        # The first run of the hook drops the file of the task from the
        # index, so the landing commits a second time. Each run of the
        # hook takes half a second.
        hook = 'test -e "$RAN" || { touch "$RAN"; git rm -q --cached a.txt; }; sleep 0.5'
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, hook=hook)
            landing = self.land(repo, env)
            self.assert_landed(repo, env, landing)
            self.assertEqual(
                git("ls-tree", "--name-only", "HEAD", cwd=repo, env=env), "a.txt"
            )
            [entry] = state_of(Path(tmp, "run"))["landings"]
            self.assertEqual((entry["ref"], entry["result"]), (REF, "OK"))
            # The time of the commit covers both attempts.
            self.assertGreaterEqual(entry["times"]["commit"], 1.0)
            self.assertRegex(landing[1][-3], r"^TIMES commit=\S+$")

    def test_keeps_change_that_commit_hook_stages(self):
        # name: (the hook after the line that records its run, the files
        # of the commit, the content of the file of the task, the runs of
        # the hook)
        cases = {
            # The hook regenerates a file that the squash left alone, as
            # a hook that writes a package inventory does. The first
            # commit keeps it.
            "a file beyond the squash": (
                "echo gen >gen.txt; git add gen.txt",
                "a.txt\ngen.txt",
                "a\n",
                1,
            ),
            # The hook rewrites the file of the task the same way each
            # time. The second commit records the tree of the first one.
            "the same change to the file of the task": (
                "echo b >a.txt; git add a.txt",
                "a.txt",
                "b\n",
                2,
            ),
        }
        for name, (hook, files, content, runs) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, hook=f'echo ran >>"$RAN"; {hook}')
                landing = self.land(repo, env, timeout=60)
                self.assert_landed(repo, env, landing)
                self.assertEqual(
                    git("ls-tree", "--name-only", "HEAD", cwd=repo, env=env), files
                )
                self.assertEqual(Path(repo, self.FILE).read_text(), content)
                self.assertEqual(git("status", "--porcelain", cwd=repo, env=env), "")
                self.assertEqual(Path(env["RAN"]).read_text(), "ran\n" * runs)

    def test_landing_that_stops_before_check_records_no_time(self):
        # name: (the init flags, whether the task has a commit message,
        # the result)
        cases = {
            "no commit message": ([], False, "NOMSG"),
            "the service is down before the merge": (
                ["--health", self.HEALTH],
                True,
                "HEALTHFAIL",
            ),
        }
        for name, (flags, has_message, result) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, "--check", self.RECORD, *flags)
                if not has_message:
                    Path(tmp, "run", "tasks", REF, "msg.txt").unlink()
                landing = self.land(repo, env)
                self.assert_failed(repo, env, landing, result)
                self.assertNotIn("landings", state_of(Path(tmp, "run")))
                self.assertFalse(
                    [line for line in landing[1] if line.startswith("TIMES")], landing
                )

    def test_result_line_follows_times_that_run_cannot_record(self):
        # The check fails, and it puts a directory in the place of the
        # file that the next write of the state takes.
        block = 'mkdir "$BLOCK"; exit 1'
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--check", block)
            env["BLOCK"] = str(Path(tmp, "run", "state.json.tmp"))
            before = state_of(Path(tmp, "run"))
            landing = self.land(repo, env)
            self.assert_failed(repo, env, landing, "CHECKFAIL")
            lines = landing[1]
            self.assertTrue(
                lines[-4].startswith("the run did not record this landing"), lines
            )
            self.assertRegex(lines[-3], r"^TIMES check=\S+$")
            # The run counts no failed landing that it cannot record.
            before["tasks"][REF]["state"] = "approved"
            self.assertEqual(state_of(Path(tmp, "run")), before)

    def test_times_line_gives_medians_of_landed_tasks(self):
        def landing(result, **times):
            return {"ref": "APP-0001", "result": result, "times": times}

        # The medians count the landings that landed a task. The times
        # of their checks are 80 and 90 seconds, and the times of their
        # commits are 10, 20, and 710 seconds.
        earlier = [
            landing("OK", check=80, commit=10),
            landing("CHECKFAIL", check=9000),
            landing("OK", check=90, commit=20),
            landing("COMMITFAIL", check=9000, commit=9000),
            landing("OK", commit=710),
        ]
        medians = {"check": "1m25s", "commit": "20s"}
        # name: (the init flags, the hook, the result, the median of each
        # timed step that ran)
        cases = {
            "a landed task": (["--check", self.RECORD], "exit 0", "OK", medians),
            "a landed task of a run without a check": (
                [],
                "exit 0",
                "OK",
                {"commit": "20s"},
            ),
            "a failed commit hook": (
                ["--check", self.RECORD],
                "exit 1",
                "COMMITFAIL",
                medians,
            ),
        }
        for name, (flags, hook, result, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, *flags, hook=hook)
                state = Path(tmp, "run", "state.json")
                st = json.loads(state.read_text())
                st["landings"] = earlier
                state.write_text(json.dumps(st))
                _, lines = self.land(repo, env)
                times = " ".join(
                    rf"{step}=\S+ \(median {median}\)" for step, median in want.items()
                )
                self.assertRegex(lines[-3], f"^TIMES {times}$")
                self.assertTrue(lines[-1].startswith(f"RESULT {REF} {result}"), lines)
                # The run keeps the earlier landings and adds this one.
                landings = state_of(Path(tmp, "run"))["landings"]
                self.assertEqual(landings[:-1], earlier)
                self.assertEqual(
                    (landings[-1]["ref"], landings[-1]["result"]), (REF, result)
                )

    def test_stops_step_that_runs_longer_than_step_timeout(self):
        # The first run of the step hangs.
        # name: (the check, the hook, the step that hangs, the result)
        cases = {
            "a check that hangs": (self.HANG_ONCE, "exit 0", "check", "CHECKTIMEOUT"),
            "a commit hook that hangs": (
                "",
                self.HANG_ONCE,
                "commit",
                "COMMITTIMEOUT",
            ),
        }
        for name, (check, hook, step, result) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as top:
                tmp, repo, env, limit, landing = self.land_hung(
                    top, "--check", check, hook=hook
                )
                # The step waited for a process that it started. The
                # landing ended that process with the step.
                self.assert_ended(self.hung_process(env))
                # After a stopped commit, the main checkout holds no
                # change of the task.
                self.assert_failed(repo, env, landing, result)
                run = Path(tmp, "run").resolve()
                log = run / "logs" / f"{REF}.{step}.log"
                lines = landing[1]
                self.assertIn(
                    f"the {step} ran longer than the step timeout of {limit}s, so"
                    f" the landing stopped it, see {log}",
                    lines,
                )
                # The end of the log shows where the step stopped.
                self.assertIn(self.WAITS, lines)
                self.assertIn(self.WAITS, log.read_text())
                [entry] = state_of(run)["landings"]
                self.assertEqual((entry["ref"], entry["result"]), (REF, result))
                self.assertGreaterEqual(entry["times"][step], limit)
                # The step ended on the SIGINT of the stop, and the landing
                # saw it end before the time of the next signal.
                self.assertLess(entry["times"][step], limit + GRACE)
                self.assertRegex(lines[-3], rf"^TIMES (check=\S+ )?{step}=\S+$")
                # The landing lock is free, and the task lands when its
                # step ends in time. On a loaded host, a step that passes
                # might take longer than the step timeout of the first
                # landing. So the run takes the default step timeout
                # before the second landing.
                ultraclose(
                    "config", "--step-timeout", str(STEP_TIMEOUT), cwd=repo, env=env
                )
                self.assert_landed(repo, env, self.land(repo, env, timeout=60))

    def test_land_hung_ends_step_on_sigint_that_caller_ignores(self):
        # The test process ignores SIGINT, as it does when a shell without
        # job control starts it in the background.
        self.addCleanup(
            signal.signal,
            signal.SIGINT,
            signal.signal(signal.SIGINT, signal.SIG_IGN),
        )
        with tempfile.TemporaryDirectory() as top:
            tmp, repo, env, limit, landing = self.land_hung(top, "--check", self.HANG)
            self.assert_ended(self.hung_process(env))
            self.assert_failed(repo, env, landing, "CHECKTIMEOUT")
            # The step ended before the time of SIGTERM.
            [entry] = state_of(Path(tmp, "run"))["landings"]
            self.assertLess(entry["times"]["check"], limit + GRACE)

    def test_stops_process_group_that_step_ends_after_sigint(self):
        # The hook stands in for lefthook, which runs some hook commands
        # in process groups of their own and ends them only after SIGINT.
        with tempfile.TemporaryDirectory() as top:
            manager = Path(top, "manager.py")
            manager.write_text(MANAGER)
            hook = f'exec "{sys.executable}" "{manager}"'
            tmp, repo, env, limit, landing = self.land_hung(top, hook=hook)
            self.assert_ended(self.hung_process(env))
            self.assert_failed(repo, env, landing, "COMMITTIMEOUT")
            # Every process of the commit ended on the SIGINT of the stop,
            # and the landing saw them end before the time of SIGTERM.
            [entry] = state_of(Path(tmp, "run"))["landings"]
            self.assertLess(entry["times"]["commit"], limit + GRACE)

    def test_land_hung_lands_again_after_step_that_starts_late(self):
        # The step starts to hang after more than half of the first step
        # timeout, as a step on a loaded host might. Its first landing
        # shows nothing about a step that hangs, so land_hung lands a new
        # task with a longer step timeout. The first two step timeouts of
        # this test are short, so that the test ends soon. The last one
        # keeps the bound of TIMEOUTS for a loaded host.
        self.TIMEOUTS = (1, 3, 20)
        late = f"sleep 0.7; {self.HANG}"
        with tempfile.TemporaryDirectory() as top:
            _, repo, env, limit, landing = self.land_hung(top, "--check", late)
            self.assertGreater(limit, self.TIMEOUTS[0])
            # The landing ran with the step timeout that land_hung
            # returns, and it stopped a step that hung.
            self.assertIn(f"the step timeout of {limit}s", "\n".join(landing[1]))
            self.assert_ended(self.hung_process(env))
            self.assert_failed(repo, env, landing, "CHECKTIMEOUT")

    def test_land_hung_starts_each_task_with_start_function(self):
        # The step of the first landing starts late, so land_hung lands a
        # new task with a longer step timeout. The start function starts
        # each task in a directory of its own. It sets the step timeout
        # of each run with the config command.
        self.TIMEOUTS = (1, 3, 20)
        late = f"sleep 0.7; {self.HANG}"
        # The directory and the step timeout of each task.
        started = []

        def start(tmp, limit):
            started.append((tmp, limit))
            repo, env = self.start_task(tmp, "--check", late)
            ultraclose("config", "--step-timeout", str(limit), cwd=repo, env=env)
            return repo, env

        with tempfile.TemporaryDirectory() as top:
            tmp, repo, env, limit, landing = self.land_hung(top, start=start)
            # On a loaded host, the step of the second landing might
            # start late as well, and land_hung then lands a third task.
            count = len(started)
            self.assertGreater(count, 1)
            self.assertEqual([step for _, step in started], [*self.TIMEOUTS[:count]])
            self.assertEqual(len({directory for directory, _ in started}), count)
            # land_hung returns the last task, and the landing of that
            # task ran with the step timeout of the config command.
            self.assertEqual((tmp, limit), started[-1])
            self.assertEqual(repo, Path(tmp, "repo").resolve())
            self.assertIn(f"the step timeout of {limit}s", "\n".join(landing[1]))
            self.assert_ended(self.hung_process(env))
            self.assert_failed(repo, env, landing, "CHECKTIMEOUT")

    def test_land_hung_stops_step_before_its_sleep_ends(self):
        for limit in self.TIMEOUTS:
            # A landing sends SIGTERM to a step one step timeout plus
            # GRACE after the step starts. The step of land_hung still
            # sleeps at that time. So a step that ends before the SIGTERM
            # ended on the SIGINT of the stop.
            self.assertLess(limit + GRACE, HANG_SECONDS)
            # The stop of a step sends SIGINT, SIGTERM, and SIGKILL GRACE
            # seconds apart. So a land command ends three times GRACE at
            # most after the step timeout ends. ends() then waits
            # END_SECONDS for a process of the step. The second process
            # of STUBBORN and the process of OUTLASTS_SIGINT still sleep
            # at that time. A land command that ends before it stops the
            # step ends sooner. So a process that ends() finds ended did
            # not end with its sleep. A test that reads the process then
            # catches a land command that leaves the step running.
            self.assertLess(limit + 3 * GRACE + END_SECONDS, OUTLAST_SECONDS)

    def test_stops_processes_that_ignore_signals(self):
        # The landing sends SIGTERM to the processes that SIGINT did not
        # end, and it kills the processes that SIGTERM did not end.
        with tempfile.TemporaryDirectory() as top:
            script = Path(top, "stubborn.sh")
            script.write_text(STUBBORN)
            hook = f'exec sh "{script}"'

            def start(tmp, limit):
                repo, env = self.start_task(
                    tmp, "--step-timeout", str(limit), hook=hook
                )
                env["STOPPED"] = str(Path(tmp, "stopped"))
                return repo, env

            _, repo, env, _, landing = self.land_hung(top, start=start)
            self.assert_ended(self.hung_process(env))
            # The first process got SIGTERM before the landing killed the
            # processes of the step.
            self.assertTrue(Path(env["STOPPED"]).exists())
            self.assert_failed(repo, env, landing, "COMMITTIMEOUT")

    def test_config_changes_step_timeout(self):
        # The run starts with the default step timeout, and the step
        # hangs for less time than that. So only the step timeout of the
        # config command stops the step.
        def start(tmp, limit):
            repo, env = self.start_task(tmp, "--check", self.HANG)
            ultraclose("config", "--step-timeout", str(limit), cwd=repo, env=env)
            return repo, env

        with tempfile.TemporaryDirectory() as top:
            _, repo, env, _, landing = self.land_hung(top, start=start)
            self.assert_ended(self.hung_process(env))
            self.assert_failed(repo, env, landing, "CHECKTIMEOUT")

    def test_state_without_step_timeout_key(self):
        # A run can continue from a state file that init wrote without
        # the stepTimeout key. Its landings have the default step timeout.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--check", self.RECORD)
            state = Path(tmp, "run", "state.json")
            st = json.loads(state.read_text())
            del st["config"]["stepTimeout"]
            state.write_text(json.dumps(st))
            self.assert_landed(repo, env, self.land(repo, env, timeout=60))

    def test_stopped_step_does_not_run_health_command(self):
        # The service is down when the landing stops the step. A failed
        # step with the service down ends the landing with HEALTHFAIL.
        stop = 'rm "$ENGINE"; '
        # name: (the check, the hook, the result)
        cases = {
            "a check that hangs": (
                stop + self.HANG,
                "exit 0",
                "CHECKTIMEOUT",
            ),
            "a commit hook that hangs": (
                "",
                stop + self.HANG,
                "COMMITTIMEOUT",
            ),
        }
        for name, (check, hook, result) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as top:

                def start(tmp, limit):
                    repo, env = self.start_task(
                        tmp,
                        "--check",
                        check,
                        "--health",
                        self.HEALTH,
                        "--step-timeout",
                        str(limit),
                        hook=hook,
                    )
                    Path(env["ENGINE"]).touch()
                    return repo, env

                _, repo, env, _, landing = self.land_hung(top, start=start)
                self.assert_ended(self.hung_process(env))
                self.assert_failed(repo, env, landing, result)
                self.assertNotIn("no engine", landing[1])

    def test_result_line_follows_checkout_that_landing_cannot_restore(self):
        # The hook leaves the lock file of the index and hangs, as a git
        # process that the landing kills can. No git command can then
        # restore the main checkout.
        hook = f'touch "$LOCK"; {self.HANG_ONCE}'
        # The HEAD of each main checkout before its landing, by the path
        # of the main checkout.
        heads = {}

        def start(tmp, limit):
            repo, env = self.start_task(tmp, "--step-timeout", str(limit), hook=hook)
            # The output names the main checkout and the lock file by the
            # real path of the repository, which is the path that git
            # prints. A temporary directory can sit behind a symbolic link.
            repo = repo.resolve()
            env["LOCK"] = str(Path(repo, ".git", "index.lock"))
            heads[repo] = git("rev-parse", "HEAD", cwd=repo, env=env)
            return repo, env

        with tempfile.TemporaryDirectory() as top:
            _, repo, env, _, (status, lines) = self.land_hung(top, start=start)
            lock = Path(env["LOCK"])
            head = heads[repo]
            self.assert_ended(self.hung_process(env))
            self.assertEqual(status, 2, lines)
            self.assertEqual(lines[-1], f"RESULT {REF} COMMITTIMEOUT")
            self.assertRegex(lines[-3], r"^TIMES commit=\S+$")
            # The action starts with the repair of the main checkout.
            self.assertTrue(
                self.action(lines).startswith(
                    "The landing did not restore the main checkout. Repair it"
                    " before the next landing. Confirm that no git process runs"
                    f" in {repo}, and remove the lock file that the error names."
                ),
                lines,
            )
            # The output names the branch whose changes the main checkout
            # holds, the git command that failed, and the lock file.
            output = "\n".join(lines)
            self.assertIn(
                "the landing did not restore the main checkout, which still"
                f" holds the changes of task/{REF}:",
                lines,
            )
            reset = f"git reset -q --hard {head}"
            self.assertIn(f"ultraclose: {reset} failed in {repo}:", lines)
            self.assertIn(str(lock), output)
            self.assertNotEqual(git("status", "--porcelain", cwd=repo, env=env), "")
            # The task lands after the lock file leaves and the two
            # commands of the rollback run. On a loaded host, a commit
            # that passes might take longer than the step timeout of the
            # first landing. So the run takes the default step timeout
            # before the second landing.
            lock.unlink()
            git(*reset.split()[1:], cwd=repo, env=env)
            git("clean", "-qfd", cwd=repo, env=env)
            ultraclose("config", "--step-timeout", str(STEP_TIMEOUT), cwd=repo, env=env)
            self.assert_landed(repo, env, self.land(repo, env, timeout=60))

    def test_signal_during_restore_lets_git_command_finish(self):
        # The landing restores the main checkout after a commit that fails
        # and after a commit that it stops. The git wrapper sends a signal
        # to the land command when the landing runs the first git command
        # of the restore. The wrapper waits until the land command ends.
        # Then it runs that git command and records that the command
        # passed.
        # result: the commit hook
        hooks = {"COMMITFAIL": "exit 1", "COMMITTIMEOUT": self.HANG}
        for (result, hook), sig in itertools.product(
            hooks.items(), (signal.SIGTERM, signal.SIGHUP)
        ):
            with (
                self.subTest(result=result, signal=sig.name),
                tempfile.TemporaryDirectory() as top,
            ):
                # When the caller of the test ignores the signal, the land
                # command of this test inherits that and ignores it as well.
                if signal.getsignal(sig) == signal.SIG_IGN:
                    self.skipTest(f"the caller of the test ignores {sig.name}")
                # The record of the wrapper of each task. land_hung starts
                # a task for each land command that it runs, and each of
                # those land commands restores the main checkout.
                resets = []

                def start(tmp, limit=None):
                    flags = ["--step-timeout", str(limit)] if limit else []
                    repo, env = self.start_task(tmp, *flags, hook=hook)
                    wrapper = Path(tmp, "wrapper")
                    wrapper.mkdir()
                    real = shutil.which("git", path=env["PATH"])
                    reset = Path(tmp, "reset")
                    (wrapper / "git").write_text(
                        "#!/bin/sh\n"
                        'if [ "$1 $2 $3" = "reset -q --hard" ]; then\n'
                        f"  kill -{sig.name.removeprefix('SIG')} $PPID\n"
                        "  while kill -0 $PPID 2>/dev/null; do sleep 0.05; done\n"
                        f'  "{real}" "$@" && touch "{reset}"\n'
                        "  exit\n"
                        "fi\n"
                        f'exec "{real}" "$@"\n'
                    )
                    (wrapper / "git").chmod(0o755)
                    env["PATH"] = f"{wrapper}{os.pathsep}{env['PATH']}"
                    resets.append(reset)
                    return repo, env

                if result == "COMMITTIMEOUT":
                    _, repo, env, _, landing = self.land_hung(top, start=start)
                    self.assert_ended(self.hung_process(env))
                else:
                    repo, env = start(top)
                    landing = self.land(repo, env, timeout=60)
                status, lines = landing
                # The signal ended the land command before it printed a
                # result.
                self.assertEqual(status, -sig, lines)
                self.assertFalse(
                    [line for line in lines if line.startswith(f"RESULT {REF}")],
                    lines,
                )
                # The git command of each restore outlives its land command.
                deadline = time.monotonic() + 30
                while not all(reset.exists() for reset in resets):
                    self.assertLess(
                        time.monotonic(), deadline, "the git reset did not pass"
                    )
                    time.sleep(0.05)
                self.assertEqual(git("status", "--porcelain", cwd=repo, env=env), "")

    def test_signal_stops_step_that_runs(self):
        for sig in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
            with self.subTest(sig.name), tempfile.TemporaryDirectory() as tmp:
                # When the caller of the test ignores the signal, the land
                # command of this test inherits that and ignores it as well.
                if signal.getsignal(sig) == signal.SIG_IGN:
                    self.skipTest(f"the caller of the test ignores {sig.name}")
                repo, env = self.start_task(tmp, "--check", self.HANG)
                p = subprocess.Popen(
                    [sys.executable, str(SCRIPT), "land", REF],
                    cwd=repo,
                    env=env,
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                )
                try:
                    process = self.hung_process(env)
                    p.send_signal(sig)
                    p.wait(timeout=60)
                finally:
                    p.kill()
                    p.wait()
                self.assertNotEqual(p.returncode, 0)
                self.assert_ended(process)

    def test_signal_during_stop_ends_command_after_step_stops(self):
        # The step keeps running after SIGINT, so the landing sends it
        # SIGTERM GRACE seconds after SIGINT. A signal comes in that time.
        # name: (the signal that starts the stop, the signal that comes
        # during the stop, the exit status of the land command). The step
        # timeout starts the stop of a case that names no first signal.
        cases = {
            "a second SIGINT": (signal.SIGINT, signal.SIGINT, -signal.SIGINT),
            "SIGTERM after the step timeout": (
                None,
                signal.SIGTERM,
                128 + signal.SIGTERM,
            ),
        }
        for name, (first, second, status) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as top:
                # When the caller of the test ignores the signal, the land
                # command of this test inherits that and ignores it as well.
                if signal.getsignal(second) == signal.SIG_IGN:
                    self.skipTest(f"the caller of the test ignores {second.name}")
                program = Path(top, "program.py")
                program.write_text(OUTLASTS_SIGINT)
                check = f'exec "{sys.executable}" "{program}"'

                def start(tmp, limit):
                    repo, env = self.start_task(
                        tmp, "--check", check, "--step-timeout", str(limit)
                    )
                    env["INTERRUPTED"] = str(Path(tmp, "interrupted"))
                    return repo, env

                def stop(env, p):
                    """Send the signals of the case to the land command p.

                    Return the process of the step and the standard output
                    of the land command.
                    """
                    process = self.hung_process(env)
                    if first:
                        p.send_signal(first)
                    # The step records the SIGINT of the stop.
                    interrupted = Path(env["INTERRUPTED"])
                    deadline = time.monotonic() + 60
                    while not interrupted.exists():
                        self.assertLess(
                            time.monotonic(), deadline, "the stop did not start"
                        )
                        time.sleep(0.05)
                    p.send_signal(second)
                    return process, p.communicate(timeout=60)[0]

                if first:
                    # The first signal comes before the step timeout ends.
                    repo, env = start(top, STEP_TIMEOUT)
                    p = subprocess.Popen(
                        [sys.executable, str(SCRIPT), "land", REF],
                        cwd=repo,
                        env=env,
                        stdout=subprocess.PIPE,
                        stderr=subprocess.DEVNULL,
                        text=True,
                    )
                    try:
                        process, output = stop(env, p)
                    finally:
                        p.kill()
                        p.wait()
                else:
                    with self.hung_landing(top, start) as (_, _, env, _, p):
                        process, output = stop(env, p)
                self.assert_ended(process)
                # The signal ended the land command before it printed a
                # result.
                self.assertEqual(p.returncode, status)
                self.assertNotIn(f"RESULT {REF}", output)

    def test_keeps_signal_that_caller_ignores(self):
        # The land command inherits each signal that its caller ignores,
        # such as SIGHUP under nohup. That signal does not stop the step,
        # and the task lands.
        check = 'echo $$ >"$PROCESS"; sleep 3'
        for sig in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
            with self.subTest(sig.name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, "--check", check)
                ignore = f'trap "" {sig.name.removeprefix("SIG")}; exec "$0" "$@"'
                p = subprocess.Popen(
                    ["sh", "-c", ignore, sys.executable, str(SCRIPT), "land", REF],
                    cwd=repo,
                    env=env,
                    stdout=subprocess.PIPE,
                    stderr=subprocess.STDOUT,
                    text=True,
                )
                try:
                    self.hung_process(env)
                    p.send_signal(sig)
                    output = p.communicate(timeout=60)[0]
                finally:
                    p.kill()
                    p.wait()
                self.assert_landed(repo, env, (p.returncode, output.splitlines()))


class LockTest(LandCase):
    """A landing runs a git command again while another git process holds
    the lock file of an index.

    Other processes run git in the main checkout during a run, and each
    holds the lock file of the index for a moment. A landing whose lock
    file disappears continues. A landing whose lock file remains ends
    with LOCKED, and it never reports the lock file as a conflict.
    """

    # The git wrapper of lock_git. When the arguments of a git command
    # open with the text of LOCK_AT, the wrapper creates the lock file of
    # the index of the checkout that the command runs in, and it removes
    # the file after the command ends. git then fails on the lock file.
    # The wrapper does so for the first LOCK_TIMES such commands, and it
    # counts each such command in the file that LOCK_COUNT names.
    WRAPPER = (
        "#!/bin/sh\n"
        'case "$*" in\n'
        '"$LOCK_AT"*)\n'
        '  n=$(cat "$LOCK_COUNT" 2>/dev/null || echo 0)\n'
        '  echo $((n + 1)) >"$LOCK_COUNT"\n'
        '  if [ "$n" -lt "$LOCK_TIMES" ]; then\n'
        '    lock=$("$REAL_GIT" rev-parse --path-format=absolute \\\n'
        "      --git-path index.lock)\n"
        '    touch "$lock"\n'
        '    "$REAL_GIT" "$@"\n'
        "    rc=$?\n"
        '    rm -f "$lock"\n'
        "    exit $rc\n"
        "  fi\n"
        "  ;;\n"
        "esac\n"
        'exec "$REAL_GIT" "$@"\n'
    )
    # More failed commands than a landing runs in LOCK_WAIT seconds.
    STAYS = 1000

    def lock_git(self, tmp, env, at, times):
        """Put the git wrapper of WRAPPER on the PATH of the environment.

        The at argument opens the arguments of each git command that
        finds the lock file, and the times argument says how many of
        those commands find it. Return the file that counts them.
        """
        wrapper = Path(tmp, "wrapper")
        wrapper.mkdir()
        (wrapper / "git").write_text(self.WRAPPER)
        (wrapper / "git").chmod(0o755)
        count = Path(tmp, "lock-count")
        env.update(
            REAL_GIT=shutil.which("git", path=env["PATH"]),
            LOCK_AT=at,
            LOCK_TIMES=str(times),
            LOCK_COUNT=str(count),
            PATH=f"{wrapper}{os.pathsep}{env['PATH']}",
        )
        return count

    def start_locked(self, tmp, at, times, hook="exit 0", moved=False):
        """Start a task whose landing finds a lock file, as lock_git says.

        With moved, the base branch holds a commit that the task branch
        lacks, so the landing merges the base branch into the worktree.
        Return the repository, the environment, and the count file.
        """
        repo, env = self.start_task(tmp, hook=hook)
        if moved:
            empty_commit(repo, env, "moved")
        return repo, env, self.lock_git(tmp, env, at, times)

    def test_lock_file_that_goes_lets_landing_run_on(self):
        # name: (the git command that finds the lock file, the hook, the
        # result)
        cases = {
            "the merge into the worktree": ("merge --no-verify", "exit 0", "OK"),
            "the squash": ("merge --squash", "exit 0", "OK"),
            "the write-tree": ("write-tree", "exit 0", "OK"),
            "the commit": ("commit -F", "exit 0", "OK"),
            "the restore after a failed commit": (
                "reset -q --hard",
                "exit 1",
                "COMMITFAIL",
            ),
        }
        for name, (at, hook, result) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, count = self.start_locked(
                    tmp, at, 2, hook=hook, moved=at.startswith("merge --no-verify")
                )
                status, lines = self.land(repo, env, timeout=60)
                # The command failed on the lock file two times, and it
                # passed the third time.
                self.assertEqual(count.read_text().strip(), "3", lines)
                self.assertTrue(lines[-1].startswith(f"RESULT {REF} {result}"), lines)
                self.assertEqual(git("status", "--porcelain", cwd=repo, env=env), "")
                if result == "OK":
                    self.assertEqual(status, 0, lines)
                    self.assertEqual(
                        git("log", "-1", "--format=%s", cwd=repo, env=env),
                        self.SUBJECT,
                    )

    def test_lock_file_that_stays_ends_landing_with_locked(self):
        repo_lock = ".git/index.lock"
        # The worktree of the task lies in the work clone, which is a bare
        # repository, so its lock file lies in the work clone.
        wt_lock = f"worktrees/t-{REF}/index.lock"
        # name: (the git command that finds the lock file, the hook, the
        # lock file relative to the main checkout or, for the worktree, to
        # the work clone, whether the main checkout keeps the changes of
        # the task)
        cases = {
            "the merge into the worktree": (
                "merge --no-verify",
                "exit 0",
                wt_lock,
                False,
            ),
            "the squash": ("merge --squash", "exit 0", repo_lock, False),
            # The squash staged the task, so the landing restores the main
            # checkout before it ends.
            "the write-tree": ("write-tree", "exit 0", repo_lock, False),
            "the commit": ("commit -F", "exit 0", repo_lock, False),
            "the restore after a failed commit": (
                "reset -q --hard",
                "exit 1",
                repo_lock,
                True,
            ),
        }
        for name, (at, hook, path, kept) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                moved = at.startswith("merge --no-verify")
                repo, env, count = self.start_locked(
                    tmp, at, self.STAYS, hook=hook, moved=moved
                )
                base = git("rev-parse", "main", cwd=repo, env=env)
                status, lines = self.land(repo, env, timeout=60)
                self.assertEqual(status, 2, lines)
                self.assertEqual(lines[-1], f"RESULT {REF} LOCKED")
                # The landing ran the command more than one time.
                self.assertGreater(int(count.read_text()), 1, lines)
                self.assertNotIn("CONFLICT", "\n".join(lines))
                lock = Path(work_clone(repo) if path == wt_lock else repo, path)
                self.assertFalse(lock.exists())
                action = self.action(lines)
                self.assertTrue(
                    action.startswith(
                        f"Another git process held the lock file {lock} for more"
                        f" than {LOCK_WAIT}s, so the landing stopped. The lock"
                        " file does not show that the task must change, so do not"
                        " sync the task."
                    ),
                    action,
                )
                self.assertTrue(action.endswith(" Then land again."), action)
                self.assertEqual(git("rev-parse", "main", cwd=repo, env=env), base)
                self.assertEqual(self.task_states(tmp), {REF: "approved"})
                restore = (
                    f"The landing did not restore the main checkout {repo}, so"
                    " repair it before the next landing."
                )
                porcelain = git("status", "--porcelain", cwd=repo, env=env)
                if kept:
                    self.assertIn(restore, action)
                    self.assertIn(
                        "the landing did not restore the main checkout, which still"
                        f" holds the changes of task/{REF}:",
                        lines,
                    )
                    self.assertNotEqual(porcelain, "")
                    continue
                self.assertNotIn(restore, action)
                self.assertEqual(porcelain, "")
                # The task lands after git deletes the lock file.
                env["LOCK_TIMES"] = "0"
                self.assert_landed(repo, env, self.land(repo, env, timeout=60))

    def test_commit_hook_that_names_lock_file_does_not_run_again(self):
        # git commit takes the lock file before it runs a hook. So a lock
        # file that the output of a hook names is not the lock file of the
        # commit, and the commit does not run again.
        error = "fatal: Unable to create '/x/.git/index.lock': File exists."
        hook = f'echo "{error}"; echo ran >>"$RAN"; exit 1'
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, hook=hook)
            landing = self.land(repo, env, timeout=60)
            self.assert_failed(repo, env, landing, "COMMITFAIL")
            self.assertEqual(Path(env["RAN"]).read_text(), "ran\n")

    def test_failed_commit_keeps_empty_directory_that_git_clean_cannot_remove(self):
        # The sandbox of a Claude Code session protects an empty directory
        # of the main checkout, such as .claude/.cc-writes. git clean then
        # fails on it, and git status does not list it. The restore after
        # a failed commit still counts as done, and the landing ends with
        # its ACTION line and its RESULT line.
        if os.geteuid() == 0:
            self.skipTest("root removes a directory that it cannot write")
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, hook="exit 1")
            stuck = Path(repo, "kept", "empty")
            stuck.mkdir(parents=True)
            stuck.parent.chmod(0o555)
            try:
                landing = self.land(repo, env, timeout=60)
            finally:
                stuck.parent.chmod(0o755)
            self.assert_failed(repo, env, landing, "COMMITFAIL")
            self.assertTrue(stuck.is_dir())
            refs = git("for-each-ref", "refs/ultraclose", cwd=repo, env=env)
            self.assertEqual(refs, "")

    def test_held_lock_reads_lock_file_of_git_error(self):
        script = load_script()
        self.assertEqual(script.LOCK_WAIT, LOCK_WAIT)
        error = (
            "fatal: Unable to create '/r/.git/index.lock': File exists.\n\n"
            "Another git process seems to be running in this repository"
        )
        self.assertEqual(script.held_lock(error), "/r/.git/index.lock")
        self.assertEqual(script.held_lock(error, first=True), "/r/.git/index.lock")
        later = f"hook output\n{error}"
        self.assertEqual(script.held_lock(later), "/r/.git/index.lock")
        self.assertEqual(script.held_lock(later, first=True), "")
        self.assertEqual(script.held_lock("error: Merge conflict in a.txt"), "")


class LandableTest(LandCase):
    """The land command takes only an inflight task or an approved task.

    A landing sets its task to approved. An approved task keeps its file
    locks and keeps the run from its end. So the command refuses a task
    in each other state before it changes the run. It checks the state a
    second time after it takes the landing lock, because another landing
    can land the task while the command waits for the lock.
    PullRequestTest covers the proposed task.
    """

    # The text of each action that the error of a refusal can name. Each
    # error names one of them.
    ACTIONS = (
        "next command",
        "args command",
        "does not need a landing or a relaunch",
    )

    def actions(self, message):
        """Return each text of ACTIONS that the error message holds."""
        return [action for action in self.ACTIONS if action in message]

    def refusal(self, tmp, repo, env, ref, *flags):
        """Land a task that the land command refuses, and return the error.

        The flags go to the land command. The refusal prints no RESULT
        line. It leaves the state of the run and the base branch as they
        are.
        """
        run = Path(tmp, "run")
        before = state_of(run), git("rev-parse", "HEAD", cwd=repo, env=env)
        p = subprocess.run(
            [sys.executable, str(SCRIPT), "land", ref, *flags],
            cwd=repo,
            env=env,
            check=False,
            capture_output=True,
            text=True,
        )
        self.assertEqual((p.returncode, p.stdout), (1, ""), p.stderr)
        after = state_of(run), git("rev-parse", "HEAD", cwd=repo, env=env)
        self.assertEqual(after, before)
        self.assertEqual(git("status", "--porcelain", cwd=repo, env=env), "")
        return p.stderr

    def test_second_landing_leaves_task_landed(self):
        # The first landing set the task to landed, so a second landing
        # has no change to land.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            self.assert_landed(repo, env, self.land(repo, env))
            message = self.refusal(tmp, repo, env, REF)
            self.assertIn(f"{REF} is landed", message)
            self.assertIn("only an inflight task or an approved task", message)
            # A relaunch with the args command reopens the task, so the
            # error does not name the args command.
            self.assertNotIn("args command", message)
            self.assertEqual(
                self.actions(message), ["does not need a landing or a relaunch"]
            )
            # The run still counts its task as landed, and it has ended.
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn(ENDED, lines)
            self.assertFalse([line for line in lines if line.startswith("approved ")])
            self.assertEqual(self.task_states(tmp), {REF: "landed"})

    def test_landing_that_waited_for_lock_leaves_task_landed(self):
        # The second landing passes the state check before it waits for
        # the landing lock. The first landing lands the task during the
        # wait, and it removes the worktree.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--check", self.HOLD)
            first, second = self.land_twice(tmp, repo, env)
            status, output, _ = first
            self.assert_landed(repo, env, (status, output.splitlines()))
            # The second landing prints the error of a landing that starts
            # after the first one ends. It prints no RESULT line, and it
            # does not run next.
            status, output, message = second
            self.assertEqual((status, output), (1, ""), message)
            self.assertIn(f"{REF} is landed", message)
            self.assertEqual(
                self.actions(message), ["does not need a landing or a relaunch"]
            )
            log = git("log", "--format=%s", cwd=repo, env=env)
            self.assertEqual(log.splitlines(), [self.SUBJECT, "init"])
            self.assertEqual(git("status", "--porcelain", cwd=repo, env=env), "")
            self.assertEqual(self.task_states(tmp), {REF: "landed"})
            self.assertIn(ENDED, ultraclose("status", cwd=repo, env=env).splitlines())

    def test_task_without_change_to_land_takes_no_landing(self):
        # The run holds the task of start_task and a second task, which
        # waits for that task. name: (the task, its state, whether the
        # worktree of the task holds a file that git does not track, the
        # action that the error names)
        cases = {
            "a pending task": (self.OTHER, "pending", False, "next command"),
            "a noted task": (REF, "noted", False, "args command"),
            "a noted task that keeps its worktree": (
                REF,
                "noted",
                True,
                "args command",
            ),
            "a closed task": (
                REF,
                "closed",
                False,
                "does not need a landing or a relaunch",
            ),
        }
        for name, (ref, task_state, kept, action) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                self.add_other(tmp, repo, env, after=[REF])
                wt = task_worktree(repo)
                if kept:
                    Path(wt, "probe.txt").write_text("probe\n")
                if ref == REF:
                    ultraclose(*set_args(REF, task_state), cwd=repo, env=env)
                    self.assertEqual(wt.exists(), kept)
                self.assertEqual(self.task_states(tmp)[ref], task_state)
                message = self.refusal(tmp, repo, env, ref, "--next")
                self.assertIn(f"{ref} is {task_state}", message)
                self.assertEqual(self.actions(message), [action])
                # The refused landing did not run next. The second task
                # can start after the run closes the first task, and the
                # next command then starts it.
                started = [self.OTHER] if task_state == "closed" else []
                self.assertEqual(self.next_refs(repo, env), started)

    def test_approved_task_takes_another_landing(self):
        # The check fails one time, so the first landing leaves the task
        # approved.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(
                tmp, "--check", 'test -e "$RAN" || { touch "$RAN"; exit 1; }'
            )
            self.assert_failed(repo, env, self.land(repo, env), "CHECKFAIL")
            self.assertEqual(self.task_states(tmp), {REF: "approved"})
            self.assert_landed(repo, env, self.land(repo, env))
            self.assertEqual(self.task_states(tmp), {REF: "landed"})


# A branch that a run lands on in place of main.
RELEASE = "release/v1"
# The branch that a landing names for the pull request of the task of
# LandCase.start_task. The name comes from LandCase.SUBJECT.
HEAD = "feat/add-a-file"
# The address of a pull request.
URL = "https://github.com/example/app/pull/7"
# What the merged command prints when the base branch main lacks the
# change of the task of LandCase.start_task.
LACKS = f"main lacks the change of {REF}"
# What status prints after "target: " for a run whose landings propose
# pull requests. The format arguments are the target and the base branch.
PR_TARGET = "{}, with a pull request against {} for each task"


def branches(repo, env):
    """The local branches of a repository."""
    names = "--format=%(refname:lstrip=2)"
    return git("for-each-ref", names, "refs/heads", cwd=repo, env=env).splitlines()


def branch_heads(repo, env):
    """The commit of each local branch of a repository, by the name of the branch."""
    return {b: git("rev-parse", b, cwd=repo, env=env) for b in branches(repo, env)}


class TargetTest(LandCase):
    """The target of a run names where its tasks land.

    A branch makes each landing commit on that branch in the main
    checkout, so init takes only a branch that the main checkout has
    checked out. The target pr makes each landing propose a pull request
    against the base branch, which the main checkout need not have
    checked out.
    """

    def test_init_records_target(self):
        # name: (the branch that the main checkout has checked out, the
        # init flags, the target, the base branch, what status prints
        # about the target)
        cases = {
            "the default": ("main", [], "main", "main", "main"),
            "a branch": (RELEASE, ["--target", RELEASE], RELEASE, RELEASE, RELEASE),
            "pull requests": (
                "main",
                ["--target", "pr"],
                "pr",
                "main",
                PR_TARGET.format("pr", "main"),
            ),
            "pull requests while the main checkout has another branch": (
                RELEASE,
                ["--target", "pr"],
                "pr",
                "main",
                PR_TARGET.format("pr", "main"),
            ),
            "pull requests against a branch": (
                "main",
                ["--target", f"pr:{RELEASE}"],
                f"pr:{RELEASE}",
                RELEASE,
                PR_TARGET.format(f"pr:{RELEASE}", RELEASE),
            ),
        }
        for name, (checkout, flags, target, base, text) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = launchable_repo(tmp)
                git("branch", RELEASE, cwd=repo, env=env)
                git("switch", "-q", checkout, cwd=repo, env=env)
                run = Path(tmp, "run").resolve()
                out = ultraclose("init", "--run", str(run), *flags, cwd=repo, env=env)
                self.assertIn(f" target={target} base={base} ", out)
                config = state_of(run)["config"]
                self.assertEqual((config["target"], config["base"]), (target, base))
                self.assertEqual(status_values(repo, env, "target"), [text])

    def test_init_refuses_target_that_run_cannot_land_on(self):
        # name: (the branch that the main checkout has checked out, or
        # None for a detached HEAD, the init flags, the texts of the
        # refusal)
        cases = {
            "the default while the main checkout has another branch": (
                "trunk",
                [],
                ["the branch main", "has trunk checked out", "--target"],
            ),
            "a branch that the main checkout has not checked out": (
                "trunk",
                ["--target", RELEASE],
                [f"the branch {RELEASE}", "has trunk checked out", "--target"],
            ),
            "a detached HEAD": (
                None,
                ["--target", RELEASE],
                [f"the branch {RELEASE}", "has a detached HEAD"],
            ),
            "pull requests against a branch that the repository lacks": (
                "trunk",
                ["--target", "pr"],
                ["the repository has no branch main", "--target pr:BRANCH"],
            ),
            "pull requests against a branch without a name": (
                "trunk",
                ["--target", "pr:"],
                ["give a branch, pr, or pr:BRANCH in place of 'pr:'"],
            ),
            "a target without a name": (
                "trunk",
                ["--target", ""],
                ["give a branch, pr, or pr:BRANCH in place of ''"],
            ),
        }
        for name, (checkout, flags, texts) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                # The repository has the branches trunk and RELEASE, and
                # no branch main.
                repo, env = launchable_repo(tmp)
                git("branch", "-m", "main", "trunk", cwd=repo, env=env)
                git("branch", RELEASE, cwd=repo, env=env)
                if not checkout:
                    git("switch", "-q", "--detach", cwd=repo, env=env)
                run = Path(tmp, "run")
                message = refused("init", "--run", str(run), *flags, cwd=repo, env=env)
                for text in texts:
                    self.assertIn(text, message)
                self.assertFalse(run.exists())
                self.assertIn("no run found", refused("status", cwd=repo, env=env))

    def test_help_names_targets(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = new_repo(tmp)
            text = " ".join(ultraclose("init", "--help", cwd=repo, env=env).split())
            self.assertIn("--target TARGET", text)
            self.assertIn("which the main checkout must have checked out", text)
            self.assertIn("pr:BRANCH as a pull request against BRANCH", text)
            self.assertIn("The default is main", text)

    def test_state_without_target_key(self):
        # A run can continue from a state file that init wrote without
        # the target key. Each landing of that run commits on the base
        # branch.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            run = Path(tmp, "run")
            st = state_of(run)
            del st["config"]["target"]
            (run / "state.json").write_text(json.dumps(st))
            self.assertEqual(status_values(repo, env, "target"), ["main"])
            self.assert_landed(repo, env, self.land(repo, env))

    def test_lands_on_branch_target(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", RELEASE, checkout=RELEASE)
            main = git("rev-parse", "main", cwd=repo, env=env)
            # The task branch starts from the target, which holds a commit
            # that main lacks. The work clone holds only the target, so the
            # range names the commit of main.
            clone = work_clone(repo)
            ahead = git("log", "--format=%s", f"{main}..task/{REF}", cwd=clone, env=env)
            self.assertEqual(ahead.splitlines(), ["wip", "branch"])
            self.add_other(tmp, repo, env, after=[REF])
            status, lines = self.land(repo, env, "--next")
            self.assertEqual(status, 0, lines)
            # The landing commits on the target and does not change main.
            landed = git("log", "--format=%s", RELEASE, cwd=repo, env=env)
            self.assertEqual(landed.splitlines(), [self.SUBJECT, "branch", "init"])
            self.assertEqual(git("rev-parse", "main", cwd=repo, env=env), main)
            # The next task starts from the target as well, and its input
            # names the target as the base branch.
            [launch] = json.loads("\n".join(self.after_result(lines)))
            self.assertEqual((launch["base"], launch["pr"]), (RELEASE, False))
            self.assertEqual(launch["task"]["branch"], f"task/{self.OTHER}")
            self.assertEqual(
                git("rev-parse", "HEAD", cwd=launch["task"]["wt"], env=env),
                git("rev-parse", RELEASE, cwd=repo, env=env),
            )

    def test_landing_fails_while_main_checkout_has_another_branch(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", RELEASE, checkout=RELEASE)
            release = git("rev-parse", RELEASE, cwd=repo, env=env)
            git("switch", "-q", "main", cwd=repo, env=env)
            landing = self.land(repo, env)
            self.assert_failed(repo, env, landing, "NOTBASE")
            self.assertIn(f"the main checkout is not on {RELEASE}", landing[1])
            self.assertEqual(git("rev-parse", RELEASE, cwd=repo, env=env), release)

    def test_init_takes_clean_main_checkout_for_branch_target(self):
        # Every landing on a branch commits in the main checkout, and it
        # fails while the main checkout holds a change. A landing that
        # proposes a pull request leaves the main checkout alone.
        # name: (the init flags, the file that the main checkout holds,
        # whether init refuses the run)
        cases = {
            "a file that git does not track": ([], "untracked.txt", True),
            "pull requests": (["--target", "pr"], "untracked.txt", False),
        }
        for name, (flags, file, refuses) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = launchable_repo(tmp)
                Path(repo, file).write_text("f\n")
                self.assertNotEqual(git("status", "--porcelain", cwd=repo, env=env), "")
                run = Path(tmp, "run").resolve()
                init = ("init", "--run", str(run), *flags)
                if refuses:
                    message = refused(*init, cwd=repo, env=env)
                    self.assertIn(
                        "the main checkout holds uncommitted changes", message
                    )
                    self.assertIn("the result DIRTY", message)
                    self.assertIn(f"?? {file}", message.splitlines())
                    self.assertFalse(run.exists())
                    self.assertIn("no run found", refused("status", cwd=repo, env=env))
                    Path(repo, file).unlink()
                out = ultraclose(*init, cwd=repo, env=env)
                self.assertIn(f"run={run} ", out)

    def test_init_compares_base_branch_of_pull_requests_with_its_upstream(self):
        def follow(repo, env):
            """Make main follow the branch main of a remote, which holds
            each commit of main."""
            url = "https://example.invalid/app.git"
            git("remote", "add", "origin", url, cwd=repo, env=env)
            git("update-ref", "refs/remotes/origin/main", "main", cwd=repo, env=env)
            git("config", "branch.main.remote", "origin", cwd=repo, env=env)
            git("config", "branch.main.merge", "refs/heads/main", cwd=repo, env=env)

        unchecked = "init did not compare main with a remote branch"
        # Each task branch starts from the local base branch, so each
        # pull request carries the commits of that branch that the remote
        # lacks.
        # name: (whether main follows a remote branch, the commits that
        # main gains after that, the init flags, whether init refuses the
        # run)
        cases = {
            "the remote holds each commit": (True, 0, ["--target", "pr"], False),
            "the remote lacks a commit": (True, 1, ["--target", "pr"], True),
            "the remote lacks two commits": (True, 2, ["--target", "pr:main"], True),
            "a base branch that follows no remote branch": (
                False,
                1,
                ["--target", "pr"],
                False,
            ),
            # A landing on a branch pushes nothing.
            "a branch target": (True, 1, [], False),
        }
        for name, (follows, commits, flags, refuses) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = launchable_repo(tmp)
                if follows:
                    follow(repo, env)
                for n in range(commits):
                    empty_commit(repo, env, f"local {n}")
                run = Path(tmp, "run").resolve()
                init = ("init", "--run", str(run), *flags)
                if refuses:
                    message = refused(*init, cwd=repo, env=env)
                    count = "1 commit" if commits == 1 else f"{commits} commits"
                    self.assertIn(
                        f"That branch holds {count} that its upstream branch"
                        " origin/main lacks",
                        message,
                    )
                    # The refusal lists each commit, newest first.
                    listed = [
                        line.split(" ", 1)[1] for line in message.splitlines()[1:-1]
                    ]
                    self.assertEqual(
                        listed, [f"local {n}" for n in reversed(range(commits))]
                    )
                    self.assertIn("Push main, or fetch origin/main", message)
                    self.assertFalse(run.exists())
                    # The remote gains the commits, such as with a push.
                    ref = "refs/remotes/origin/main"
                    git("update-ref", ref, "main", cwd=repo, env=env)
                out = ultraclose(*init, cwd=repo, env=env)
                self.assertIn(f"run={run} ", out)
                self.assertEqual(unchecked in out, not follows)


class PullRequestTest(LandCase):
    """A run with the target pr proposes each task as a pull request.

    A landing of such a run runs the check and names the branch of the
    pull request. It records no commit on the base branch, and it leaves
    the main checkout alone. It also proposes its task when git then does
    not remove the worktree. The proposed task waits for its pull request
    to merge, and the merged command lands it.
    """

    # The line that a landing prints last when it proposes the task of
    # start_task.
    RESULT = f"RESULT {REF} PR head={HEAD} base=main"

    def propose(self, tmp, *flags):
        """Start a run with the target pr, and land its task.

        The flags go to init. Return the repository and the environment.
        """
        repo, env = self.start_task(tmp, "--target", "pr", *flags)
        status, lines = self.land(repo, env)
        self.assertEqual((status, lines[-1]), (0, self.RESULT), lines)
        return repo, env

    def assert_proposed(self, landing, result=None):
        """The landing printed only its ACTION line and the result.

        A landing without a check prints no TIMES line. The result
        defaults to RESULT.
        """
        status, lines = landing
        self.assertEqual((status, lines[1:]), (0, [result or self.RESULT]), lines)
        self.assertRegex(lines[0], "^ACTION ")

    def task(self, tmp):
        """The task of start_task, as the state of the run holds it."""
        return state_of(Path(tmp, "run"))["tasks"][REF]

    def worktree(self, repo):
        """The worktree of the task of start_task."""
        return task_worktree(repo)

    def commit(self, cwd, env, file, text="b\n"):
        """Record one commit that writes the text to the file."""
        Path(cwd, file).write_text(text)
        git("add", "-A", cwd=cwd, env=env)
        git("commit", "-q", "--no-verify", "-m", f"write {file}", cwd=cwd, env=env)

    def merge(self, repo, env, how="squash"):
        """Bring the branch of the pull request into main, as the remote does.

        The how argument names the kind of the merge: squash for one
        squashed commit, merge for a merge commit, rebase for a copy of
        each commit of the branch, or ff for a fast-forward of main to the
        branch. The main checkout has main checked out. The branch lives in
        the work clone, so the main checkout fetches it first.
        """
        tip = fetched(repo, env, HEAD)
        if how == "squash":
            git("merge", "-q", "--squash", tip, cwd=repo, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=repo, env=env)
        elif how == "ff":
            git("merge", "-q", "--ff-only", tip, cwd=repo, env=env)
        elif how == "merge":
            merge = ("merge", "-q", "--no-verify", "--no-ff", "--no-edit")
            git(*merge, tip, cwd=repo, env=env)
        else:
            git("cherry-pick", f"main..{tip}", cwd=repo, env=env)

    def test_landing_proposes_pull_request(self):
        # The commit hook of the repository fails, so a landing that
        # commits fails as well.
        # name: the branch that the main checkout has checked out in
        # place of main, beside a file that git does not track
        cases = {"the main checkout on the base branch": None, "another branch": "work"}
        for name, checkout in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(
                    tmp, "--target", "pr", hook="exit 1", checkout=checkout
                )
                if checkout:
                    Path(repo, "untracked.txt").write_text("u\n")
                clone = work_clone(repo)
                checkout, before = branch_heads(repo, env), branch_heads(clone, env)
                change = before.pop(f"task/{REF}")
                self.assert_proposed(self.land(repo, env))
                # The base branch did not move, so the landing commits on
                # no branch, and the main checkout keeps its branches. The
                # landing renames the task branch in the work clone, which
                # starts from the base branch.
                self.assertEqual(branch_heads(repo, env), checkout)
                self.assertEqual(branch_heads(clone, env), {**before, HEAD: change})
                ahead = git("log", "--format=%s", f"main..{HEAD}", cwd=clone, env=env)
                self.assertEqual(ahead, "wip")
                self.assertFalse(self.worktree(repo).exists())
                # The task waits as proposed, and it remains open in aven.
                task = self.task(tmp)
                self.assertEqual((task["state"], task["branch"]), ("proposed", HEAD))
                self.assertEqual(aven_edits(env), [f"{REF} --status active"])
                lines = ultraclose("status", cwd=repo, env=env).splitlines()
                waits = f"waits for the push of {HEAD} and its pull request"
                self.assertIn(f"proposed {REF} {waits} | t", lines)
                self.assertNotIn(ENDED, lines)

    def test_landing_runs_check(self):
        # name: (the check, the exit status, the result, the state of the
        # task, the branch of the task)
        cases = {
            "a check that passes": (self.RECORD, 0, self.RESULT, "proposed", HEAD),
            "a check that fails": (
                "exit 1",
                2,
                f"RESULT {REF} CHECKFAIL",
                "approved",
                f"task/{REF}",
            ),
        }
        for name, (check, status, result, task_state, branch) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, "--target", "pr", "--check", check)
                landing = self.land(repo, env)
                self.assertEqual((landing[0], landing[1][-1]), (status, result))
                self.assertRegex(landing[1][-3], r"^TIMES check=\S+$")
                self.assertEqual(self.task(tmp)["state"], task_state)
                self.assertIn(branch, branches(work_clone(repo), env))
                # A failed landing keeps the worktree for the next one.
                self.assertEqual(self.worktree(repo).exists(), status == 2)
                # The medians count a landing that proposed its task.
                lines = ultraclose("status", cwd=repo, env=env).splitlines()
                medians = [x for x in lines if x.startswith("median landing: check=")]
                self.assertEqual(len(medians), 1 if status == 0 else 0)

    def test_branch_name_follows_commit_message(self):
        long = "fix: keep the summary and the notes of a relaunched task in its file\n"
        # name: (the commit message, the refs that the repository holds,
        # the name of the branch). The work clone holds each local branch,
        # and the main checkout holds each remote branch, which a fetch
        # there creates.
        cases = {
            "a type and a scope": (
                "fix(mcp): retry a timeout\n\nThe body.\n",
                [],
                "fix/retry-a-timeout",
            ),
            "a breaking change": (
                "feat!: drop the v1 API\n",
                [],
                "feat/drop-the-v1-api",
            ),
            "a subject without a type": ("Add a file\n", [], "feat/add-a-file"),
            "a type that opens no branch name": (
                "deps: bump the parser\n",
                [],
                "feat/deps-bump-the-parser",
            ),
            "a subject of more than 50 characters": (
                long,
                [],
                "fix/keep-the-summary-and-the-notes-of-a-relaunched",
            ),
            "a subject without a word": ("fix: ...\n", [], "fix/change"),
            "a blank line before the subject": ("\nfix: retry\n", [], "fix/retry"),
            "a branch with the name": (
                self.SUBJECT,
                [f"refs/heads/{HEAD}"],
                f"{HEAD}-2",
            ),
            "two branches with the name and the next name": (
                self.SUBJECT,
                [f"refs/heads/{HEAD}", f"refs/heads/{HEAD}-2"],
                f"{HEAD}-3",
            ),
            "a remote branch with the name": (
                self.SUBJECT,
                [f"refs/remotes/origin/{HEAD}"],
                f"{HEAD}-2",
            ),
            "a branch below the name": (
                self.SUBJECT,
                [f"refs/heads/{HEAD}/part"],
                f"{HEAD}-2",
            ),
        }
        for name, (message, held, branch) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, "--target", "pr")
                Path(tmp, "run", "tasks", REF, "msg.txt").write_text(message)
                clone = work_clone(repo)
                for ref in held:
                    at = repo if ref.startswith("refs/remotes/") else clone
                    git("update-ref", ref, "main", cwd=at, env=env)
                self.assert_proposed(
                    self.land(repo, env), f"RESULT {REF} PR head={branch} base=main"
                )
                self.assertIn(branch, branches(clone, env))
                self.assertEqual(self.task(tmp)["branch"], branch)

    def test_branch_named_after_type_blocks_landing(self):
        # Git keeps no branch below the name of another branch, so a
        # branch named feat blocks every name that starts with feat/. The
        # work clone holds the local branch, and the main checkout holds
        # the remote branch.
        for held in ("refs/heads/feat", "refs/remotes/origin/feat"):
            with self.subTest(held), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(
                    tmp, "--target", "pr", "--check", self.RECORD
                )
                clone = work_clone(repo)
                at = repo if held.startswith("refs/remotes/") else clone
                git("update-ref", held, "main", cwd=at, env=env)
                landing = self.land(repo, env)
                self.assert_failed(repo, env, landing, "BRANCHTAKEN")
                self.assertIn(
                    "a local branch or a remote branch has the name feat",
                    landing[1][0],
                )
                self.assertIn(f"So feat blocks the branch {HEAD}", landing[1][0])
                self.assertEqual(
                    self.action(landing[1]),
                    "Ask the user whether to rename or delete the branch feat, and"
                    " land again after the user does.",
                )
                # The landing stops before the check, and the task keeps
                # its branch and its worktree for the next landing.
                self.assertFalse(Path(env["RAN"]).exists())
                self.assertEqual(self.task(tmp)["state"], "approved")
                self.assertIn(f"task/{REF}", branches(clone, env))
                self.assertTrue(self.worktree(repo).exists())
                git("update-ref", "-d", held, cwd=at, env=env)
                status, lines = self.land(repo, env)
                self.assertEqual((status, lines[-1]), (0, self.RESULT), lines)

    def test_branch_taken_during_check(self):
        # The first check creates a branch with the name of the pull
        # request branch.
        take = f'test -e "$RAN" || {{ touch "$RAN"; git branch {HEAD}; }}'
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr", "--check", take)
            landing = self.land(repo, env)
            self.assert_failed(repo, env, landing, "BRANCHTAKEN")
            self.assertIn(f"a branch named '{HEAD}' already exists", landing[1][0])
            self.assertEqual(
                self.action(landing[1]),
                "Another command created a branch with the name of the pull"
                " request branch during the check. Land again, and the next"
                " landing names a free branch.",
            )
            self.assertEqual(self.task(tmp)["state"], "approved")
            self.assertNotIn("branch", self.task(tmp))
            self.assertIn(f"task/{REF}", branches(work_clone(repo), env))
            self.assertTrue(self.worktree(repo).exists())
            # The next landing names a free branch.
            status, lines = self.land(repo, env)
            result = f"RESULT {REF} PR head={HEAD}-2 base=main"
            self.assertEqual((status, lines[-1]), (0, result), lines)

    def test_landing_merges_base_branch(self):
        # The base branch gains a commit after the task starts.
        # name: (the file that the commit writes, the exit status, the
        # result)
        cases = {
            "another file": ("b.txt", 0, self.RESULT),
            "the file of the task": (self.FILE, 2, f"RESULT {REF} CONFLICT"),
        }
        for name, (file, status, result) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, "--target", "pr")
                self.commit(repo, env, file)
                main = git("rev-parse", "main", cwd=repo, env=env)
                landing = self.land(repo, env)
                self.assertEqual((landing[0], landing[1][-1]), (status, result))
                self.assertEqual(git("rev-parse", "main", cwd=repo, env=env), main)
                if status:
                    # The output names the file with the conflict.
                    self.assertIn(self.FILE, landing[1])
                    self.assertEqual(self.task(tmp)["state"], "approved")
                    self.assertIn(f"task/{REF}", branches(work_clone(repo), env))
                else:
                    # The branch of the pull request holds the base branch.
                    # The message of the merge commit does not name the
                    # task branch, whose name holds the task ref.
                    clone = work_clone(repo)
                    git("merge-base", "--is-ancestor", "main", HEAD, cwd=clone, env=env)
                    merge = git("log", "-1", "--format=%B", HEAD, cwd=clone, env=env)
                    self.assertEqual(merge, "Merge branch 'main'")

    def test_task_ref_in_commit_message(self):
        # The task branch holds a commit whose message names the task.
        # name: (the init flags, the result)
        cases = {
            "a pull request publishes the commit": (["--target", "pr"], "LOGHASREF"),
            "a squashed commit drops the message": ([], "OK"),
        }
        for name, (flags, result) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, *flags, "--check", self.RECORD)
                wt = self.worktree(repo)
                commit = ("commit", "-q", "--no-verify", "--allow-empty")
                git(*commit, "-m", f"wip\n\nFor {REF}.", cwd=wt, env=env)
                named = git("log", "-1", "--format=%h %s", cwd=wt, env=env)
                landing = self.land(repo, env)
                if result == "OK":
                    self.assert_landed(repo, env, landing)
                    continue
                # The landing names the commit, and it stops before the
                # check.
                self.assert_failed(repo, env, landing, result)
                self.assertEqual(self.detail(landing[1]), [named])
                msg = Path(tmp, "run", "tasks", REF, "msg.txt").resolve()
                command = (
                    f"cd {shlex.quote(str(wt))} && git reset --soft"
                    ' "$(git merge-base main HEAD)" && git commit -q --no-verify'
                    f" -F {shlex.quote(str(msg))}"
                )
                self.assertIn(f"{command}. Then land again.", self.action(landing[1]))
                self.assertFalse(Path(env["RAN"]).exists())
                self.assertEqual(self.task(tmp)["state"], "approved")
                # The command of the action puts one commit in place of the
                # commits of the branch, and that commit takes the message
                # of the task.
                message = f"{self.SUBJECT}\n\nAdd a file to the repository."
                msg.write_text(message + "\n")
                subprocess.run(["sh", "-c", command], cwd=tmp, env=env, check=True)
                status, lines = self.land(repo, env)
                self.assertEqual((status, lines[-1]), (0, self.RESULT), lines)
                # The pull request shows that message.
                clone = work_clone(repo)
                log = git("log", "--format=%B", f"main..{HEAD}", cwd=clone, env=env)
                self.assertEqual(log, message)

    def test_change_without_content_proposes_nothing(self):
        # The second commit of the task branch removes the file that the
        # first commit added.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr", "--check", self.RECORD)
            wt = self.worktree(repo)
            git("rm", "-q", self.FILE, cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "undo", cwd=wt, env=env)
            landing = self.land(repo, env)
            self.assert_failed(repo, env, landing, "EMPTY")
            # The landing stops before the check.
            self.assertFalse(Path(env["RAN"]).exists())
            self.assertEqual(self.task(tmp)["state"], "approved")
            self.assertIn(f"task/{REF}", branches(work_clone(repo), env))

    def test_next_starts_tasks_that_do_not_wait_for_merge(self):
        # name: (the init flags, the fields of the second task, whether
        # the second task starts after the landing)
        cases = {
            "a task that waits for the slot": (["--limit", "1"], {}, True),
            "a task that waits for a file of the proposed task": (
                [],
                {"files": [self.FILE]},
                False,
            ),
            "a task that waits for the proposed task": ([], {"after": [REF]}, False),
        }
        for name, (flags, row, starts) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, "--target", "pr", *flags)
                self.add_other(tmp, repo, env, **row)
                self.assertEqual(self.next_refs(repo, env), [])
                status, lines = self.land(repo, env, "--next")
                self.assertEqual((status, lines[1]), (0, self.RESULT), lines)
                # The list of Workflow inputs follows the RESULT line.
                started = json.loads("\n".join(lines[2:]))
                refs = [t["task"]["ref"] for t in started]
                self.assertEqual(refs, [self.OTHER] if starts else [])
                if starts:
                    continue
                # The second task waits until the pull request merges. It
                # then starts from the base branch, which holds the change.
                self.assertEqual(self.next_refs(repo, env), [])
                self.merge(repo, env)
                ultraclose("merged", REF, cwd=repo, env=env)
                [launch] = json.loads(ultraclose("next", cwd=repo, env=env))
                self.assertEqual(launch["task"]["ref"], self.OTHER)
                self.assertTrue(Path(launch["task"]["wt"], self.FILE).exists())

    def test_proposes_task_whose_worktree_git_does_not_remove(self):
        # git does not remove a locked worktree. The branch has the name
        # of the pull request by then, so the landing proposes the task.
        # The second task, which waits for the slot, can then start. The
        # path of the worktree holds a space, a quote, and a command
        # substitution, because the directory of the work clones does. The
        # landing and the merged command give the same git command for the
        # worktree, and a shell still removes the worktree with it.
        with tempfile.TemporaryDirectory() as top:
            tmp = Path(top, "a b'$(c)")
            tmp.mkdir()
            with runs_in(Path(tmp, "runs")):
                repo, env = self.start_task(tmp, "--target", "pr", "--limit", "1")
                self.add_other(tmp, repo, env)
                wt, clone = self.worktree(repo), work_clone(repo)
                git("worktree", "lock", wt, cwd=clone, env=env)
                status, lines = self.land(repo, env, "--next")
                # The failure status sends the caller to the report.
                self.assertEqual(status, 1, lines)
                # The report comes before the RESULT line. It names the git
                # command quoted for a shell, it holds the error of git, and it
                # says what the command left.
                reports, rest = self.failed_commands(lines)
                self.assertEqual(len(reports), 1, lines)
                [(command, error, left)] = reports
                self.assertEqual(
                    command, shlex.join(("git", "worktree", "remove", "--force", str(wt)))
                )
                self.assertIn("locked", error)
                self.assertEqual(
                    left,
                    "The landing proposed the task, but its worktree still exists."
                    f" {self.AGAIN}",
                )
                # The ACTION line gives the repair of the worktree first, and
                # it says that the merged command fails until git removes the
                # worktree. The list of Workflow inputs follows the RESULT
                # line.
                self.assertEqual(rest[1], self.RESULT)
                action = rest[0].removeprefix("ACTION ")
                self.assertTrue(
                    action.startswith(
                        kept_worktree(wt, clone)
                        + f"Until the worktree goes, ultraclose.py merged {REF} fails,"
                        f" because the worktree has the branch {HEAD} checked out, and"
                        " git deletes no such branch. Launch one Workflow per object"
                    ),
                    lines,
                )
                started = json.loads("\n".join(rest[2:]))
                self.assertEqual([t["task"]["ref"] for t in started], [self.OTHER])
                # The task waits as proposed on the branch of the pull
                # request, git kept the worktree, and the land command refuses
                # the proposed task.
                task = self.task(tmp)
                self.assertEqual((task["state"], task["branch"]), ("proposed", HEAD))
                self.assertTrue(wt.exists())
                self.assertIn(f"{REF} is proposed", refused("land", REF, cwd=repo, env=env))
                # After the merge, the worktree keeps the branch, so the merged
                # command changes nothing. Its error names the worktree of the
                # task and the command that removes it, quoted for a shell.
                self.merge(repo, env)
                before = self.task(tmp)
                message = refused("merged", REF, cwd=repo, env=env)
                self.assertIn(f"git cannot delete the branch {HEAD}", message)
                self.assertIn(f"did not remove its worktree {wt}", message)
                self.assertIn(f"Remove the worktree with {command} in the", message)
                self.assertNotIn("Check out another branch there", message)
                self.assertEqual(self.task(tmp), before)
                self.assertNotIn(f"{REF} --status done", aven_edits(env))
                # After the caller unlocks the worktree, the command of the
                # report removes it in a shell in the work clone. The merged
                # command can then delete the branch.
                git("worktree", "unlock", wt, cwd=clone, env=env)
                subprocess.run(["sh", "-c", command], cwd=clone, env=env, check=True)
                self.assertFalse(wt.exists())
                ultraclose("merged", REF, cwd=repo, env=env)
                self.assertEqual(self.task(tmp)["state"], "landed")
                self.assertNotIn(HEAD, branches(clone, env))
                self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")

    def test_proposes_task_whose_worktree_git_removes_in_part(self):
        # git deletes its record of the worktree and fails on a file in
        # the worktree. So only the directory remains, and the landing
        # proposes the task.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            with self.removed_in_part(repo) as wt:
                status, lines = self.land(repo, env)
                self.assert_removed_in_part(repo, env, wt)
            self.assertEqual(status, 1, lines)
            # The report tells the caller to delete the directory, because
            # a second run of the git command fails.
            reports, rest = self.failed_commands(lines)
            self.assertEqual(len(reports), 1, lines)
            [(command, error, left)] = reports
            self.assertEqual(command, f"git worktree remove --force {wt}")
            self.assertIn("Permission denied", error)
            self.assertEqual(
                left,
                "The landing proposed the task, and git no longer lists its"
                " worktree, but the directory of the worktree still exists."
                " Repair the cause of the error, and delete the directory.",
            )
            # The ACTION line gives the command that deletes the directory
            # before the push.
            self.assertEqual(
                rest,
                [
                    f"ACTION {kept_directory(wt)}{RUN_NEXT} Then push the"
                    f" branch {HEAD} and open its pull request, as"
                    f" {REFERENCES / 'pull-requests.md'} says.",
                    self.RESULT,
                ],
            )
            task = self.task(tmp)
            self.assertEqual((task["state"], task["branch"]), ("proposed", HEAD))
            # The directory keeps no branch. So when another worktree has
            # the branch checked out after the merge, the error of the
            # merged command names that worktree and not the directory.
            second = Path(tmp, "second").resolve()
            git("worktree", "add", "-q", second, HEAD, cwd=work_clone(repo), env=env)
            self.merge(repo, env)
            message = refused("merged", REF, cwd=repo, env=env)
            self.assertIn(f"git cannot delete the branch {HEAD}", message)
            self.assertIn(str(second), message)
            self.assertIn("Check out another branch there", message)
            self.assertNotIn("did not remove its worktree", message)
            self.assertEqual(self.task(tmp), task)
            # After the test removes the second worktree, the merged
            # command lands the task, and the directory does not keep
            # it from the step.
            git("worktree", "remove", second, cwd=work_clone(repo), env=env)
            ultraclose("merged", REF, cwd=repo, env=env)
            self.assertEqual(self.task(tmp)["state"], "landed")
            self.assertNotIn(HEAD, branches(work_clone(repo), env))
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
            # After the caller removes the cause, it can delete the directory.
            shutil.rmtree(wt)

    def test_opened_records_pull_request(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            # Only a proposed task has a pull request.
            message = refused("opened", REF, URL, cwd=repo, env=env)
            self.assertIn(f"{REF} is inflight", message)
            self.assertIn("the opened command takes only a proposed task", message)
            message = refused("opened", self.OTHER, URL, cwd=repo, env=env)
            self.assertIn(f"unknown task {self.OTHER}", message)
            self.assert_proposed(self.land(repo, env))
            out = ultraclose("opened", REF, URL, cwd=repo, env=env)
            self.assertEqual(
                out,
                f"{REF} proposed {URL}\nACTION Tell the user that {URL} waits for its"
                " merge. After it merges, take the merge steps of"
                f" {REFERENCES / 'pull-requests.md'}.\n",
            )
            self.assertEqual(self.task(tmp)["pr"], URL)
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn(f"proposed {REF} waits for the merge of {URL} | t", lines)

    def test_merged_lands_task(self):
        # Each case names the kind of the merge that brings the branch of
        # the pull request into the base branch.
        for how in ("squash", "merge", "rebase"):
            with self.subTest(how), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.propose(tmp)
                # The base branch lacks the change of the task, and so does
                # the commit that it gains.
                for n in (1, 2):
                    message = refused("merged", REF, cwd=repo, env=env)
                    self.assertIn(LACKS, message)
                    self.assertIn("--force", message)
                    self.assertEqual(self.task(tmp)["state"], "proposed")
                    self.assertIn(HEAD, branches(work_clone(repo), env))
                    self.assertEqual(aven_edits(env), [f"{REF} --status active"])
                    self.commit(repo, env, f"b{n}.txt")
                self.merge(repo, env, how)
                out = ultraclose("merged", REF, cwd=repo, env=env)
                self.assertEqual(out, LANDED)
                self.assertEqual(self.task(tmp)["state"], "landed")
                self.assertEqual(branches(work_clone(repo), env), ["main"])
                self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
                lines = ultraclose("status", cwd=repo, env=env).splitlines()
                self.assertIn(ENDED, lines)

    def test_merged_lands_fast_forwarded_task(self):
        # The pull request merged as a fast-forward. So the base branch
        # gained no commit after the fork of the branch, and its last
        # commit is the last commit of the branch.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            self.merge(repo, env, "ff")
            self.assertEqual(
                git("rev-parse", "main", cwd=repo, env=env),
                git("rev-parse", HEAD, cwd=work_clone(repo), env=env),
            )
            out = ultraclose("merged", REF, cwd=repo, env=env)
            self.assertEqual(out, LANDED)
            self.assertEqual(self.task(tmp)["state"], "landed")
            self.assertEqual(branches(work_clone(repo), env), ["main"])
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")

    def test_merged_finds_change_under_later_commit(self):
        # A later commit of the base branch changes the lines of the
        # change, so a merge of the branch into the base branch has a
        # conflict. The commit of the merge still holds the change.
        for how in ("squash", "merge", "rebase"):
            with self.subTest(how), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.propose(tmp)
                self.merge(repo, env, how)
                self.commit(repo, env, self.FILE, "later\n")
                out = ultraclose("merged", REF, cwd=repo, env=env)
                self.assertEqual(out, LANDED)
                self.assertEqual(self.task(tmp)["state"], "landed")
                self.assertEqual(branches(work_clone(repo), env), ["main"])

    def test_merged_without_change_in_base_branch(self):
        with tempfile.TemporaryDirectory() as tmp:
            # The pull request merged with other content than the branch
            # holds, so a merge of the branch has a conflict.
            repo, env = self.propose(tmp)
            self.commit(repo, env, self.FILE)
            message = refused("merged", REF, cwd=repo, env=env)
            self.assertIn(LACKS, message)
            ultraclose("merged", REF, "--force", cwd=repo, env=env)
            self.assertEqual(self.task(tmp)["state"], "landed")
            self.assertEqual(branches(work_clone(repo), env), ["main"])
        with tempfile.TemporaryDirectory() as tmp:
            # A task without a branch has no change to compare.
            repo, env = self.propose(tmp)
            git("branch", "-q", "-D", HEAD, cwd=work_clone(repo), env=env)
            ultraclose("merged", REF, cwd=repo, env=env)
            self.assertEqual(self.task(tmp)["state"], "landed")
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")

    def test_merged_changes_nothing_while_branch_is_checked_out(self):
        # A worktree of the work clone has the branch of the pull request
        # checked out, such as for a review, so git cannot delete the
        # branch.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            self.merge(repo, env)
            review = Path(tmp, "review").resolve()
            git("worktree", "add", "-q", review, HEAD, cwd=work_clone(repo), env=env)
            message = refused("merged", REF, cwd=repo, env=env)
            self.assertIn(f"git cannot delete the branch {HEAD}", message)
            self.assertIn("the command changed nothing", message)
            self.assertIn("Check out another branch there", message)
            # The aven task remains open, and the run keeps the task.
            self.assertEqual(aven_edits(env), [f"{REF} --status active"])
            self.assertEqual(self.task(tmp)["state"], "proposed")
            self.assertIn(HEAD, branches(work_clone(repo), env))
            git("switch", "-q", "--detach", cwd=review, env=env)
            ultraclose("merged", REF, cwd=repo, env=env)
            self.assertEqual(self.task(tmp)["state"], "landed")
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")

    def test_set_removes_work_of_relaunched_task(self):
        # The relaunch of a proposed task works on the branch of its pull
        # request. A closed task loses that branch, and a noted task
        # keeps it.
        for task_state in ("closed", "noted"):
            with self.subTest(task_state), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.propose(tmp)
                relaunch = ("args", REF, "--sync", "a conflict")
                launch = json.loads(ultraclose(*relaunch, cwd=repo, env=env))
                # The task records no pull request before opened.
                self.assertNotIn("pr", launch["task"])
                self.assertTrue(self.worktree(repo).exists())
                out = ultraclose(*set_args(REF, task_state), cwd=repo, env=env)
                self.assertEqual(out, f"{REF} {task_state}\n")
                self.assertFalse(self.worktree(repo).exists())
                kept = [HEAD, "main"] if task_state == "noted" else ["main"]
                self.assertEqual(branches(work_clone(repo), env), kept)

    def test_proposed_task_takes_no_landing(self):
        # A proposed task waits for its pull request to merge, and the
        # merged command lands it.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            before = self.task(tmp)
            message = refused("land", REF, cwd=repo, env=env)
            self.assertIn(f"{REF} is proposed", message)
            self.assertIn("merged command", message)
            self.assertIn("args command", message)
            self.assertEqual(self.task(tmp), before)

    def test_landing_that_waited_for_lock_leaves_task_proposed(self):
        # The second landing passes the state check before it waits for
        # the landing lock. The first landing proposes the task during
        # the wait, and it removes the worktree.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr", "--check", self.HOLD)
            first, second = self.land_twice(tmp, repo, env)
            # The RESULT line of the first landing names the work clone.
            status, output, _ = first
            result = f"{self.RESULT} path={work_clone(repo)}"
            self.assertEqual((status, output.splitlines()[-1:]), (0, [result]))
            # The second landing prints the error of a landing that starts
            # after the first one ends. It prints no RESULT line, and it
            # does not run next.
            status, output, message = second
            self.assertEqual((status, output), (1, ""), message)
            self.assertIn(f"{REF} is proposed", message)
            self.assertIn("merged command", message)
            task = self.task(tmp)
            self.assertEqual((task["state"], task["branch"]), ("proposed", HEAD))
            self.assertEqual(branches(work_clone(repo), env), [HEAD, "main"])

    def test_merged_takes_only_proposed_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            message = refused("merged", REF, "--force", cwd=repo, env=env)
            self.assertIn(f"{REF} is inflight", message)
            self.assertIn("the merged command takes only a proposed task", message)
            message = refused("merged", self.OTHER, cwd=repo, env=env)
            self.assertIn(f"unknown task {self.OTHER}", message)
            self.assertEqual(self.task(tmp)["state"], "inflight")
            self.assertIn(f"task/{REF}", branches(work_clone(repo), env))

    def test_relaunch_keeps_branch_and_pull_request(self):
        # The relaunch adds a commit to the branch of the pull request, so
        # the task waits for the push of that commit.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            reason = "the pull request has a conflict"
            relaunch = ultraclose("args", REF, "--sync", reason, cwd=repo, env=env)
            launch = json.loads(relaunch)
            # The task starts again on the branch of the pull request, and
            # its input names that pull request.
            self.assertEqual((launch["pr"], launch["task"]["branch"]), (True, HEAD))
            self.assertEqual(launch["task"]["pr"], URL)
            wt = launch["task"]["wt"]
            self.assertEqual(git("branch", "--show-current", cwd=wt, env=env), HEAD)
            self.assertEqual(self.task(tmp)["state"], "inflight")
            # The sync agent adds a commit and changes the subject.
            self.commit(wt, env, "b.txt")
            change = git("rev-parse", "HEAD", cwd=wt, env=env)
            Path(launch["task"]["dir"], "msg.txt").write_text("fix: sync the file\n")
            # The landing keeps the name of the branch, and its result
            # names the pull request that the task records.
            self.assert_proposed(self.land(repo, env), f"{self.RESULT} pr={URL}")
            self.assertEqual(branches(work_clone(repo), env), [HEAD, "main"])
            self.assertEqual(git("rev-parse", HEAD, cwd=work_clone(repo), env=env), change)
            task = self.task(tmp)
            self.assertEqual((task["state"], task["pr"]), ("proposed", URL))
            # The pull request lacks the commit of the sync agent until the
            # push, which opened records.
            proposed = f"proposed {REF} waits for the"
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            push = f"{proposed} push of {HEAD} to the pull request {URL} | t"
            self.assertIn(push, lines)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn(f"{proposed} merge of {URL} | t", lines)
            self.assertNotIn(push, lines)

    def test_retry_of_noted_task_names_closed_pull_request(self):
        # The user closed the pull request, and the run noted the task.
        # A retry of the task names that pull request, so that the caller
        # reads its state and opens a new one.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)
            launch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            self.assertEqual(launch["task"]["branch"], HEAD)
            self.commit(launch["task"]["wt"], env, "b.txt")
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (0, f"{self.RESULT} pr={URL}"))
            # The new pull request replaces the closed one.
            new = URL.replace("/7", "/8")
            ultraclose("opened", REF, new, cwd=repo, env=env)
            self.assertEqual(self.task(tmp)["pr"], new)
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn(f"proposed {REF} waits for the merge of {new} | t", lines)

    def test_new_run_takes_proposed_task(self):
        # A session with another version of the skill starts a new run,
        # which takes the proposed task with its branch and its pull
        # request.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            earlier = in_session(env, "first")
            self.land(repo, earlier)
            ultraclose("opened", REF, URL, cwd=repo, env=earlier)
            task = self.task(tmp)
            before = state_of(Path(tmp, "run"))
            later, script = in_session(env, "second"), earlier_skill(tmp)
            second = Path(tmp, "second").resolve()
            init = ("init", "--run", str(second))
            # A run whose landings commit leaves the pull request open
            # beside the commit of the task.
            for flags in ([], ["--target", "main"]):
                with self.subTest(flags=flags):
                    message = refused(*init, *flags, cwd=repo, env=later, script=script)
                    for text in (
                        "has unfinished tasks of the target pr",
                        "each landing of that run proposes its task as a pull"
                        " request. Each landing of the target main commits its"
                        " task on main instead",
                        "Name the target pr to move those tasks to the new run",
                        "--force",
                    ):
                        self.assertIn(text, message)
                    self.assertFalse(second.exists())
                    self.assertEqual(state_of(Path(tmp, "run")), before)
            # A target with the same base branch whose landings propose
            # pull requests moves the tasks, whatever branch the main
            # checkout has checked out.
            git("switch", "-q", "-c", "work", cwd=repo, env=env)
            out = ultraclose(
                *init, "--target", "pr:main", cwd=repo, env=later, script=script
            )
            self.assertIn(f"{REF} (proposed)", out.splitlines())
            self.assertEqual(state_of(second)["tasks"], {REF: task})
            lines = ultraclose("status", cwd=repo, env=later, script=script)
            waits = f"proposed {REF} waits for the merge of {URL} | t"
            self.assertIn(waits, lines.splitlines())

    def test_new_run_counts_branch_of_task_that_it_does_not_take_as_leftover_work(
        self,
    ):
        # A new run that does not take the task leaves it in the earlier
        # run, with the branch and the pull request of the task. A new
        # attempt at the task opens a second pull request, so the new run
        # counts the branch as leftover work.
        def opened(repo, env):
            """The run records the pull request of the proposed task."""
            ultraclose("opened", REF, URL, cwd=repo, env=env)

        def ended(repo, env):
            """A relaunch of the task ends noted, so the run ends."""
            opened(repo, env)
            ultraclose("args", REF, "--sync", "a conflict", cwd=repo, env=env)
            ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)

        of_pr = f"the branch {HEAD} of the pull request {URL}, 1 commit ahead of main"
        # The orchestrator might never have pushed a branch whose task
        # records no pull request, so the line claims none.
        of_none = (
            f"the branch {HEAD} that a landing proposed, with no recorded pull"
            " request, 1 commit ahead of main"
        )
        # name: (what the first run does after the landing, the flags of
        # init, what init prints about the task, the leftover work of the
        # task, what the new run records)
        cases = {
            "init --force after a pull request opens": (
                opened,
                ["--force"],
                f"{REF} {HEAD} pr={URL}",
                of_pr,
                {"branch": HEAD, "pr": URL},
            ),
            "init --force before the push": (
                lambda repo, env: None,
                ["--force"],
                f"{REF} {HEAD}",
                of_none,
                {"branch": HEAD},
            ),
            "init after the run ended with the task noted": (
                ended,
                [],
                f"{REF} {HEAD} pr={URL}",
                of_pr,
                {"branch": HEAD, "pr": URL},
            ),
        }
        close = "Close an open pull request with mcp__github__update_pull_request"
        states = "--pr none, --pr open, --pr closed, or --pr merged"
        # The refusal says how to find a pull request that the run did not
        # record.
        find = "list its pull requests with mcp__github__list_pull_requests"
        for name, (end, flags, printed, line, record) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.propose(tmp)
                end(repo, env)
                second = Path(tmp, "second").resolve()
                out = ultraclose(
                    "init", "--run", str(second), *flags, cwd=repo, env=env
                ).splitlines()
                at = out.index(
                    "left 1 task with the branch of a pull request in that run:"
                )
                self.assertEqual(out[at + 1], printed)
                self.assertEqual(state_of(second)["left"], {REF: record})
                # A second init keeps the record, and prints no task of
                # its own run.
                third = Path(tmp, "third").resolve()
                out = ultraclose(
                    "init", "--run", str(third), "--force", cwd=repo, env=env
                )
                self.assertNotIn("left", out)
                self.assertEqual(state_of(third)["left"], {REF: record})
                triage(tmp, repo, env, {"ref": REF})
                before = state_of(third)
                # The leftover command moves the branch only after the
                # caller passes the state of the pull request.
                for command in (["next"], ["args", REF], ["leftover", REF]):
                    message = refused(*command, cwd=repo, env=env)
                    self.assertIn(f"{REF}: {line}", message.splitlines())
                    self.assertIn(close, message)
                    self.assertIn(states, message)
                    self.assertEqual(find in message, "pr" not in record)
                    if command[0] != "leftover":
                        self.assertIn(OWN_WORK, message)
                        self.assertIn(LEFTOVER, message)
                found = "none"
                if "pr" in record:
                    # The branch of a recorded pull request has one.
                    none = ("leftover", REF, "--pr", "none")
                    message = refused(*none, cwd=repo, env=env)
                    self.assertIn(f"recorded the pull request {URL}", message)
                    found = "closed"
                self.assertEqual(state_of(third), before)
                self.assertEqual(branches(work_clone(repo), env), [HEAD, "main"])
                out = ultraclose("leftover", REF, "--pr", found, cwd=repo, env=env)
                [kept] = kept_branches(repo, env)
                self.assertEqual(
                    out.splitlines(), [RENAMED.format(HEAD, kept, "1 commit"), MOVED]
                )
                want = KEPT_NOTE.format(kept, work_clone(repo), HEAD)
                self.assertEqual(aven_notes(env)[-1], (REF, want))
                # The run drops the record of the branch, and the task
                # starts on a new branch from the base branch.
                self.assertEqual(state_of(third), {**before, "left": {}})
                launch = json.loads(ultraclose("next", cwd=repo, env=env))[0]
                self.assertEqual(launch["task"]["branch"], f"task/{REF}")
                self.assertEqual(branches(work_clone(repo), env), [kept, "main", f"task/{REF}"])

    def test_leftover_closes_task_whose_pull_request_merged(self):
        # A new run leaves the proposed task in the earlier run, and the
        # pull request of the task then merges. The task does not need a
        # new attempt.
        # name: (whether the base branch gains the merge, whether a
        # relaunch of the earlier run left a worktree, what the command
        # prints about the branch)
        cases = {
            "the base branch holds the merge": (
                True,
                False,
                MERGED_BRANCH.format(HEAD),
            ),
            "the worktree of a relaunch": (True, True, MERGED_BRANCH.format(HEAD)),
            "the base branch lacks the change of the branch": (
                False,
                False,
                RENAMED.format(HEAD, "NEW", "1 commit"),
            ),
        }
        closed = f"{REF} closed, because its pull request merged. The aven task is done"
        for name, (merges, relaunched, printed) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.propose(tmp)
                ultraclose("opened", REF, URL, cwd=repo, env=env)
                if relaunched:
                    ultraclose("args", REF, "--sync", "a conflict", cwd=repo, env=env)
                second = Path(tmp, "second").resolve()
                ultraclose("init", "--run", str(second), "--force", cwd=repo, env=env)
                triage(
                    tmp, repo, env, {"ref": REF}, {"ref": self.OTHER, "after": [REF]}
                )
                if merges:
                    self.merge(repo, env)
                wt = self.worktree(repo)
                self.assertEqual(wt.exists(), relaunched)
                merged = ("leftover", REF, "--pr", "merged")
                out = ultraclose(*merged, cwd=repo, env=env).splitlines()
                kept = kept_branches(repo, env)
                self.assertEqual(len(kept), 0 if merges else 1)
                removed = [REMOVED.format(wt)] if relaunched else []
                self.assertEqual(
                    out, [*removed, printed.replace("NEW", "".join(kept)), closed]
                )
                self.assertFalse(wt.exists())
                self.assertEqual(branches(work_clone(repo), env), [*kept, "main"])
                if kept:
                    # The branch keeps the change that the base branch
                    # lacks, and its note says that the task is done.
                    _, note = aven_notes(env)[-1]
                    held = f"The branch {kept[0]} of the clone {work_clone(repo)} holds"
                    self.assertIn(held, note)
                    self.assertIn("merged, so the task is done.", note)
                # The command closes the task in aven and in the run, so
                # the task that waits for it starts.
                self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
                task = state_of(second)["tasks"][REF]
                self.assertEqual(task["state"], "closed")
                self.assertEqual(state_of(second)["left"], {})
                self.assertEqual(self.next_refs(repo, env), [self.OTHER])

    def test_leftover_keeps_branch_of_merged_pull_request_when_aven_fails(self):
        # The command sets the aven task to done before it deletes the
        # branch. So a failed aven command leaves the branch and the
        # record of the run for a second run of the command.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            second = Path(tmp, "second").resolve()
            ultraclose("init", "--run", str(second), "--force", cwd=repo, env=env)
            triage(tmp, repo, env, {"ref": REF})
            self.merge(repo, env)
            before = state_of(second), branches(work_clone(repo), env)
            self.assertIn(HEAD, before[1])
            failing = Path(env["AVEN_ANSWERS"], "edit.fails")
            failing.touch()
            merged = ("leftover", REF, "--pr", "merged")
            message = refused(*merged, cwd=repo, env=env)
            self.assertIn(f"aven edit {REF} --status done failed", message)
            self.assertEqual((state_of(second), branches(work_clone(repo), env)), before)
            failing.unlink()
            ultraclose(*merged, cwd=repo, env=env)
            self.assertEqual(branches(work_clone(repo), env), ["main"])
            self.assertEqual(state_of(second)["tasks"][REF]["state"], "closed")

    def test_leftover_of_merged_pull_request_leaves_directory_that_is_no_worktree(
        self,
    ):
        # A failed git worktree remove can leave the directory of the
        # worktree after git drops its record. The command refuses that
        # directory before it sets the aven task to done, so aven and the
        # run still agree that the task is pending.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            second = Path(tmp, "second").resolve()
            ultraclose("init", "--run", str(second), "--force", cwd=repo, env=env)
            triage(tmp, repo, env, {"ref": REF})
            self.merge(repo, env)
            wt = self.worktree(repo)
            wt.mkdir(parents=True)
            Path(wt, "file.txt").write_text("f\n")
            before = state_of(second), branches(work_clone(repo), env), aven_edits(env)
            merged = ("leftover", REF, "--pr", "merged")
            message = refused(*merged, cwd=repo, env=env)
            self.assertIn(f"{wt} is not a git worktree", message)
            self.assertEqual(
                (state_of(second), branches(work_clone(repo), env), aven_edits(env)), before
            )
            self.assertEqual(state_of(second)["tasks"][REF]["state"], "pending")
            self.assertTrue(Path(wt, "file.txt").is_file())

    def test_new_run_that_takes_tasks_keeps_record(self):
        # The second run counts the branch of the pull request as leftover
        # work, and holds an unfinished task. A session with another
        # version of the skill starts a third run, which takes that task.
        # The third run keeps the record of the second run.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            earlier = in_session(env, "first")
            second = Path(tmp, "second").resolve()
            init = ("init", "--run", str(second), "--force")
            ultraclose(*init, cwd=repo, env=earlier)
            triage(tmp, repo, earlier, {"ref": REF})
            record = {REF: {"branch": HEAD, "pr": URL}}
            self.assertEqual(state_of(second)["left"], record)
            later, script = in_session(env, "second"), earlier_skill(tmp)
            third = Path(tmp, "third").resolve()
            out = ultraclose(
                "init", "--run", str(third), cwd=repo, env=later, script=script
            )
            self.assertIn(f"{REF} (pending)", out.splitlines())
            # The record names no task of the second run, so init prints
            # no task.
            self.assertNotIn("left", out)
            self.assertEqual(state_of(third)["left"], record)
            message = refused("next", cwd=repo, env=later, script=script)
            line = f"the branch {HEAD} of the pull request {URL}"
            self.assertIn(line, message)

    def test_new_run_drops_record_of_branch_that_is_gone(self):
        # The user renames the branch of the pull request with git between
        # two runs. The third run drops the record of the second run.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            second = Path(tmp, "second").resolve()
            ultraclose("init", "--run", str(second), "--force", cwd=repo, env=env)
            record = {REF: {"branch": HEAD, "pr": URL}}
            self.assertEqual(state_of(second)["left"], record)
            git("branch", "-m", HEAD, KEPT, cwd=work_clone(repo), env=env)
            third = Path(tmp, "third").resolve()
            ultraclose("init", "--run", str(third), "--force", cwd=repo, env=env)
            self.assertEqual(state_of(third)["left"], {})

    def test_new_run_records_no_branch_of_closed_task(self):
        # The proposed task has no worktree, so set closed keeps its
        # branch. A new run counts no branch of a closed task as leftover
        # work.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.propose(tmp)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            ultraclose(*set_args(REF, "closed"), cwd=repo, env=env)
            self.assertIn(HEAD, branches(work_clone(repo), env))
            second = Path(tmp, "second").resolve()
            out = ultraclose("init", "--run", str(second), "--force", cwd=repo, env=env)
            self.assertNotIn("left", out)
            self.assertEqual(state_of(second)["left"], {})

    def test_leftover_work_of_task_branch_names_no_pull_request(self):
        # The refusal names a pull request only for the branch of one.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            second = Path(tmp, "second").resolve()
            ultraclose("init", "--run", str(second), "--force", cwd=repo, env=env)
            self.assertEqual(state_of(second)["left"], {})
            triage(tmp, repo, env, {"ref": REF})
            message = refused("next", cwd=repo, env=env)
            self.assertIn(OWN_WORK, message)
            self.assertNotIn("pull request", message)


class SkillChangeTest(LandCase):
    """A home-manager switch replaces the skill while a session runs."""

    NOTICE = "ACTION The installed aven-ultraclose skill changed"

    def switch(self, script, name=SKILL.name):
        """Install another version of one file of the skill of a script."""
        with open(script.parent.parent / name, "a") as f:
            f.write("\nAnother version.\n")

    def printed(self, *args, cwd, env, script):
        """What a command that must pass prints to both of its outputs."""
        p = finished(*args, cwd=cwd, env=env, script=script)
        return p.stdout + p.stderr

    def version(self, out, script):
        """The version of SKILL.md that the one ACTION line of a command names."""
        self.assertEqual(out.count("ACTION "), 1, out)
        # After a compaction, the summary can say that the session read the
        # version although the context does not hold its text. So the
        # condition is about the text.
        found = re.search(
            rf"^{self.NOTICE} .* Unless your context still holds the whole text of"
            r" version (\w+) of (\S+), read that file now\. A summary that says you"
            r" read it does not count\. .* Then: \S",
            out,
            re.MULTILINE,
        )
        self.assertIsNotNone(found, out)
        self.assertEqual(found[2], str(script.parent.parent / SKILL.name))
        return found[1]

    def test_each_command_names_the_change_before_its_action(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            script = earlier_skill(tmp, None)
            cmd = {"cwd": repo, "env": in_session(env, "first"), "script": script}
            self.assertNotIn(self.NOTICE, self.printed("status", **cmd))
            self.switch(script)
            rows = Path(tmp, "rows.json")
            rows.write_text(json.dumps([{"ref": OTHER, "title": "t", "files": []}]))
            limit = output_file(tmp, LIMIT)
            broken = Path(tmp, "broken")
            broken.mkdir()
            # Each command, with the start of its action. A compaction can
            # drop the text that the session read after the first line, so
            # each later line repeats the instruction.
            steps = [
                (["status"], "End the turn"),
                (["stopped", REF, output_file(broken, BROKEN)], "Neither a usage limit"),
                (["triage", str(rows)], "Run ultraclose.py next, which"),
                (["next"], "Launch one Workflow per object"),
                (["next"], "No task started."),
                (["stopped", REF, limit], "Do not launch a Workflow"),
                (["next"], "Do not launch a Workflow"),
                (["next", "--usage-reset"], "Relaunch each task"),
                (["land", REF], "Run ultraclose.py next, which"),
                (["opened", REF, URL], "Tell the user that"),
            ]
            versions = set()
            for args, action in steps:
                with self.subTest(args):
                    out = self.printed(*args, **cmd)
                    versions.add(self.version(out, script))
                    self.assertIn(f" Then: {action}", out)
            tip = fetched(repo, env, HEAD)
            git("merge", "-q", "--ff-only", tip, cwd=repo, env=env)
            out = self.printed("merged", REF, **cmd)
            versions.add(self.version(out, script))
            self.assertIn(" Then: Run ultraclose.py next, because", out)
            self.assertEqual(len(versions), 1)

    def test_a_landing_names_a_switch_during_its_check(self):
        # The landing reads the state of the run before the switch, so its
        # ACTION line is the first output that can name the change.
        with tempfile.TemporaryDirectory() as tmp:
            script = earlier_skill(tmp, None)
            skill = script.parent.parent / SKILL.name
            first = skill.read_text()
            check = f"echo Another version. >> {shlex.quote(str(skill))}"
            repo, env = self.start_task(tmp, "--check", check)
            cmd = {"cwd": repo, "env": in_session(env, "first"), "script": script}
            self.assertNotIn(self.NOTICE, self.printed("status", **cmd))
            out = self.printed("land", REF, **cmd)
            self.version(out, script)
            self.assertTrue(out.splitlines()[-1].startswith(f"RESULT {REF} OK "), out)
            # The session follows the later text, so a switch back also
            # sends it to the file.
            skill.write_text(first)
            self.version(self.printed("status", **cmd), script)

    def test_the_line_reaches_the_caller_when_the_state_is_unwritable(self):
        with tempfile.TemporaryDirectory() as tmp:
            script = earlier_skill(tmp, None)
            repo, env, run = first_run(tmp, "pending", "first", script)
            cmd = {"cwd": repo, "env": in_session(env, "first"), "script": script}
            self.switch(script)
            with unwritable_dir(run):
                self.version(self.printed("status", **cmd), script)
                # The state does not hold a record for the second session,
                # so the command does not know of a change.
                cmd["env"] = in_session(env, "second")
                self.assertNotIn(self.NOTICE, self.printed("status", **cmd))

    def test_only_a_change_of_the_text_counts(self):
        # name: (the file that the switch changes, whether the line names
        # the change)
        cases = {
            "SKILL.md": (SKILL.name, True),
            "a reference file": (f"{REFERENCES.name}/landing.md", True),
            "the Workflow script": (f"scripts/{WORKFLOW.name}", False),
        }
        for name, (file, named) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                script = earlier_skill(tmp, None)
                repo, env, _ = first_run(tmp, "pending", "first", script)
                cmd = {"cwd": repo, "env": in_session(env, "first"), "script": script}
                self.switch(script, file)
                out = self.printed("status", **cmd)
                if named:
                    self.version(out, script)
                else:
                    self.assertNotIn(self.NOTICE, out)

    def test_a_second_change_names_another_version(self):
        with tempfile.TemporaryDirectory() as tmp:
            script = earlier_skill(tmp, None)
            repo, env, run = first_run(tmp, "pending", "first", script)
            cmd = {"cwd": repo, "env": in_session(env, "first"), "script": script}
            loaded = state_of(run)["loaded"]["first"]
            versions = [loaded]
            for _ in range(2):
                self.switch(script)
                versions.append(self.version(self.printed("status", **cmd), script))
            self.assertEqual(len(set(versions)), 3)

    def test_each_session_has_its_own_version(self):
        with tempfile.TemporaryDirectory() as tmp:
            script = earlier_skill(tmp, None)
            repo, env, run = first_run(tmp, "pending", "first", script)
            first = {"cwd": repo, "env": in_session(env, "first"), "script": script}
            second = {**first, "env": in_session(env, "second")}
            self.switch(script)
            # The second session loaded the installed version. The status
            # command records that version and does not claim the run, so a
            # switch between it and the next command still shows.
            self.assertNotIn(self.NOTICE, self.printed("status", **second))
            self.assertEqual(state_of(run)["session"], "first")
            self.switch(script)
            self.version(self.printed("status", **second), script)
            self.version(self.printed("status", **first), script)

    def test_init_records_the_version_of_its_session(self):
        # The repository names no earlier run, so init is the first command
        # that can record the version.
        with tempfile.TemporaryDirectory() as tmp:
            script = earlier_skill(tmp, None)
            repo, env = new_repo(tmp)
            cmd = {"cwd": repo, "env": in_session(env, "first"), "script": script}
            self.printed("init", "--run", str(Path(tmp, "run")), **cmd)
            self.switch(script)
            self.version(self.printed("status", **cmd), script)

    def test_a_new_run_keeps_the_versions_of_the_earlier_run(self):
        # name: (the state of the task of the earlier run, the flags of
        # init)
        cases = {
            "a run that has ended": ("landed", []),
            "a run that init replaces with --force": ("pending", ["--force"]),
        }
        for name, (task_state, flags) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                script = earlier_skill(tmp, None)
                repo, env, _ = first_run(tmp, task_state, "first", script)
                cmd = {"cwd": repo, "env": in_session(env, "second"), "script": script}
                self.assertNotIn(self.NOTICE, self.printed("status", **cmd))
                self.switch(script)
                run = Path(tmp, "second")
                self.printed("init", "--run", str(run), *flags, **cmd)
                self.assertEqual(set(state_of(run)["loaded"]), {"first", "second"})
                self.version(self.printed("status", **cmd), script)

    def test_a_run_that_takes_tasks_keeps_the_versions(self):
        with tempfile.TemporaryDirectory() as tmp:
            script = earlier_skill(tmp, None)
            repo, env, _ = first_run(tmp, "pending", "first", earlier_skill(tmp))
            cmd = {"cwd": repo, "env": in_session(env, "second"), "script": script}
            self.assertNotIn(self.NOTICE, self.printed("status", **cmd))
            self.switch(script)
            run = Path(tmp, "second")
            self.printed("init", "--run", str(run), **cmd)
            self.assertIn(REF, state_of(run)["tasks"])
            self.version(self.printed("status", **cmd), script)

    def test_a_command_outside_a_session_does_not_name_a_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            script = earlier_skill(tmp, None)
            repo, env, run = first_run(tmp, "pending", None, script)
            self.switch(script)
            out = self.printed("status", cwd=repo, env=env, script=script)
            self.assertNotIn(self.NOTICE, out)
            self.assertEqual(state_of(run)["loaded"], {})

    def test_state_without_loaded_key(self):
        # A run can continue from a state file that has no loaded key.
        with tempfile.TemporaryDirectory() as tmp:
            script = earlier_skill(tmp, None)
            repo, env, run = first_run(tmp, "pending", "first", script)
            cmd = {"cwd": repo, "env": in_session(env, "first"), "script": script}
            st = state_of(run)
            del st["loaded"]
            (run / "state.json").write_text(json.dumps(st))
            self.assertNotIn(self.NOTICE, self.printed("status", **cmd))
            self.switch(script)
            self.version(self.printed("status", **cmd), script)


# The variable that names the repos directory of the host, and the name of
# the other repository that the tests of OtherRepoTest create there.
REPOS_DIR = "DOTFILES_REPOS_DIR"
OTHER_REPO = "x"


def other_repo(tmp, env, base="main"):
    """Create the other repository OTHER_REPO in a repos directory of the environment.

    The repository has one commit on its base branch. The REPOS_DIR
    variable of the environment names the repos directory. Return the
    main checkout of the repository by its real path.
    """
    repos = Path(tmp, "repos")
    repos.mkdir(exist_ok=True)
    path = repos / OTHER_REPO
    git("init", "-q", "-b", base, str(path), cwd=tmp, env=env)
    git(*IDENTITY, "commit", "-q", "--allow-empty", "-m", "init", cwd=path, env=env)
    env[REPOS_DIR] = str(repos)
    return path.resolve()


class OtherRepoTest(LandCase):
    """A run with the target pr can change other repositories.

    Each task that changes another repository has a worktree and a
    branch there. Its landing proposes one pull request in each
    repository whose branch holds a change, and the task waits as
    proposed until every pull request merged. The pull request of the
    repository of the run merges last.
    """

    # The file that the task of start changes in the other repository.
    THEIRS = "b.txt"

    def make_run(self, tmp, *flags):
        """Start a run with the target pr and the other repository OTHER_REPO.

        The flags go to init. Return the repository of the run, the main
        checkout of the other repository, and the environment.
        """
        repo, run = Path(tmp, "repo").resolve(), Path(tmp, "run").resolve()
        config = Path(tmp, "gitconfig")
        config.write_text("[user]\n\tname = test\n\temail = test@example.com\n")
        env = clean_env()
        stub_aven(tmp, env)
        env["GIT_CONFIG_GLOBAL"] = str(config)
        git("init", "-q", "-b", "main", str(repo), cwd=tmp, env=env)
        git("commit", "-q", "--allow-empty", "-m", "init", cwd=repo, env=env)
        other = other_repo(tmp, env)
        ultraclose(
            "init",
            "--run",
            str(run),
            "--target",
            "pr",
            "--repo",
            f"{OTHER_REPO}=main",
            *flags,
            cwd=repo,
            env=env,
        )
        return repo, other, env

    def start(self, tmp, *flags, own=True, theirs=True):
        """Start a run whose task changes the other repository too.

        The flags go to init. The own argument says whether the task
        commits a change in the repository of the run, and the theirs
        argument says whether it commits one in the other repository. The
        task directory holds the message of each repository that the task
        changes. Return the repository, the other repository, the
        environment, and the Workflow input of the task.
        """
        repo, other, env = self.make_run(tmp, *flags)
        triage(tmp, repo, env, {"ref": REF, "repos": {OTHER_REPO: [self.THEIRS]}})
        launch = json.loads(ultraclose("next", cwd=repo, env=env))[0]
        task = launch["task"]
        [theirs_task] = task["repos"]
        for wanted, wt, file in (
            (own, task["wt"], self.FILE),
            (theirs, theirs_task["wt"], self.THEIRS),
        ):
            if wanted:
                Path(wt, file).write_text("a\n")
                git("add", "-A", cwd=wt, env=env)
                git("commit", "-q", "--no-verify", "-m", "wip", cwd=wt, env=env)
        if own:
            Path(task["dir"], "msg.txt").write_text(self.SUBJECT + "\n")
        if theirs:
            Path(theirs_task["msg"]).write_text("fix: add the other file\n")
        return repo, other, env, launch

    def task(self, tmp):
        """The task of start, as the state of the run holds it."""
        return state_of(Path(tmp, "run"))["tasks"][REF]

    def test_init_records_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env = self.make_run(tmp, "--repo-check", f"{OTHER_REPO}=make")
            config = state_of(Path(tmp, "run"))["config"]
            self.assertEqual(
                config["repos"], {OTHER_REPO: {"path": str(other), "base": "main", "check": "make"}}
            )
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn(f"repo {OTHER_REPO}: {other}, base main, check make", lines)

    def test_run_without_other_repository_prints_none(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            ultraclose("init", "--run", str(Path(tmp, "run")), cwd=repo, env=env)
            self.assertEqual(status_values(repo, env, "repos"), ["none"])

    def test_branch_target_takes_no_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            other_repo(tmp, env)
            run = str(Path(tmp, "run"))
            message = refused(
                "init", "--run", run, "--repo", f"{OTHER_REPO}=main", cwd=repo, env=env
            )
            self.assertIn("takes no other repository", message)
            self.assertIn("the target pr or pr:BRANCH", " ".join(message.split()))
            self.assertFalse(Path(run, "state.json").exists())
            # A triage row of such a run names no other repository.
            ultraclose("init", "--run", run, cwd=repo, env=env)
            file = Path(tmp, "rows.json")
            file.write_text(json.dumps([{"ref": REF, "title": "t", "files": [], "repos": {OTHER_REPO: []}}]))
            message = refused("triage", str(file), cwd=repo, env=env)
            self.assertIn(f"the run holds no repository {OTHER_REPO}", message)
            self.assertIn("takes no other repository", message)

    def test_repo_flag_refuses_what_is_no_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env = self.make_run(tmp)
            Path(tmp, "repos", "plain").mkdir()
            linked = ("worktree", "add", "-q", "-b", "side", str(Path(tmp, "repos", "linked")))
            git(*linked, cwd=other, env=env)
            # name: (the environment, the flag, the words of the refusal)
            cases = {
                "no repos directory": (
                    {k: v for k, v in env.items() if k != REPOS_DIR},
                    f"{OTHER_REPO}=main",
                    f"{REPOS_DIR} names no repos directory",
                ),
                "a missing directory": (env, "y=main", "holds no directory y"),
                "a directory without git": (env, "plain=main", "is not a git repository"),
                "a missing base branch": (env, f"{OTHER_REPO}=dev", "has no branch dev"),
                "a linked worktree": (
                    env,
                    "linked=main",
                    f"is not the main checkout of its repository, which is {other}",
                ),
            }
            for name, (environment, flag, words) in cases.items():
                with self.subTest(name):
                    message = refused("config", "--repo", flag, cwd=repo, env=environment)
                    self.assertIn(words, " ".join(message.split()))
            # The repository of the run is no other repository.
            Path(tmp, "repos", "repo").symlink_to(repo)
            message = refused("config", "--repo", "repo=main", cwd=repo, env=env)
            self.assertIn("holds the repository of the run", message)

    def test_flags_refuse_malformed_repository_values(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env = self.make_run(tmp)
            before = state_of(Path(tmp, "run"))
            name = "give the name of a directory in the repos directory in place of"
            state = "give STATE or NAME=STATE in place of"
            # (the arguments, the words of the refusal)
            cases = [
                (("config", "--repo", OTHER_REPO), f"give NAME=BASE, such as x=main, in place of '{OTHER_REPO}'"),
                (("config", "--repo", f"{OTHER_REPO}= "), f"give NAME=BASE, such as x=main, in place of '{OTHER_REPO}= '"),
                (("config", "--repo", "../x=main"), f"{name} '../x'"),
                (("config", "--repo-check", OTHER_REPO), f"give NAME=CMD, such as x='make check', in place of '{OTHER_REPO}'"),
                (("config", "--repo-check", "=make"), f"{name} ''"),
                (("config", "--no-repo", ".x"), f"{name} '.x'"),
                (("opened", REF, URL, "--repo", "x/y"), f"{name} 'x/y'"),
                (("merged", REF, "--repo", "_x"), f"{name} '_x'"),
                (("leftover", REF, "--pr", f"{OTHER_REPO}=bogus"), f"{state} '{OTHER_REPO}=bogus'"),
                (("leftover", REF, "--pr", "=merged"), f"{state} '=merged'"),
                (("leftover", REF, "--pr", "../x=merged"), f"{name} '../x'"),
            ]
            for args, words in cases:
                with self.subTest(" ".join(args)):
                    message = refused(*args, cwd=repo, env=env)
                    self.assertIn(words, " ".join(message.split()))
            self.assertEqual(state_of(Path(tmp, "run")), before)

    def test_config_keeps_repository_that_task_changes(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp)
            message = refused("config", "--no-repo", OTHER_REPO, cwd=repo, env=env)
            self.assertIn(f"the tasks {REF} change the repository {OTHER_REPO}", message)
            message = refused("config", "--no-repo", "y", cwd=repo, env=env)
            self.assertIn(f"the run holds no repository y. It holds {OTHER_REPO}", message)
            ultraclose(*set_args(REF, "closed"), cwd=repo, env=env)
            ultraclose("config", "--no-repo", OTHER_REPO, cwd=repo, env=env)
            self.assertEqual(state_of(Path(tmp, "run"))["config"]["repos"], {})
            message = refused("config", "--no-repo", OTHER_REPO, cwd=repo, env=env)
            self.assertIn(f"the run holds no repository {OTHER_REPO}. It holds none", message)

    def test_config_keeps_base_branch_that_task_starts_from(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp)
            git("branch", "dev", cwd=other, env=env)
            message = refused("config", "--repo", f"{OTHER_REPO}=dev", cwd=repo, env=env)
            self.assertIn(
                f"the tasks {REF} start from the base branch main of {OTHER_REPO}, so"
                " the run keeps that base branch",
                message,
            )
            self.assertEqual(state_of(Path(tmp, "run"))["config"]["repos"][OTHER_REPO]["base"], "main")
            # The run changes the base branch when no task starts from it.
            ultraclose(*set_args(REF, "closed"), cwd=repo, env=env)
            ultraclose("config", "--repo", f"{OTHER_REPO}=dev", cwd=repo, env=env)
            self.assertEqual(state_of(Path(tmp, "run"))["config"]["repos"][OTHER_REPO]["base"], "dev")

    def test_repo_check_sets_check_of_repository_that_run_holds(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env = self.make_run(tmp, "--repo-check", f"{OTHER_REPO}=make")
            # An empty command removes the check.
            ultraclose("config", "--repo-check", f"{OTHER_REPO}=", cwd=repo, env=env)
            self.assertEqual(state_of(Path(tmp, "run"))["config"]["repos"][OTHER_REPO]["check"], "")
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn(f"repo {OTHER_REPO}: {other}, base main, check none", lines)
            message = refused("config", "--repo-check", "y=make", cwd=repo, env=env)
            self.assertIn("the run holds no repository y, so --repo-check cannot set its check", message)
            self.assertNotIn("y", state_of(Path(tmp, "run"))["config"]["repos"])

    def test_repo_flag_compares_base_branch_with_its_upstream_branch(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env = self.make_run(tmp)
            flag = ("--repo", f"{OTHER_REPO}=main")
            # The base branch follows no remote branch.
            err = finished("config", *flag, cwd=repo, env=env).stderr
            self.assertIn(
                f"config did not compare main of {other} with a remote branch, because"
                " main follows no remote branch",
                " ".join(err.split()),
            )
            # The base branch follows a remote branch that holds its commits.
            git("remote", "add", "origin", str(Path(tmp, "remote")), cwd=other, env=env)
            git("update-ref", "refs/remotes/origin/main", "main", cwd=other, env=env)
            git("branch", "-q", "--set-upstream-to", "origin/main", "main", cwd=other, env=env)
            err = finished("config", *flag, cwd=repo, env=env).stderr
            self.assertNotIn("did not compare", err)
            # The base branch holds a commit that its upstream branch lacks.
            empty_commit(other, env, "local")
            before = state_of(Path(tmp, "run"))["config"]
            message = " ".join(refused("config", *flag, cwd=repo, env=env).split())
            self.assertEqual(state_of(Path(tmp, "run"))["config"], before)
            self.assertIn(
                f"each task of the repository {other} starts from the local branch"
                " main, which holds 1 commit that its upstream branch origin/main lacks",
                message,
            )
            self.assertIn("local", message)

    def test_triage_refuses_row_that_drops_repository_of_branch(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp)
            before = self.task(tmp)
            file = Path(tmp, "rows.json")
            file.write_text(json.dumps([{"ref": REF, "title": "t", "files": []}]))
            message = refused("triage", str(file), cwd=repo, env=env)
            self.assertIn(
                f"{REF}: the task has the branch task/{REF} in {other}, so the row keeps"
                f" the repository {OTHER_REPO}",
                message,
            )
            self.assertEqual(self.task(tmp), before)

    def test_triage_refuses_malformed_repos_field(self):
        cases = {
            "a list": [OTHER_REPO],
            "a text for the files": {OTHER_REPO: self.THEIRS},
            "a number for a file": {OTHER_REPO: [1]},
        }
        for name, repos in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, other, env = self.make_run(tmp)
                file = Path(tmp, "rows.json")
                file.write_text(json.dumps([{"ref": REF, "title": "t", "files": [], "repos": repos}]))
                message = refused("triage", str(file), cwd=repo, env=env)
                self.assertIn(
                    f"{REF}: the repos field maps the name of each other repository to a"
                    " list of files",
                    message,
                )
                self.assertEqual(state_of(Path(tmp, "run"))["tasks"], {})

    def test_pull_request_commands_refuse_repository_that_task_does_not_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp)
            self.land(repo, env)
            before = self.task(tmp)
            words = f"{REF} does not change the repository y. The other repositories of {REF} are {OTHER_REPO}"
            for command in (("opened", REF, URL), ("merged", REF)):
                with self.subTest(command[0]):
                    message = refused(*command, "--repo", "y", cwd=repo, env=env)
                    self.assertIn(words, message)
                    self.assertEqual(self.task(tmp), before)

    def test_proposes_task_whose_worktree_git_does_not_remove_in_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.start(tmp)
            wt, clone = launch["task"]["repos"][0]["wt"], work_clone(other)
            git("worktree", "lock", wt, cwd=clone, env=env)
            status, lines = self.land(repo, env)
            self.assertEqual(status, 1, lines)
            reports, rest = self.failed_commands(lines)
            [(command, error, left)] = reports
            self.assertEqual(command, f"git worktree remove --force {wt}")
            self.assertIn("locked", error)
            action = next(line for line in rest if line.startswith("ACTION "))
            self.assertTrue(
                action.startswith(
                    "ACTION "
                    + kept_worktree(wt, clone)
                    + f"Until the worktree goes, ultraclose.py merged {REF} --repo"
                    f" {OTHER_REPO} fails, because the worktree has the branch"
                    f" {self.THEIR_HEAD} checked out, and git deletes no such branch."
                ),
                lines,
            )
            self.assertEqual(rest[-1], f"RESULT {REF} PR head={HEAD} base=main")
            self.assertEqual(self.task(tmp)["state"], "proposed")
            git("worktree", "unlock", wt, cwd=clone, env=env)
            # After the merge there, the worktree keeps the branch, so the
            # merged command changes nothing. Its error names the work
            # clone that the git command runs in.
            tip = fetched(other, env, self.THEIR_HEAD)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            before = self.task(tmp)
            message = refused("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
            self.assertIn(
                f"Remove the worktree with {command} in the clone {clone},",
                " ".join(message.split()),
            )
            self.assertEqual(self.task(tmp), before)
            # In the main checkout of the run and in the main checkout of
            # the other repository, git does not know the worktree.
            for elsewhere in (repo, other):
                p = subprocess.run(
                    command.split(),
                    cwd=elsewhere,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertIn("is not a working tree", p.stderr)
            self.assertTrue(Path(wt).exists())
            git(*command.split()[1:], cwd=clone, env=env)
            out = ultraclose("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
            self.assertEqual(out.splitlines()[0], f"{REF} merged in {OTHER_REPO}")
            self.assertNotIn(self.THEIR_HEAD, branches(clone, env))

    def test_watch_measures_file_system_of_work_clones(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env = self.make_run(tmp)
            # The worktrees of the tasks in each repository fill the file
            # system of the work clones, which lie in RUNS. The command
            # does not measure the main checkout of the other repository,
            # so it does not name a path there that it cannot measure.
            Path(other).rename(Path(tmp, "moved"))
            texts = disk_texts(repo, env)
            self.assertFalse(any(t.startswith(f"{other}:") for t in texts), texts)
            # Without its disk paths, the run still measures RUNS.
            for path in state_of(Path(tmp, "run"))["config"]["diskPaths"]:
                ultraclose("config", "--no-disk-path", path, cwd=repo, env=env)
            [text] = disk_texts(repo, env)
            self.assertEqual(DISK_TEXT.fullmatch(text)["path"], RUNS)

    def test_triage_refuses_repository_that_run_does_not_hold(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env = self.make_run(tmp)
            file = Path(tmp, "rows.json")
            file.write_text(
                json.dumps([{"ref": REF, "title": "t", "files": [], "repos": {"y": []}}])
            )
            message = refused("triage", str(file), cwd=repo, env=env)
            self.assertIn(f"{REF}: the run holds no repository y", message)
            self.assertEqual(state_of(Path(tmp, "run"))["tasks"], {})

    def test_locks_files_of_each_repository(self):
        # name: (the files of the second task in the repository of the
        # run, its files in the other repository, whether it starts beside
        # the first task)
        cases = {
            "the same file in the other repository": ([], [self.THEIRS], False),
            "the same path in the repository of the run": ([self.THEIRS], [], True),
            "another file in the other repository": ([], ["c.txt"], True),
        }
        for name, (files, theirs, beside) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, other, env = self.make_run(tmp)
                triage(
                    tmp,
                    repo,
                    env,
                    {"ref": REF, "repos": {OTHER_REPO: [f"{other}/{self.THEIRS}"]}},
                    {"ref": self.OTHER, "files": files, "repos": {OTHER_REPO: theirs}},
                )
                launched = json.loads(ultraclose("next", cwd=repo, env=env))
                # The scheduler takes the pending tasks in the order of
                # their refs, so the second task starts first.
                refs = [x["task"]["ref"] for x in launched]
                self.assertEqual(refs, [self.OTHER, REF] if beside else [self.OTHER])
                # The triage records each file relative to its repository.
                held = self.task(tmp)["repos"][OTHER_REPO]["files"]
                self.assertEqual(held, [self.THEIRS])

    def test_next_gives_task_worktree_in_each_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.start(tmp, own=False, theirs=False)
            wt = task_worktree(other)
            self.assertEqual(
                launch["task"]["repos"],
                [
                    {
                        "name": OTHER_REPO,
                        "repo": str(other),
                        "base": "main",
                        "wt": str(wt),
                        "branch": f"task/{REF}",
                        "msg": str(Path(launch["task"]["dir"], f"msg-{OTHER_REPO}.txt")),
                    }
                ],
            )
            self.assertEqual(git("branch", "--show-current", cwd=wt, env=env), f"task/{REF}")
            # The worktree is no change of the main checkout there. Each
            # main checkout keeps only the base branch, and git does not
            # list a task worktree there.
            self.assertEqual(git("status", "--porcelain", cwd=other, env=env), "")
            for checkout in (repo, other):
                listed = git("worktree", "list", "--porcelain", cwd=checkout, env=env)
                self.assertEqual(
                    [line for line in listed.splitlines() if line.startswith("worktree ")],
                    [f"worktree {checkout}"],
                )
                self.assertEqual(branches(checkout, env), ["main"])
            self.assertIn(f"task/{REF}", branches(work_clone(other), env))

    def test_args_resumes_task_with_commit_only_in_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp, own=False)
            launch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            self.assertEqual(launch["task"]["resume"]["round"], 1)

    def test_landing_proposes_task_in_each_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.start(tmp)
            status, lines = self.land(repo, env)
            other_head = "fix/add-the-other-file"
            self.assertEqual(status, 0, lines)
            self.assertEqual(
                lines[0],
                f"REPO {OTHER_REPO} head={other_head} base=main path={work_clone(other)}",
            )
            self.assertRegex(lines[1], "^ACTION ")
            self.assertIn("REPO line", lines[1])
            self.assertEqual(lines[2:], [f"RESULT {REF} PR head={HEAD} base=main"])
            self.assertIn(other_head, branches(work_clone(other), env))
            self.assertIn(HEAD, branches(work_clone(repo), env))
            for wt in (launch["task"]["wt"], launch["task"]["repos"][0]["wt"]):
                self.assertFalse(Path(wt).exists(), wt)
            task = self.task(tmp)
            self.assertEqual(task["state"], "proposed")
            self.assertEqual(task["repos"][OTHER_REPO]["branch"], other_head)
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            waits = "waits for the push of {} and its pull request | t"
            self.assertIn(f"proposed {REF} {waits.format(HEAD)}", lines)
            self.assertIn(f"proposed {REF} in {OTHER_REPO} {waits.format(other_head)}", lines)

    def test_landing_proposes_only_repository_with_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.start(tmp, own=False)
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (0, f"RESULT {REF} PR"), lines)
            self.assertIn(f"holds no change in {repo}", lines[-2])
            # The worktree and the branch of the task remain in the
            # repository of the run until the task lands.
            self.assertTrue(Path(launch["task"]["wt"]).exists())
            self.assertNotIn("branch", self.task(tmp))

    def test_landing_fails_in_other_repository(self):
        log = f"{REF}.{OTHER_REPO}.check.log"

        def commit_theirs(text, message="wip"):
            """Commit a change of the task in the other repository."""

            def setup(tmp, other, env, wt):
                Path(wt, self.THEIRS).write_text(text)
                git("add", "-A", cwd=wt, env=env)
                git("commit", "-q", "--no-verify", "-m", message, cwd=wt, env=env)

            return setup

        def conflict(tmp, other, env, wt):
            # The base branch of the other repository changes the file of
            # the task there.
            Path(other, self.THEIRS).write_text("conflict\n")
            git("add", "-A", cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "c", cwd=other, env=env)

        def taken(tmp, other, env, wt):
            # git keeps no branch below the name of another branch. The
            # work clone holds the branches of the task there.
            git("branch", "fix", cwd=work_clone(other), env=env)

        def dirty(tmp, other, env, wt):
            Path(wt, "probe").write_text("probe\n")

        def missing(tmp, other, env, wt):
            git("worktree", "remove", "--force", wt, cwd=work_clone(other), env=env)

        def lost(tmp, other, env, wt):
            missing(tmp, other, env, wt)
            git("branch", "-q", "-D", f"task/{REF}", cwd=work_clone(other), env=env)

        def no_message(tmp, other, env, wt):
            Path(tmp, "run", "tasks", REF, f"msg-{OTHER_REPO}.txt").unlink()

        # name: (the init flags, the setup, the result, the text of the
        # action). The text can name the worktree of the task there as
        # {wt}. A command of the text holds the worktree as {path} and the
        # reason of a sync as {reason}, each quoted for a shell.
        cases = {
            "a failed check": (
                ["--repo-check", f"{OTHER_REPO}=exit 1"],
                None,
                "CHECKFAIL",
                log,
            ),
            "no message": ([], no_message, "NOMSG", f"msg-{OTHER_REPO}.txt"),
            "a conflict": ([], conflict, "CONFLICT", "The base branch main moved"),
            "a blocked branch name": (
                [],
                taken,
                "BRANCHTAKEN",
                "rename or delete the branch fix,",
            ),
            "a task ref in the diff": (
                [],
                commit_theirs(f"{REF}\n"),
                "REFINDIFF",
                "Remove each task ref from the lines that the change adds in {wt},",
            ),
            "a task ref in a commit message": (
                [],
                commit_theirs("b\n", f"wip {REF}"),
                "LOGHASREF",
                "cd {path} && git reset --soft",
            ),
            "a dirty worktree": ([], dirty, "WTDIRTY", "The worktree {wt} holds changes"),
            "a missing worktree": (
                [],
                missing,
                "NOWORKTREE",
                "Then run git worktree add {path} task/" + REF,
            ),
            # The repository of the run holds a commit of the task, so the
            # relaunch resumes at a review round, and the action gives a
            # sync.
            "a missing worktree and branch": (
                [],
                lost,
                "NOWORKTREE",
                f"Sync the task with ultraclose.py args {REF} --sync {{reason}} The"
                " relaunch",
            ),
        }
        for name, (flags, setup, result, words) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, other, env, launch = self.start(tmp, *flags)
                wt = launch["task"]["repos"][0]["wt"]
                reason = (
                    f"The landing found neither the worktree {wt} nor the branch"
                    f" task/{REF} of the task. Make the change of the task in that"
                    " worktree again."
                )
                if setup:
                    setup(tmp, other, env, wt)
                before = git("rev-parse", "HEAD", cwd=other, env=env)
                status, lines = self.land(repo, env)
                self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} {result}"), lines)
                # The action names the repository, the worktree, the work
                # clone, and the branch of the task there.
                self.assertTrue(
                    lines[-2].startswith(
                        f"ACTION The landing failed in the repository {OTHER_REPO},"
                        f" in the worktree {wt} of the clone {work_clone(other)}, on the"
                        f" branch task/{REF}. "
                    ),
                    lines,
                )
                text = words.format(
                    wt=wt, path=shlex.quote(wt), reason=shlex.quote(reason)
                )
                self.assertIn(text, lines[-2])
                self.assertNotIn(f"set {REF}", lines[-2])
                task = self.task(tmp)
                self.assertEqual(task["state"], "approved")
                self.assertNotIn("branch", task["repos"][OTHER_REPO])
                self.assertEqual(git("rev-parse", "HEAD", cwd=other, env=env), before)
                if result != "NOWORKTREE":
                    self.assertTrue(Path(wt).exists())
                    # A failed merge leaves the worktree as it was.
                    self.assertNotIn("UU", git("status", "--porcelain", cwd=wt, env=env))

    def test_landing_without_worktree_or_branch_gives_sync(self):
        # The worktree and the branch of the task go in one repository.
        # name: (whether the task commits in the repository of the run,
        # whether that repository is the other repository, whether the
        # action gives a sync)
        cases = {
            "the other repository": (True, True, True),
            "the repository of the run": (True, False, True),
            "no commit elsewhere": (False, True, False),
        }
        for name, (own, theirs, sync) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, other, env, launch = self.start(tmp, own=own)
                task = launch["task"]
                path, wt = (other, task["repos"][0]["wt"]) if theirs else (repo, task["wt"])
                clone = work_clone(path)
                git("worktree", "remove", "--force", wt, cwd=clone, env=env)
                git("branch", "-q", "-D", f"task/{REF}", cwd=clone, env=env)
                status, lines = self.land(repo, env)
                self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} NOWORKTREE"), lines)
                lost = (
                    "The worktree of the task went missing after its review, and"
                    " the run records no commit of the task on main. Run git"
                    f" worktree prune in the clone {clone}. The branch"
                    f" task/{REF} is gone as well,"
                )
                self.assertIn(lost, lines[-2])
                if not sync:
                    # No branch of the task holds a commit, so the relaunch
                    # starts at the implementer.
                    self.assertIn("The relaunch starts from main at the implementer.", lines[-2])
                    relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
                    self.assertNotIn("resume", relaunch["task"])
                    continue
                reason = (
                    f"The landing found neither the worktree {wt} nor the branch"
                    f" task/{REF} of the task. Make the change of the task in that"
                    " worktree again."
                )
                self.assertIn(
                    " so the change of the task there is lost. Another repository of"
                    " the task holds a commit of the task, so a plain relaunch"
                    " resumes at a review round. Sync the task with ultraclose.py"
                    f" args {REF} --sync {shlex.quote(reason)} The relaunch cuts a"
                    f" new branch task/{REF} from main there. Land the task after"
                    " its Workflow ends approved or landable.",
                    lines[-2],
                )
                self.assertNotIn("at the implementer", lines[-2])
                # The sync relaunch cuts the branch from the base branch and
                # gives its reason to the sync agent.
                relaunch = json.loads(ultraclose("args", REF, "--sync", reason, cwd=repo, env=env))
                self.assertEqual(relaunch["task"]["resume"]["sync"], reason)
                self.assertTrue(Path(wt).exists())
                ahead = git("rev-list", "--count", f"main..task/{REF}", cwd=clone, env=env)
                self.assertEqual(ahead, "0")

    def test_landing_without_change_ends_empty(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp, own=False, theirs=False)
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)

    def test_empty_action_resets_each_branch_that_holds_commits(self):
        def cancelled(wt, env):
            """Commit a file in the worktree, and then commit its removal."""
            Path(wt, "z.txt").write_text("z\n")
            git("add", "-A", cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "add", cwd=wt, env=env)
            git("rm", "-q", "z.txt", cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "drop", cwd=wt, env=env)

        def reset(*wts):
            """The part of the action that resets the worktrees."""
            steps = " and ".join(
                shlex.join(("git", "-C", wt, "reset", "-q", "--hard", "main"))
                for wt in wts
            )
            return f" Otherwise run {steps}, and relaunch the task with ultraclose.py args {REF}."

        unchanged = (
            "The branches of the task hold no change of their own. Read the"
            " summary and the notes of the Workflow result of the task. When they"
            " say that the task does not need a change, close the task:"
            f" ultraclose.py set {REF} closed --note '<evidence>'."
        )

        def follow(repo, env, wts):
            """Reset the worktrees, and check that the relaunch starts at the implementer."""
            for wt in wts:
                git("-C", wt, "reset", "-q", "--hard", "main", cwd=repo, env=env)
            launch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            self.assertNotIn("resume", launch["task"])

        # name: (whether the branch of the repository of the run holds
        # commits, whether the branch of the other repository holds commits)
        cases = {
            "no commit": (False, False),
            "commits in the other repository": (False, True),
            "commits in both repositories": (True, True),
        }
        for name, (own, theirs) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, other, env, launch = self.start(tmp, own=False, theirs=False)
                wt, wt_theirs = launch["task"]["wt"], launch["task"]["repos"][0]["wt"]
                wts = [w for w, wanted in ((wt, own), (wt_theirs, theirs)) if wanted]
                for w in wts:
                    cancelled(w, env)
                status, lines = self.land(repo, env)
                self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)
                steps = reset(*wts) if wts else f" Otherwise relaunch the task with ultraclose.py args {REF}."
                self.assertEqual(self.action(lines), f"{unchanged}{steps} Do not sync the task.")
                follow(repo, env, wts)
        with tempfile.TemporaryDirectory() as tmp:
            # The first landing proposes the task only in the repository of
            # the run. A fix of the relaunch reverts the change there, and
            # the other repository gets commits that cancel each other out.
            repo, other, env, _ = self.start(tmp, theirs=False)
            self.land(repo, env)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            launch = json.loads(ultraclose("args", REF, "--sync", "review", cwd=repo, env=env))
            wt, wt_theirs = launch["task"]["wt"], launch["task"]["repos"][0]["wt"]
            git("rm", "-q", self.FILE, cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "revert", cwd=wt, env=env)
            cancelled(wt_theirs, env)
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)
            self.assertEqual(
                self.action(lines),
                f"{unchanged} Close the pull request {URL} first when it is"
                f" open.{reset(wt, wt_theirs)} The remote holds the branch of that"
                " pull request, so set force_with_lease on the next push. Do not"
                " sync the task.",
            )
            follow(repo, env, [wt, wt_theirs])

    def test_empty_action_names_repository_whose_base_branch_made_change(self):
        def same(checkout, file, env):
            """Commit on the base branch of the main checkout the change of the task there."""
            Path(checkout, file).write_text("a\n")
            git("add", file, cwd=checkout, env=env)
            git("commit", "-q", "--no-verify", "-m", "same", cwd=checkout, env=env)

        def found(checkout):
            """The part of the action that finds the commit in the main checkout."""
            log = shlex.join(("git", "-C", str(checkout), "log", "--oneline", "main"))
            return (
                f"A commit of main in the main checkout {checkout} made the change of"
                f" the task there. Find that commit, such as with {log} -- <file> for"
                " a file of the task there."
            )

        def rest(each=False, url=""):
            """The part of the action that sets the task landed or closed."""
            shut = f" Close the pull request {url} first when it is open." if url else ""
            return (
                f" When {'each commit comes' if each else 'the commit comes'} from this"
                f" task, the task has landed, so run ultraclose.py set {REF} landed."
                " When another commit made the change, such as the commit of a task"
                " that covers this task, close the task: ultraclose.py set"
                f" {REF} closed --note '<evidence>'.{shut} Do not sync the task."
            )

        # name: (whether the task changes the repository of the run, and
        # whether a commit of its base branch makes the same change)
        cases = {
            "the other repository": False,
            "both repositories": True,
        }
        for name, both in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, other, env, _ = self.start(tmp, own=both)
                same(other, self.THEIRS, env)
                if both:
                    same(repo, self.FILE, env)
                status, lines = self.land(repo, env)
                self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)
                owners = [repo, other] if both else [other]
                text = " ".join(found(checkout) for checkout in owners)
                self.assertEqual(self.action(lines), text + rest(each=both))
        with tempfile.TemporaryDirectory() as tmp:
            # The first landing proposes the task only in the repository of
            # the run. A fix of the relaunch reverts the change there. It
            # also makes a change in the other repository, and a commit of
            # the base branch there makes the same change. The merge of the
            # pull request of the repository of the run did not make that
            # change. So the action leaves out that merge, and it still
            # closes the pull request.
            repo, other, env, _ = self.start(tmp, theirs=False)
            self.land(repo, env)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            launch = json.loads(ultraclose("args", REF, "--sync", "review", cwd=repo, env=env))
            wt, [theirs] = launch["task"]["wt"], launch["task"]["repos"]
            git("rm", "-q", self.FILE, cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "revert", cwd=wt, env=env)
            Path(theirs["wt"], self.THEIRS).write_text("a\n")
            git("add", self.THEIRS, cwd=theirs["wt"], env=env)
            git("commit", "-q", "--no-verify", "-m", "wip", cwd=theirs["wt"], env=env)
            Path(theirs["msg"]).write_text("fix: add the other file\n")
            same(other, self.THEIRS, env)
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)
            self.assertEqual(self.action(lines), found(other) + rest(url=URL))

    def relaunch_after_landing(self, tmp, own=True, opened=(OTHER_REPO, "")):
        """Propose the task of start, record its pull requests, and start it again.

        The own argument says whether the task changes the repository of
        the run. The opened argument names each repository whose pull
        request the run records, and the empty name stands for the
        repository of the run. Return the repository, the other
        repository, the environment, and the Workflow input of the
        relaunch.
        """
        repo, other, env, _ = self.start(tmp, own=own)
        self.land(repo, env)
        if OTHER_REPO in opened:
            flags = ("--repo", OTHER_REPO)
            ultraclose("opened", REF, self.THEIR_URL, *flags, cwd=repo, env=env)
        if own and "" in opened:
            ultraclose("opened", REF, URL, cwd=repo, env=env)
        launch = json.loads(ultraclose("args", REF, "--sync", "review", cwd=repo, env=env))
        return repo, other, env, launch

    # The pull request of the task in the other repository, and the branch
    # of that pull request.
    THEIR_URL = "https://github.com/example/x/pull/3"
    THEIR_HEAD = "fix/add-the-other-file"

    def test_relaunch_names_each_recorded_pull_request(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.relaunch_after_landing(tmp)
            status, lines = self.land(repo, env)
            self.assertEqual(status, 0, lines)
            self.assertEqual(
                lines[0],
                f"REPO {OTHER_REPO} head={self.THEIR_HEAD} base=main path={work_clone(other)}"
                f" pr={self.THEIR_URL}",
            )
            self.assertIn(
                f"The task records the pull requests {self.THEIR_URL} and {URL}. Read"
                " the state of each of them before you push its branch",
                lines[1],
            )
            self.assertEqual(lines[2:], [f"RESULT {REF} PR head={HEAD} base=main pr={URL}"])
        # The run records only the pull request of the other repository.
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.relaunch_after_landing(tmp, opened=(OTHER_REPO,))
            status, lines = self.land(repo, env)
            self.assertEqual(status, 0, lines)
            self.assertTrue(lines[0].endswith(f" pr={self.THEIR_URL}"), lines)
            self.assertIn(
                f"The task records the pull request {self.THEIR_URL}. Read its state"
                " before you push its branch, and act on that state.",
                lines[1],
            )
            self.assertEqual(lines[2:], [f"RESULT {REF} PR head={HEAD} base=main"])

    def test_landing_after_other_pull_request_merged(self):
        def merged(other, env, theirs):
            # The pull request merged before the run recorded the merge.
            tip = fetched(other, env, self.THEIR_HEAD)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)

        def reverted(other, env, theirs):
            # A fix reverted the change of the task there.
            git("rm", "-q", self.THEIRS, cwd=theirs["wt"], env=env)
            git("commit", "-q", "--no-verify", "-m", "revert", cwd=theirs["wt"], env=env)

        def reverted_without_message(other, env, theirs):
            # The fixer also removed the message of the repository, because
            # the change no longer touches it.
            reverted(other, env, theirs)
            Path(theirs["msg"]).unlink()

        read = f"Read the state of the pull request {self.THEIR_URL} of the task there"
        unrecorded = (
            "The task records no pull request there. When the remote holds an open"
            f" pull request of {self.THEIR_HEAD}, close it."
        )
        # name: (the change, the repositories whose pull request the run
        # records, the words of the action about the pull request there)
        cases = {
            "merged": (merged, (OTHER_REPO, ""), read),
            "reverted": (reverted, (OTHER_REPO, ""), read),
            "reverted without message": (reverted_without_message, (OTHER_REPO, ""), read),
            "merged without record": (merged, ("",), unrecorded),
        }
        for name, (change, opened, words) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, other, env, launch = self.relaunch_after_landing(tmp, opened=opened)
                theirs = launch["task"]["repos"][0]
                wt = theirs["wt"]
                change(other, env, theirs)
                status, lines = self.land(repo, env)
                self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)
                action = lines[-2]
                # The repository of the run still holds a change of the
                # task, so the action neither lands nor closes the task.
                self.assertIn(f"An earlier landing proposed the task in {OTHER_REPO}", action)
                self.assertIn(words, action)
                self.assertIn(f"ultraclose.py merged {REF} --repo {OTHER_REPO}", action)
                self.assertNotIn(f"set {REF} landed", action)
                self.assertNotIn(f"set {REF} closed", action)
                self.assertEqual(self.task(tmp)["state"], "approved")
                # The merged command takes the approved task, and it
                # refuses a worktree that holds a change or that git cannot
                # remove.
                flags = ("--repo", OTHER_REPO)
                before = self.task(tmp)
                Path(wt, "probe").write_text("probe\n")
                message = refused("merged", REF, *flags, cwd=repo, env=env)
                self.assertIn(f"the worktree {wt} of {REF} holds changes", message)
                self.assertEqual(self.task(tmp), before)
                Path(wt, "probe").unlink()
                git("worktree", "lock", wt, cwd=work_clone(other), env=env)
                message = refused("merged", REF, *flags, cwd=repo, env=env)
                self.assertIn(
                    f"git cannot remove the worktree {wt}, so the command changed nothing",
                    message,
                )
                self.assertEqual(self.task(tmp), before)
                self.assertTrue(Path(wt).exists())
                self.assertIn(self.THEIR_HEAD, branches(work_clone(other), env))
                git("worktree", "unlock", wt, cwd=work_clone(other), env=env)
                out = ultraclose("merged", REF, *flags, cwd=repo, env=env)
                self.assertEqual(out.splitlines()[0], f"{REF} merged in {OTHER_REPO}")
                self.assertIn(f"{REF} stays approved.", out)
                self.assertIn(f"land {REF} --next", out)
                self.assertFalse(Path(wt).exists())
                self.assertNotIn(self.THEIR_HEAD, branches(work_clone(other), env))
                task = self.task(tmp)
                self.assertEqual(task["state"], "approved")
                self.assertTrue(task["repos"][OTHER_REPO]["merged"])
                # The next landing proposes the rest of the task.
                status, lines = self.land(repo, env)
                self.assertEqual(status, 0, lines)
                self.assertEqual(lines[-1], f"RESULT {REF} PR head={HEAD} base=main pr={URL}")
                self.assertFalse(any(line.startswith("REPO ") for line in lines), lines)

    def test_landing_without_own_change_after_other_pull_request_merged(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.relaunch_after_landing(tmp, own=False)
            wt = launch["task"]["repos"][0]["wt"]
            tip = fetched(other, env, self.THEIR_HEAD)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            self.land(repo, env)
            ultraclose("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
            # The task holds no change in the repository of the run, and its
            # pull request in the other repository merged.
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)
            self.assertIn(f"its pull request in {OTHER_REPO} merged", lines[-2])
            self.assertIn(f"Run ultraclose.py set {REF} landed", lines[-2])
            self.assertNotIn("closed", lines[-2])
            ultraclose("set", REF, "landed", cwd=repo, env=env)
            self.assertEqual(self.task(tmp)["state"], "landed")
            self.assertFalse(Path(launch["task"]["wt"]).exists())
            self.assertFalse(Path(wt).exists())

    def test_landing_proposes_other_repository_after_own_change_went(self):
        def merged(repo, env, task):
            # The user merged the pull request of the repository of the run
            # before the pull request of the other repository.
            tip = fetched(repo, env, HEAD)
            git("merge", "-q", "--squash", tip, cwd=repo, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=repo, env=env)

        def reverted(repo, env, task):
            # A fix reverted the change of the task in the repository of the
            # run.
            git("rm", "-q", self.FILE, cwd=task["wt"], env=env)
            git("commit", "-q", "--no-verify", "-m", "revert", cwd=task["wt"], env=env)

        def reverted_without_message(repo, env, task):
            # The fixer also removed the message of the repository of the
            # run, because the change no longer touches it.
            reverted(repo, env, task)
            Path(task["dir"], "msg.txt").unlink()

        cases = {
            "merged": merged,
            "reverted": reverted,
            "reverted without message": reverted_without_message,
        }
        for name, change in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, other, env, launch = self.relaunch_after_landing(tmp)
                wt, theirs = launch["task"]["wt"], launch["task"]["repos"][0]["wt"]
                change(repo, env, launch["task"])
                # The relaunch adds a commit in the other repository.
                Path(theirs, "c.txt").write_text("c\n")
                git("add", "-A", cwd=theirs, env=env)
                git("commit", "-q", "--no-verify", "-m", "more", cwd=theirs, env=env)
                status, lines = self.land(repo, env)
                self.assertEqual((status, lines[-1]), (0, f"RESULT {REF} PR"), lines)
                self.assertEqual(
                    lines[0],
                    f"REPO {OTHER_REPO} head={self.THEIR_HEAD} base=main path={work_clone(other)}"
                    f" pr={self.THEIR_URL}",
                )
                # The other repository still holds a change, so the action
                # neither lands nor closes the task.
                action = lines[-2]
                self.assertIn(
                    f"An earlier landing proposed the task in {repo} on the branch"
                    f" {HEAD}, which now holds no change against main.",
                    action,
                )
                self.assertIn(f"Read the state of {URL} with mcp__github__pull_request_read", action)
                self.assertIn(f"run ultraclose.py merged {REF}, which lands the task", action)
                self.assertNotIn(f"set {REF} landed", action)
                self.assertNotIn(f"set {REF} closed", action)
                task = self.task(tmp)
                self.assertEqual(task["state"], "proposed")
                self.assertEqual((task["branch"], task["pr"]), (HEAD, URL))
                # The status command asks for no push of the branch there.
                # It repeats the steps of the action, so that a new session
                # closes the pull request there.
                after = (
                    f"and push nothing to {HEAD}. After the other pull requests"
                    f" merge, run merged {REF}, which lands the task | t"
                )
                lines = ultraclose("status", cwd=repo, env=env).splitlines()
                self.assertIn(
                    f"proposed {REF} holds no change on {HEAD}. Close its pull"
                    f" request {URL} when it is open, {after}",
                    lines,
                )
                # A task that records no pull request there has the branch
                # named in place of the pull request.
                run = Path(tmp, "run")
                saved = Path(run, "state.json").read_text()
                st = json.loads(saved)
                del st["tasks"][REF]["pr"]
                Path(run, "state.json").write_text(json.dumps(st, indent=1))
                lines = ultraclose("status", cwd=repo, env=env).splitlines()
                self.assertIn(
                    f"proposed {REF} holds no change on {HEAD}. Close an open pull"
                    f" request of {HEAD}, {after}",
                    lines,
                )
                Path(run, "state.json").write_text(saved)
                # The landing removed the worktree, so the merged command can
                # delete the branch.
                self.assertFalse(Path(wt).exists())
                self.assertIn(HEAD, branches(work_clone(repo), env))
                tip = fetched(other, env, self.THEIR_HEAD)
                git("merge", "-q", "--squash", tip, cwd=other, env=env)
                git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
                out = ultraclose("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
                self.assertIn(f"main holds the change of the branch {HEAD} of {REF} in {repo}.", out)
                self.assertIn(f"Otherwise run ultraclose.py merged {REF}, which lands the task", out)
                self.assertEqual(ultraclose("merged", REF, cwd=repo, env=env), LANDED)
                self.assertEqual(self.task(tmp)["state"], "landed")
                self.assertNotIn(HEAD, branches(work_clone(repo), env))

    def test_landing_names_branch_of_dropped_repository_without_pull_request(self):
        with tempfile.TemporaryDirectory() as tmp:
            # The run records only the pull request of the other repository.
            repo, other, env, launch = self.relaunch_after_landing(tmp, opened=(OTHER_REPO,))
            wt = launch["task"]["wt"]
            git("rm", "-q", self.FILE, cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "revert", cwd=wt, env=env)
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (0, f"RESULT {REF} PR"), lines)
            self.assertTrue(lines[0].startswith(f"REPO {OTHER_REPO} head={self.THEIR_HEAD} "), lines)
            self.assertIn(
                f"So a pull request of {HEAD} merged, or the task no longer changes"
                f" {repo}. The task records no pull request there. When the remote"
                f" holds an open pull request of {HEAD}, close it. After the pull"
                " requests of the REPO lines merge",
                lines[-2],
            )
            self.assertNotIn("pull_request_read, and close it", lines[-2])

    def test_merged_takes_approved_task_only_while_no_landing_runs(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.relaunch_after_landing(tmp)
            wt = launch["task"]["repos"][0]["wt"]
            lock = Path(tmp, "run", "land.lock")
            flags = ("--repo", OTHER_REPO)
            # The pull request of the other repository merged before the run
            # recorded the merge, so the landing leaves the task approved.
            tip = fetched(other, env, self.THEIR_HEAD)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)
            before = self.task(tmp)
            # A landing holds the landing lock of its run.
            with open(lock, "w") as held:
                fcntl.flock(held, fcntl.LOCK_EX)
                message = refused("merged", REF, *flags, cwd=repo, env=env)
            self.assertIn(
                f"{REF} is approved, and a landing holds the landing lock of the run",
                message,
            )
            self.assertIn("The command changed nothing", message)
            self.assertEqual(self.task(tmp), before)
            self.assertTrue(Path(wt).exists())
            self.assertIn(self.THEIR_HEAD, branches(work_clone(other), env))
            out = ultraclose("merged", REF, *flags, cwd=repo, env=env)
            self.assertIn(f"{REF} stays approved.", out)
            self.assertFalse(Path(wt).exists())
        # The merged command takes a proposed task while a landing of
        # another task holds the lock, because no landing takes a proposed
        # task.
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp)
            self.land(repo, env)
            tip = fetched(other, env, self.THEIR_HEAD)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            with open(Path(tmp, "run", "land.lock"), "w") as held:
                fcntl.flock(held, fcntl.LOCK_EX)
                out = ultraclose("merged", REF, *flags, cwd=repo, env=env)
            self.assertEqual(out.splitlines()[0], f"{REF} merged in {OTHER_REPO}")

    def test_landing_that_waits_for_lock_reads_merge_of_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.relaunch_after_landing(tmp)
            wt = launch["task"]["repos"][0]["wt"]
            run = Path(tmp, "run")
            tip = fetched(other, env, self.THEIR_HEAD)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            queued = in_session(env, "queued")
            p = None
            try:
                with open(run / "land.lock", "w") as held:
                    fcntl.flock(held, fcntl.LOCK_EX)
                    p = subprocess.Popen(
                        [sys.executable, str(SCRIPT), "land", REF],
                        cwd=repo,
                        env=queued,
                        stdout=subprocess.PIPE,
                        stderr=subprocess.PIPE,
                        text=True,
                    )
                    # The landing saves the state of the run when it sets its
                    # task to approved, and the state then records its
                    # session. Then the landing waits for the lock.
                    deadline = time.monotonic() + 60
                    while state_of(run).get("session") != "queued":
                        self.assertIsNone(p.poll(), "the landing ended before the wait")
                        self.assertLess(time.monotonic(), deadline, "the landing did not start")
                        time.sleep(0.05)
                    # The merged command records the merge in the other
                    # repository before the landing takes the lock. It removes
                    # the worktree and the branch of the task there.
                    clone = work_clone(other)
                    git("worktree", "remove", wt, cwd=clone, env=env)
                    git("branch", "-q", "-D", self.THEIR_HEAD, cwd=clone, env=env)
                    with open(run / "state.lock", "w") as saved:
                        fcntl.flock(saved, fcntl.LOCK_EX)
                        st = state_of(run)
                        entry = st["tasks"][REF]["repos"][OTHER_REPO]
                        entry["merged"] = git("rev-parse", "main", cwd=other, env=env)
                        Path(run, "state.json").write_text(json.dumps(st, indent=1))
                output, error = p.communicate(timeout=60)
            finally:
                if p and p.poll() is None:
                    p.kill()
                    p.wait()
            self.assertEqual(p.returncode, 0, (output, error))
            lines = output.splitlines()
            # The landing proposes the rest of the task. Its RESULT line
            # names the work clone of the repository of the run.
            result = f"RESULT {REF} PR head={HEAD} base=main path={work_clone(repo)} pr={URL}"
            self.assertEqual(lines[-1], result)
            self.assertFalse(any(line.startswith("REPO ") for line in lines), lines)

    def start_in_two_other_repositories(self, tmp):
        """Start a run whose task changes the repository of the run, OTHER_REPO, and y.

        Each worktree of the task holds a commit, and the task directory
        holds the message of each repository. The pull request branch of
        each other repository NAME is fix/change-NAME. Return the
        repository, the main checkout of each other repository by name,
        and the environment.
        """
        repo, other, env = self.make_run(tmp)
        second = Path(tmp, "repos", "y")
        git("init", "-q", "-b", "main", str(second), cwd=tmp, env=env)
        git("commit", "-q", "--allow-empty", "-m", "init", cwd=second, env=env)
        ultraclose("config", "--repo", "y=main", cwd=repo, env=env)
        rows = {OTHER_REPO: [self.THEIRS], "y": ["y.txt"]}
        triage(tmp, repo, env, {"ref": REF, "repos": rows})
        task = json.loads(ultraclose("next", cwd=repo, env=env))[0]["task"]
        # (the worktree, the file that the task changes there, the message
        # file, the subject of the message)
        changes = [(task["wt"], self.FILE, Path(task["dir"], "msg.txt"), self.SUBJECT)]
        for o in task["repos"]:
            changes.append((o["wt"], f"{o['name']}.txt", Path(o["msg"]), f"fix: change {o['name']}"))
        for wt, file, msg, subject in changes:
            Path(wt, file).write_text("a\n")
            git("add", "-A", cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "wip", cwd=wt, env=env)
            msg.write_text(subject + "\n")
        return repo, {OTHER_REPO: other, "y": second.resolve()}, env

    def test_pin_text_names_each_merged_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, others, env = self.start_in_two_other_repositories(tmp)
            status, lines = self.land(repo, env)
            self.assertEqual(status, 0, lines)
            commits = {}
            for name, path in others.items():
                tip = fetched(path, env, f"fix/change-{name}")
                git("merge", "-q", "--squash", tip, cwd=path, env=env)
                git("commit", "-q", "--no-verify", "-m", "squash", cwd=path, env=env)
                commits[name] = git("rev-parse", "main", cwd=path, env=env)
                out = ultraclose("merged", REF, "--repo", name, cwd=repo, env=env)
                if name == OTHER_REPO:
                    # The text about the pins waits for the last merge, so
                    # that one sync moves each pin.
                    self.assertEqual(
                        out.splitlines(),
                        [f"{REF} merged in {OTHER_REPO}", f"{REF} waits for the merge of its pull requests in y"],
                    )
            self.assertIn(f"needs a pin to a commit of {OTHER_REPO} or y,", out)
            for name, commit in commits.items():
                self.assertIn(
                    f"The branch main of {name} held the merge at {commit} when the run recorded it.",
                    out,
                )

    def test_merged_of_approved_task_gives_pin_text_after_last_other_merge(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, others, env = self.start_in_two_other_repositories(tmp)
            status, lines = self.land(repo, env)
            self.assertEqual(status, 0, lines)
            ultraclose("args", REF, "--sync", "review", cwd=repo, env=env)
            # The pull request of x merged before the run recorded the merge,
            # so the landing of the relaunch ends in EMPTY there.
            other = others[OTHER_REPO]
            tip = fetched(other, env, f"fix/change-{OTHER_REPO}")
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            status, lines = self.land(repo, env)
            self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} EMPTY"), lines)
            # The pull request of y still waits, so the text about the pins
            # waits for its merge, and one sync moves each pin.
            out = ultraclose("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
            self.assertEqual(
                out.splitlines(),
                [
                    f"{REF} merged in {OTHER_REPO}",
                    f"{REF} stays approved, and it waits for the merge of its pull"
                    f" requests in y. Land the task again: ultraclose.py land {REF} --next",
                ],
            )
            self.assertEqual(self.task(tmp)["state"], "approved")
            # The next landing proposes y and the repository of the run.
            status, lines = self.land(repo, env)
            self.assertEqual(status, 0, lines)
            self.assertTrue(lines[0].startswith("REPO y head=fix/change-y "), lines)
            self.assertTrue(lines[-1].startswith(f"RESULT {REF} PR head={HEAD} "), lines)
            tip = fetched(others["y"], env, "fix/change-y")
            git("merge", "-q", "--squash", tip, cwd=others["y"], env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=others["y"], env=env)
            out = ultraclose("merged", REF, "--repo", "y", cwd=repo, env=env)
            self.assertIn(f"args {REF} --sync", out)
            self.assertIn(f"needs a pin to a commit of {OTHER_REPO} or y,", out)

    def test_merged_of_other_repository_takes_proposed_or_approved_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.relaunch_after_landing(tmp)
            # The relaunch runs, so its agents work in the worktrees.
            message = refused("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
            self.assertIn(
                f"{REF} is inflight, and the merged command takes only a proposed task"
                " or an approved task",
                message,
            )
            # Without --repo, the command takes only a proposed task.
            ultraclose("set", REF, "approved", cwd=repo, env=env)
            message = refused("merged", REF, cwd=repo, env=env)
            self.assertIn(f"{REF} is approved, and the merged command takes only a proposed task.", message)
            self.assertEqual(self.task(tmp)["state"], "approved")

    def test_pull_request_of_run_merges_last(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp)
            self.land(repo, env)
            other_head = "fix/add-the-other-file"
            other_url = "https://github.com/example/x/pull/3"
            out = ultraclose("opened", REF, other_url, "--repo", OTHER_REPO, cwd=repo, env=env)
            # The branch of the repository of the run still waits for its push.
            self.assertEqual(
                out,
                f"{REF} proposed in {OTHER_REPO} {other_url}\nACTION Push the next"
                f" branch of {REF} and open its pull request, as"
                f" {REFERENCES / 'repositories.md'} says. ultraclose.py status names"
                " the branch.\n",
            )
            lines = ultraclose("status", cwd=repo, env=env).splitlines()
            self.assertIn(f"proposed {REF} in {OTHER_REPO} waits for the merge of {other_url} | t", lines)
            # The pull request of the repository of the run waits for the
            # pull request of the other repository.
            tip = fetched(repo, env, HEAD)
            git("merge", "-q", "--squash", tip, cwd=repo, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=repo, env=env)
            message = refused("merged", REF, cwd=repo, env=env)
            self.assertIn(f"records no merge in {OTHER_REPO}", message)
            self.assertIn(HEAD, branches(work_clone(repo), env))
            # The merge of the other pull request lets it land.
            tip = fetched(other, env, other_head)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            out = ultraclose("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
            self.assertEqual(out.splitlines()[0], f"{REF} merged in {OTHER_REPO}")
            self.assertIn(f"args {REF} --sync", out)
            self.assertNotIn(other_head, branches(work_clone(other), env))
            self.assertEqual(self.task(tmp)["state"], "proposed")
            message = refused("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
            self.assertIn("merged already", message)
            out = ultraclose("merged", REF, cwd=repo, env=env)
            self.assertEqual(out, LANDED)
            self.assertEqual(self.task(tmp)["state"], "landed")
            self.assertIn(f"{REF} --status done", aven_edits(env))

    def test_merge_of_other_repository_lands_task_without_own_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.start(tmp, own=False)
            self.land(repo, env)
            message = refused("merged", REF, cwd=repo, env=env)
            self.assertIn(f"proposed no pull request in the repository {repo}", message)
            other_head = "fix/add-the-other-file"
            tip = fetched(other, env, other_head)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            out = ultraclose("merged", REF, "--repo", OTHER_REPO, cwd=repo, env=env)
            lines = out.splitlines()
            self.assertEqual(lines[:2], [f"{REF} merged in {OTHER_REPO}", f"{REF} landed"])
            # No pin in the repository of the run names the commit that the
            # merge made, so the command says how to add one.
            sync = f"ultraclose.py args {REF} --sync '<each merged commit and each pin to move>'"
            self.assertIn(f"The task proposed no pull request in {repo}.", lines[2])
            self.assertIn(sync, lines[2])
            commit = git("rev-parse", "main", cwd=other, env=env)
            self.assertIn(f"The branch main of {OTHER_REPO} held the merge at {commit}", lines[2])
            # The task landed, so the landing removes its work in the
            # repository of the run.
            self.assertFalse(Path(launch["task"]["wt"]).exists())
            self.assertNotIn(f"task/{REF}", branches(work_clone(repo), env))
            # The sync starts the landed task again in the repository of the
            # run alone, because the change in the other repository merged.
            relaunch = json.loads(ultraclose("args", REF, "--sync", "pin", cwd=repo, env=env))
            self.assertNotIn("repos", relaunch["task"])
            self.assertEqual(relaunch["task"]["resume"]["sync"], "pin")
            self.assertTrue(Path(relaunch["task"]["wt"]).exists())
            self.assertEqual(self.task(tmp)["state"], "inflight")

    def test_set_closed_removes_work_in_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.start(tmp, own=False, theirs=False)
            wt = launch["task"]["repos"][0]["wt"]
            ultraclose(*set_args(REF, "closed"), cwd=repo, env=env)
            self.assertFalse(Path(wt).exists())
            self.assertNotIn(f"task/{REF}", branches(work_clone(other), env))

    def test_set_noted_names_branch_and_clone_of_each_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, launch = self.start(tmp)
            ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)
            # The note names the work clone of each repository, which holds
            # the branch.
            want = NOTE
            for path in (repo, other):
                want += branch_note(path, f"task/{REF}")
                self.assertIn(f"task/{REF}", branches(work_clone(path), env))
            self.assertEqual(aven_notes(env), [(REF, want)])

    def test_next_refuses_leftover_work_in_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env = self.make_run(tmp)
            # An earlier run left a branch of the task in the work clone of
            # the other repository, with a commit that main lacks. The work
            # clone is bare, so git commit-tree makes the commit.
            clone = cloned(other, env)
            tree = ("commit-tree", "-p", "main", "-m", "earlier", "main^{tree}")
            git("branch", f"task/{REF}", git(*tree, cwd=clone, env=env), cwd=clone, env=env)
            triage(tmp, repo, env, {"ref": REF, "repos": {OTHER_REPO: []}})
            message = refused("next", cwd=repo, env=env)
            self.assertIn(f"the branch task/{REF} in {clone}, 1 commit ahead of main", message)
            # No landing proposed that branch as a pull request.
            message = refused("leftover", REF, "--pr", f"{OTHER_REPO}=merged", cwd=repo, env=env)
            self.assertIn(
                f"{REF} has no branch that a landing proposed as a pull request in"
                f" {OTHER_REPO}, so the command takes no --pr flag for it",
                message,
            )
            self.assertIn(f"task/{REF}", branches(clone, env))
            out = ultraclose("leftover", REF, cwd=repo, env=env)
            self.assertIn(f"renamed the branch task/{REF} in {clone} to kept/{REF}-", out)
            self.assertEqual(len(json.loads(ultraclose("next", cwd=repo, env=env))), 1)

    def test_leftover_moves_pull_request_branch_of_other_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, other, env, _ = self.start(tmp)
            self.land(repo, env)
            other_head = "fix/add-the-other-file"
            # The new run leaves the proposed task in the earlier run, and
            # it records the branch of each pull request of the task.
            flags = ("--target", "pr", "--repo", f"{OTHER_REPO}=main", "--force")
            run = str(Path(tmp, "second"))
            out = ultraclose("init", "--run", run, *flags, cwd=repo, env=env)
            lines = out.splitlines()
            self.assertIn(f"{REF} {HEAD}", lines)
            self.assertIn(f"{REF} {other_head} repo={other}", lines)
            triage(tmp, repo, env, {"ref": REF, "repos": {OTHER_REPO: []}})
            message = " ".join(refused("next", cwd=repo, env=env).split())
            # The text names the work clone, which holds the branch.
            clone = work_clone(other)
            self.assertIn(f"the branch {other_head} in {clone} that a landing proposed", message)
            self.assertIn("--pr NAME=STATE", message)
            # The command takes one flag per branch of a pull request.
            message = refused("leftover", REF, "--pr", "none", cwd=repo, env=env)
            self.assertIn("only with the --pr flag", message)
            # The pull request of the other repository merged, and the pull
            # request of the repository of the run never opened.
            tip = fetched(other, env, other_head)
            git("merge", "-q", "--squash", tip, cwd=other, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=other, env=env)
            pr = ("--pr", "none", "--pr", f"{OTHER_REPO}=merged")
            out = ultraclose("leftover", REF, *pr, cwd=repo, env=env)
            self.assertIn(f"deleted the branch {other_head} in {clone}, whose change main holds", out)
            self.assertIn(f"renamed the branch {HEAD} to kept/{REF}-", out)
            self.assertIn("has no leftover work", out)
            self.assertNotIn(other_head, branches(clone, env))
            self.assertEqual(state_of(Path(run))["tasks"][REF]["state"], "pending")

    def test_init_moves_task_only_with_its_repository(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = launchable_repo(tmp)
            other_repo(tmp, env)
            earlier = in_session(env, "first")
            first = Path(tmp, "first").resolve()
            script = earlier_skill(tmp)
            flags = ("--target", "pr", "--repo", f"{OTHER_REPO}=main")
            ultraclose("init", "--run", str(first), *flags, cwd=repo, env=earlier, script=script)
            triage(tmp, repo, earlier, {"ref": REF, "repos": {OTHER_REPO: []}})
            ultraclose("next", cwd=repo, env=earlier, script=script)
            # A run of another session and another version of the skill
            # moves its unfinished tasks to the new run.
            later = in_session(env, "second")
            run = str(Path(tmp, "run"))
            message = refused("init", "--run", run, "--target", "pr", cwd=repo, env=later)
            self.assertIn(f"lacks the flags --repo {OTHER_REPO}=main", message)
            ultraclose("init", "--run", run, *flags, cwd=repo, env=later)
            self.assertIn(REF, state_of(Path(run))["tasks"])


class SetTest(LandCase):
    """The set command also sets the aven task of a task that it notes,
    closes, or lands.

    It adds the note of a noted task and of a closed task to the aven
    task. LeftoverTest covers the worktree and the branch that the
    command removes for a noted task and for a closed task.
    """

    def worktree(self, repo):
        """The worktree of the task of start_task."""
        return task_worktree(repo)

    def test_sets_aven_task(self):
        # The task of start_task is active in aven.
        # name: (the state, the status that the aven task gets, the note
        # that the aven task gets, whether the note also names the branch)
        cases = {
            "a noted task": ("noted", "todo", NOTE, True),
            "a closed task": ("closed", "done", NOTE, False),
            "a landed task": ("landed", "done", None, False),
            "a pending task": ("pending", None, None, False),
        }
        for name, (task_state, status, note, named) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                if named:
                    note += branch_note(repo, f"task/{REF}")
                ultraclose(*set_args(REF, task_state), cwd=repo, env=env)
                self.assertEqual(self.task_states(tmp), {REF: task_state})
                edits = [f"{REF} --status {status}"] if status else []
                self.assertEqual(aven_edits(env), [f"{REF} --status active", *edits])
                self.assertEqual(aven_notes(env), [(REF, note)] if note else [])

    def test_noted_and_closed_require_note(self):
        missing = [[], ["--note", ""], ["--note", "  "]]
        for task_state in ("noted", "closed"):
            with self.subTest(task_state), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                for flags in missing:
                    message = refused("set", REF, task_state, *flags, cwd=repo, env=env)
                    self.assertIn(f"the state {task_state} takes a note", message)
                    self.assertIn("Pass --note TEXT", message)
                # A refusal changes neither the run nor the aven task.
                self.assertEqual(self.task_states(tmp), {REF: "inflight"})
                self.assertEqual(aven_edits(env), [f"{REF} --status active"])
                self.assertEqual(aven_notes(env), [])
                self.assertTrue(self.worktree(repo).exists())

    def test_other_states_take_no_note(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            for task_state in ("pending", "inflight", "approved", "proposed", "landed"):
                with self.subTest(task_state):
                    set_note = ("set", REF, task_state, "--note", NOTE)
                    message = refused(*set_note, cwd=repo, env=env)
                    self.assertIn(
                        "--note applies only to the states noted and closed", message
                    )
            self.assertEqual(self.task_states(tmp), {REF: "inflight"})
            self.assertEqual(aven_notes(env), [])

    def test_note_of_noted_task_names_branch_clone_and_pull_request(self):
        with tempfile.TemporaryDirectory() as tmp:
            # The run proposed the task, and the user closed the pull
            # request.
            repo, env = self.start_task(tmp, "--target", "pr")
            self.add_other(tmp, repo, env)
            self.land(repo, env)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)
            # A task that never started has no branch to name.
            ultraclose(*set_args(self.OTHER, "noted"), cwd=repo, env=env)
            opened = f" The pull request of that branch is {URL}."
            self.assertEqual(
                aven_notes(env),
                [
                    (REF, NOTE + branch_note(repo, HEAD) + opened),
                    (self.OTHER, NOTE),
                ],
            )

    def test_closed_names_pull_request_that_it_did_not_close(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            self.land(repo, env)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            out = ultraclose(*set_args(REF, "closed"), cwd=repo, env=env)
            self.assertEqual(
                out.splitlines(),
                [
                    f"{REF} closed",
                    f"{REF} records the pull request {URL}, which the command did"
                    " not close",
                ],
            )

    def test_failed_aven_command_changes_no_run(self):
        # name: the file that makes a command of the aven stub fail
        cases = {"aven edit fails": "edit.fails", "aven note fails": "note.fails"}
        for name, fails in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                before = state_of(Path(tmp, "run"))
                Path(env["AVEN_ANSWERS"], fails).touch()
                message = refused(*set_args(REF, "noted"), cwd=repo, env=env)
                self.assertIn(f"aven {fails.split('.')[0]} {REF}", message)
                self.assertEqual(state_of(Path(tmp, "run")), before)
                self.assertEqual(aven_notes(env), [])
                self.assertTrue(self.worktree(repo).exists())
                # The command passes after aven answers again, and the
                # aven task gets one note.
                Path(env["AVEN_ANSWERS"], fails).unlink()
                ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)
                self.assertEqual(len(aven_notes(env)), 1)
                self.assertEqual(aven_edits(env)[-1], f"{REF} --status todo")

    def test_landed_removes_work_that_base_branch_holds(self):
        branch = f"task/{REF}"
        # name: (whether the base branch gains the change, whether the
        # worktree is dirty, the lines before the last line, whether the
        # worktree remains, whether the branch remains). WT stands for
        # the path of the worktree.
        cases = {
            "the base branch holds the change": (True, False, [], False, False),
            "the base branch lacks the change": (
                False,
                False,
                [f"kept the branch {branch}, whose change main lacks"],
                False,
                True,
            ),
            "a worktree with a file that git does not track": (
                True,
                True,
                [f"kept dirty worktree {WT}"],
                True,
                True,
            ),
        }
        for name, (merges, dirty, printed, keeps_wt, keeps_branch) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                wt = self.worktree(repo)
                if merges:
                    tip = fetched(repo, env, branch)
                    git("merge", "-q", "--squash", tip, cwd=repo, env=env)
                    git("commit", "-q", "-m", "squash", cwd=repo, env=env)
                if dirty:
                    Path(wt, "probe.txt").write_text("probe\n")
                out = ultraclose("set", REF, "landed", cwd=repo, env=env)
                want = [line.replace(WT, str(wt)) for line in printed]
                self.assertEqual(out.splitlines(), [*want, f"{REF} landed"])
                self.assertEqual(wt.exists(), keeps_wt)
                self.assertEqual(branch in branches(work_clone(repo), env), keeps_branch)
                self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
                self.assertEqual(self.task_states(tmp), {REF: "landed"})

    def test_landed_keeps_branch_that_git_cannot_delete(self):
        # The base branch holds the change of the task branch, and a
        # second worktree has the task branch checked out. So git refuses
        # to delete the branch.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            branch, other = f"task/{REF}", Path(tmp, "other").resolve()
            clone = work_clone(repo)
            tip = fetched(repo, env, branch)
            git("merge", "-q", "--squash", tip, cwd=repo, env=env)
            git("commit", "-q", "-m", "squash", cwd=repo, env=env)
            wt = str(self.worktree(repo))
            git("worktree", "remove", "--force", wt, cwd=clone, env=env)
            git("worktree", "add", "-q", str(other), branch, cwd=clone, env=env)
            lines = ultraclose("set", REF, "landed", cwd=repo, env=env).splitlines()
            # The command ends after the refusal, and the task lands.
            self.assertEqual(len(lines), 2, lines)
            self.assertTrue(
                lines[0].startswith(
                    f"kept the branch {branch}, which git cannot delete: "
                ),
                lines,
            )
            self.assertIn(str(other), lines[0])
            self.assertEqual(lines[1], f"{REF} landed")
            self.assertIn(branch, branches(clone, env))
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
            self.assertEqual(self.task_states(tmp), {REF: "landed"})

    def test_noted_prints_each_task_that_waits_for_noted_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            self.add_other(tmp, repo, env, after=[REF])
            stuck = f"stuck {self.OTHER} waits for noted {REF} | t"
            out = ultraclose(*set_args(REF, "noted"), cwd=repo, env=env)
            self.assertEqual(out.splitlines(), [f"{REF} noted", stuck])
            # The status command prints the same line.
            self.assertIn(stuck, ultraclose("status", cwd=repo, env=env).splitlines())
            out = ultraclose(*set_args(self.OTHER, "noted"), cwd=repo, env=env)
            self.assertEqual(out.splitlines(), [f"{self.OTHER} noted"])


class LandActionTest(LandCase):
    """A landing prints the action that its result asks for.

    The ACTION line comes right before the RESULT line. The action names
    the cause that the script can tell from the run, such as a second
    failure of one task, and the command that the orchestrator runs.
    """

    # The action that syncs the task.
    SYNC = (
        f"Sync the task: relaunch it with ultraclose.py args {REF} --sync"
        " '<reason and failing output>', and land it again after its Workflow"
        " ends approved or landable."
    )
    # The commands that an action names for a task that must not land again.
    SYNC_COMMAND = f"ultraclose.py args {REF} --sync '<reason and failing output>'"
    NOTE_COMMAND = f"ultraclose.py set {REF} noted --note '<reason>'"
    # The action for a main checkout that an agent or a hook changed. The
    # format argument is the main checkout.
    CHECKOUT = (
        "An agent or a hook changed the main checkout {}. Stop landing, find"
        " the cause, and repair the checkout before the next landing."
    )

    def worktree(self, repo):
        """The worktree of the task of start_task."""
        return task_worktree(repo)

    def failures(self, tmp):
        """The count of the failed landings of the task, by reason."""
        return state_of(Path(tmp, "run"))["tasks"][REF].get("failures", {})

    def failed(self, repo, env, result):
        """Land the task, which must fail with the result. Return the lines."""
        status, lines = self.land(repo, env, timeout=60)
        self.assertEqual((status, lines[-1]), (2, f"RESULT {REF} {result}"), lines)
        return lines

    def test_each_result_has_action(self):
        self.assertEqual(sorted(load_script().ACTIONS), sorted(land_results()))

    def test_action_of_landed_task(self):
        launch = (
            "Launch one Workflow per object of the list that follows the RESULT line"
        )
        run_next = (
            "Run ultraclose.py next, which starts each task that this landing"
            " lets start."
        )
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            _, lines = self.land(repo, env, "--next")
            action = self.action(lines)
            self.assertTrue(action.startswith(launch), action)
            self.assertIn("run ultraclose.py next", action)
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            _, lines = self.land(repo, env)
            self.assertEqual(self.action(lines), run_next)
        # The action of a proposed task also names the push.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            _, lines = self.land(repo, env)
            push = (
                f" Then push the branch {HEAD} and open its pull request, as"
                f" {REFERENCES / 'pull-requests.md'} says."
            )
            self.assertEqual(self.action(lines), run_next + push)
            # The relaunch of the proposed task lands with the pull
            # request that the task records.
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            ultraclose("args", REF, "--sync", "a conflict", cwd=repo, env=env)
            _, lines = self.land(repo, env, "--next")
            action = self.action(lines)
            self.assertTrue(action.startswith(launch), action)
            self.assertIn(
                f"The task records the pull request {URL}. Read its state before"
                " you push",
                action,
            )
            self.assertNotIn("open its pull request", action)

    def test_action_repairs_each_failed_command_in_order_of_reports(self):
        # A landing that commits reports each failed command in the order
        # in which the commands ran. The action gives the repairs in the
        # same order, before the rest of the action of the result.
        act = load_script().ACTIONS["OK"]
        facts = {
            **landing_facts("OK"),
            "next": False,
            "unremoved": "worktree",
            "undeleted": True,
            "open": True,
        }
        self.assertEqual(
            act(facts),
            kept_worktree("WT", "GIT")
            + KEPT_BRANCH.format(FIRST_REMOVE, "GIT")
            + STILL_OPEN
            + RUN_NEXT,
        )
        # git deleted its record of the worktree, so no worktree keeps
        # the branch.
        facts["unremoved"] = "directory"
        self.assertEqual(
            act(facts),
            kept_directory("WT")
            + KEPT_BRANCH.format(FIRST_REPAIR, "GIT")
            + STILL_OPEN
            + RUN_NEXT,
        )

    def test_actions_quote_paths_and_branches_of_commands(self):
        # The orchestrator runs each command of an action in a shell. Each
        # path holds a space, and each path and each branch name holds a
        # quote and a command substitution. Each command of the action
        # still passes each of them as one argument.
        wt, repo = "/a b'$(c)/t-REF", "/a b'$(c)"
        other_wt, other = "/x y'$(z)/t-REF", "/x y'$(z)"
        br, base, onto = "task/a'$(b)", "dev'$(d)", "trunk'$(t)"
        kept = {
            "name": "x",
            "path": other,
            "wt": other_wt,
            "head": "feat/x",
            "url": "",
            "unremoved": "worktree",
        }
        # name: (result, facts that differ from the facts of the result,
        # argument lists of the commands that the action gives)
        cases = {
            "worktree that git keeps": (
                "OK",
                {"unremoved": "worktree", "undeleted": True},
                [
                    ["git", "worktree", "remove", "--force", wt],
                    ["rm", "-rf", wt],
                    ["git", "branch", "-q", "-D", br],
                ],
            ),
            "directory of worktree that stays": (
                "OK",
                {"unremoved": "directory"},
                [["rm", "-rf", wt]],
            ),
            "worktree in another repository that git keeps": (
                "PR",
                {"others": [kept]},
                [
                    ["git", "worktree", "remove", "--force", other_wt],
                    ["rm", "-rf", other_wt],
                ],
            ),
            "missing worktree": (
                "NOWORKTREE",
                {"has_branch": True},
                [["git", "worktree", "add", wt, br]],
            ),
            "change that the base branch holds": (
                "EMPTY",
                {"own": True},
                [["git", "log", "--oneline", base]],
            ),
            "changes that base branches of several repositories hold": (
                "EMPTY",
                {"own": True, "owners": [[repo, base], [other, onto]]},
                [
                    ["git", "-C", repo, "log", "--oneline", base],
                    ["git", "-C", other, "log", "--oneline", onto],
                ],
            ),
            "branch without change of its own": (
                "EMPTY",
                {"own": False},
                [["git", "-C", wt, "reset", "-q", "--hard", base]],
            ),
            "branches without change of their own": (
                "EMPTY",
                {"own": False, "resets": [[wt, base], [other_wt, onto]]},
                [
                    ["git", "-C", wt, "reset", "-q", "--hard", base],
                    ["git", "-C", other_wt, "reset", "-q", "--hard", onto],
                ],
            ),
            "commits of branch with task ref": (
                "LOGHASREF",
                {},
                [["cd", wt], ["git", "merge-base", base, "HEAD"]],
            ),
        }
        script = load_script()
        for name, (code, more, commands) in cases.items():
            with self.subTest(name):
                facts = {
                    **landing_facts(code),
                    "wt": wt,
                    "repo": repo,
                    "branch": br,
                    "base": base,
                    "resets": None,
                    "resumes": False,
                    "dropped": None,
                    **more,
                }
                action = script.ACTIONS[code](facts)
                for command in commands:
                    self.assertIn(shlex.join(command), action)

    def test_action_of_missing_worktree_and_branch_quotes_reason(self):
        # The reason of the sync names the worktree and the branch. The
        # worktree holds a quote, and the sync command still passes the
        # reason as one argument.
        wt, br = "/a b'$(c)/t-REF", "task/a'$(b)"
        facts = {
            **landing_facts("NOWORKTREE"),
            "wt": wt,
            "branch": br,
            "has_branch": False,
            "resumes": True,
        }
        action = load_script().ACTIONS["NOWORKTREE"](facts)
        [command] = re.findall(r"Sync the task with (.*) The relaunch", action)
        *start, reason = shlex.split(command)
        self.assertEqual(start, ["ultraclose.py", "args", REF, "--sync"])
        self.assertTrue(
            reason.startswith(f"The landing found neither the worktree {wt} nor"),
            reason,
        )

    def test_action_deletes_only_directory_of_worktree(self):
        # The path of the worktree holds a space. A shell splits an
        # unquoted path at the space, so rm -rf then deletes the
        # directory that the first word names. It also deletes the path
        # that the second word names relative to the shell. The quoted
        # command deletes only the directory of the worktree.
        with tempfile.TemporaryDirectory() as tmp:
            wt = Path(tmp, "a b", f"t-{REF}")
            first, second = Path(tmp, "a"), Path(tmp, "b", f"t-{REF}")
            for path in (wt, first, second):
                path.mkdir(parents=True)
            facts = {
                **landing_facts("OK"),
                "next": False,
                "unremoved": "directory",
                "wt": str(wt),
            }
            action = load_script().ACTIONS["OK"](facts)
            [command] = re.findall(r"with (rm -rf .*)\. Run ultraclose\.py", action)
            subprocess.run(["sh", "-c", command], cwd=tmp, check=True)
            self.assertFalse(wt.exists())
            self.assertTrue(first.exists())
            self.assertTrue(second.exists())

    def test_action_of_ref_in_commit_message_quotes_paths(self):
        # The orchestrator runs the command of the action in a shell. The
        # path of the worktree and the path of the message hold a space
        # and a quote, and the base branch holds a quote. The command
        # still makes the one commit.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp, "a b'$(c)")
            root.mkdir()
            wt, env = launchable_repo(root)
            with_identity(tmp, env)
            base = "dev'$(d)"
            git("branch", base, cwd=wt, env=env)
            git("switch", "-q", "-c", f"task/{REF}", cwd=wt, env=env)
            Path(wt, "a.txt").write_text("a\n")
            git("add", "a.txt", cwd=wt, env=env)
            commit = ("commit", "-q", "--no-verify")
            git(*commit, "-m", f"wip\n\nFor {REF}.", cwd=wt, env=env)
            git(*commit, "--allow-empty", "-m", "wip", cwd=wt, env=env)
            msg = Path(root, "run dir", "tasks", REF, "msg.txt")
            msg.parent.mkdir(parents=True)
            message = "feat: add a file\n\nAdd a file to the repository."
            msg.write_text(message + "\n")
            facts = {
                **landing_facts("LOGHASREF"),
                "wt": str(wt),
                "msg": msg,
                "base": base,
            }
            action = load_script().ACTIONS["LOGHASREF"](facts)
            self.assertIn(f"cd {shlex.quote(str(wt))} && ", action)
            self.assertIn(f" -F {shlex.quote(str(msg))}. Then land again.", action)
            [command] = re.findall(r": (cd .*)\. Then land again\.", action)
            subprocess.run(["sh", "-c", command], cwd=tmp, env=env, check=True)
            log = git("log", "--format=%B", f"{base}..HEAD", cwd=wt, env=env)
            self.assertEqual(log, message)

    def test_action_of_fault_before_check(self):
        def left_file(repo, env, wt, msg):
            Path(wt, "probe.txt").write_text("probe\n")

        def no_message(repo, env, wt, msg):
            msg.write_text("\n")

        def ref_in_message(repo, env, wt, msg):
            msg.write_text(f"feat: add a file for {REF}\n")

        def ref_in_change(repo, env, wt, msg):
            Path(wt, "b.txt").write_text(f"see {REF}\n")
            git("add", "-A", cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "wip", cwd=wt, env=env)

        def moved_base(repo, env, wt, msg):
            Path(repo, self.FILE).write_text("other\n")
            git("add", "-A", cwd=repo, env=env)
            git("commit", "-q", "--no-verify", "-m", "other", cwd=repo, env=env)

        def changed_checkout(repo, env, wt, msg):
            Path(repo, "left.txt").write_text("left\n")

        def other_branch(repo, env, wt, msg):
            git("switch", "-q", "-c", "work", cwd=repo, env=env)

        # name: (the fault, the result, the action). WT stands for the
        # worktree, MSG for the file of the commit message, and REPO for
        # the main checkout.
        cases = {
            "a file that an agent left": (
                left_file,
                "WTDIRTY",
                "The worktree WT holds changes that the task branch lacks. Delete"
                " probe files and built binaries there, commit real changes with"
                " git add -A and git commit --no-verify, and land again.",
            ),
            "no commit message": (
                no_message,
                "NOMSG",
                "MSG does not exist or holds no text. Relaunch the task with"
                f" ultraclose.py args {REF} --sync '<a reason that asks for the"
                " commit message of the whole change>'. The sync agent then"
                " writes the message, and a reviewer checks it. Land the task"
                " again after its Workflow ends approved or landable.",
            ),
            "a task ref in the commit message": (
                ref_in_message,
                "MSGHASREF",
                "Remove each task ref from MSG, and land again.",
            ),
            "a task ref in the change": (
                ref_in_change,
                "REFINDIFF",
                "Remove each task ref from the lines that the change adds in WT,"
                " commit with git add -A and git commit --no-verify, and land"
                " again.",
            ),
            "a base branch that moved": (
                moved_base,
                "CONFLICT",
                f"The base branch main moved under the task. {self.SYNC}",
            ),
            "a changed main checkout": (
                changed_checkout,
                "DIRTY",
                self.CHECKOUT.format("REPO"),
            ),
            "a main checkout on another branch": (
                other_branch,
                "NOTBASE",
                self.CHECKOUT.format("REPO"),
            ),
        }
        for name, (fault, result, action) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                wt = self.worktree(repo)
                msg = Path(tmp, "run", "tasks", REF, "msg.txt").resolve()
                fault(repo, env, wt, msg)
                lines = self.failed(repo, env, result)
                want = action.replace("WT", str(wt)).replace("MSG", str(msg))
                self.assertEqual(self.action(lines), want.replace("REPO", str(repo)))
                self.assertEqual(self.failures(tmp), {result: 1})

    def test_action_of_squash_that_stopped_landing_left(self):
        # SIGTERM stops the first landing during its commit hook, as when
        # the shell of a foreground Bash call that started the landing with
        # & exits. The squash of the task remains staged in the main
        # checkout, and the next landing ends with DIRTY. That landing can
        # be of another task.
        if signal.getsignal(signal.SIGTERM) == signal.SIG_IGN:
            self.skipTest("the caller of the test ignores SIGTERM")

        def gen_file(tmp, repo, env):
            # A file that the hook wrote before the stop.
            Path(repo, "gen.txt").unlink()

        def staged_file(tmp, repo, env):
            # A file that an agent staged after the stop.
            Path(repo, "other.txt").write_text("other\n")
            git("add", "other.txt", cwd=repo, env=env)

        def committed(tmp, repo, env):
            # The landing stopped after its commit and before it deleted
            # the ref of its squash. Then an agent left a file.
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=repo, env=env)
            Path(repo, "junk.txt").write_text("junk\n")

        def other_task(tmp, repo, env):
            # The second task becomes ready, and its landing comes next.
            self.add_other(tmp, repo, env)
            self.assertEqual(self.next_refs(repo, env), [self.OTHER])
            wt = task_worktree(repo, self.OTHER)
            Path(wt, "b.txt").write_text("b\n")
            git("add", "-A", cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "wip", cwd=wt, env=env)
            msg = Path(tmp, "run", "tasks", self.OTHER, "msg.txt")
            msg.write_text("feat: add another file\n")

        # name: (the hook writes, the test changes, git status, the task
        # that lands next, the action says, the test repairs). The hook
        # writes before it hangs, and the test changes the main checkout
        # after the stop. The test repairs the main checkout before it
        # runs the command of the action. An action of None is the action
        # of a changed checkout.
        cases = {
            "the squash alone": (
                "",
                None,
                [f"A  {self.FILE}"],
                REF,
                "The main checkout holds no other change.",
                None,
            ),
            "the squash and a file of the hook": (
                "echo gen >gen.txt; ",
                None,
                [f"A  {self.FILE}", "?? gen.txt"],
                REF,
                "The main checkout also holds changes that the squash did not"
                " stage",
                gen_file,
            ),
            "the squash and a file of an agent": (
                "",
                staged_file,
                [f"A  {self.FILE}", "A  other.txt"],
                REF,
                None,
                None,
            ),
            "the squash and a landing of another task": (
                "",
                other_task,
                [f"A  {self.FILE}"],
                self.OTHER,
                "The main checkout holds no other change.",
                None,
            ),
            "a committed squash and a file of an agent": (
                "",
                committed,
                ["?? junk.txt"],
                REF,
                None,
                None,
            ),
        }
        for name, case in cases.items():
            writes, change, status, lands, opening, repair = case
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                hook = f'test -e "$RAN" || {{ touch "$RAN"; {writes}{self.HANG}; }}'
                repo, env = self.start_task(tmp, hook=hook)
                p = subprocess.Popen(
                    [sys.executable, str(SCRIPT), "land", REF],
                    cwd=repo,
                    env=env,
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                )
                try:
                    process = self.hung_process(env)
                    p.send_signal(signal.SIGTERM)
                    p.wait(timeout=60)
                finally:
                    p.kill()
                    p.wait()
                self.assert_ended(process)
                if change:
                    change(tmp, repo, env)
                self.assertEqual(
                    git("status", "--porcelain", cwd=repo, env=env).splitlines(),
                    status,
                )
                landing = subprocess.run(
                    [sys.executable, str(SCRIPT), "land", lands],
                    cwd=repo,
                    env=env,
                    check=False,
                    capture_output=True,
                    text=True,
                    timeout=60,
                )
                lines = landing.stdout.splitlines()
                self.assertEqual(
                    (landing.returncode, lines[-1]), (2, f"RESULT {lands} DIRTY"), lines
                )
                tasks = state_of(Path(tmp, "run"))["tasks"]
                self.assertEqual(tasks[lands].get("failures"), {"DIRTY": 1})
                action = self.action(lines)
                if not opening:
                    # The index holds more than the squash, or it equals
                    # HEAD, so the action does not blame the earlier
                    # landing.
                    self.assertEqual(action, self.CHECKOUT.format(repo))
                    continue
                br = f"task/{REF}"
                self.assertTrue(
                    action.startswith(
                        f"An earlier landing stopped during its squash of {br},"
                    ),
                    action,
                )
                self.assertIn(
                    f"the change of {br} staged in the main checkout {repo}.",
                    action,
                )
                self.assertIn(f" {opening}", action)
                discard = " && ".join(
                    shlex.join(cmd)
                    for cmd in (
                        ["git", "-C", str(repo), "reset", "-q", "--hard"],
                        [
                            "git", "-C", str(repo),
                            "update-ref", "-d", f"refs/ultraclose/{br}",
                        ],
                    )
                )
                ending = f" with {discard}, and land again in a background Bash call."
                # A landing of another task says to land the stopped task
                # again, because nothing else reports that its landing did
                # not finish.
                again = (
                    f" The landing of the task of {br} did not finish, so land"
                    " that task again too."
                )
                if lands != REF:
                    ending += again
                else:
                    self.assertNotIn(again, action)
                self.assertTrue(action.endswith(ending), action)
                if repair:
                    repair(tmp, repo, env)
                subprocess.run(["sh", "-c", discard], cwd=tmp, env=env, check=True)
                self.assertEqual(git("status", "--porcelain", cwd=repo, env=env), "")
                self.assertEqual(
                    git("for-each-ref", "refs/ultraclose", cwd=repo, env=env), ""
                )
                self.assert_landed(repo, env, self.land(repo, env))

    def test_action_of_commit_that_did_not_record_staged_tree(self):
        # name: (the hook, the files of the first commit of main)
        cases = {
            # Each run of the hook drops the file of the task from the
            # index. Both commits record the same tree, but that tree lacks
            # a staged path. The hook also stages a file beyond the squash,
            # which the landing keeps only when every staged path remains.
            "a removed staged path": (
                "git rm -q --cached a.txt; echo gen >gen.txt; git add gen.txt",
                {},
            ),
            # Each run of the hook drops a file of the base branch that
            # the squash left alone. The change of the hook touches only
            # paths beyond the squash, but it removes a staged path.
            "a removed path beyond the squash": (
                "git rm -q --cached b.txt",
                {"b.txt": "b\n"},
            ),
            # Each run of the hook writes another content to the file of
            # the task. So the second commit records another tree than the
            # first one.
            "a change of the task file that differs on each run": (
                'echo ran >>"$RAN"; cp "$RAN" a.txt; git add a.txt',
                {},
            ),
        }
        for name, (hook, base) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, hook=hook, base=base)
                landing = self.land(repo, env)
                self.assert_failed(repo, env, landing, "TREEMISMATCH")
                self.assertEqual(self.action(landing[1]), self.CHECKOUT.format(repo))
                self.assertEqual(
                    git("ls-tree", "--name-only", "HEAD", cwd=repo, env=env),
                    "\n".join(base),
                )

    def test_action_of_commit_hook_that_moves_head(self):
        # The post-commit hook commits a file beyond the squash on top of
        # the commit of the landing. The tree of HEAD then differs from
        # the staged tree only in that file, but the landing commit no
        # longer sits on HEAD. The commit of the hook runs the hook
        # again, so the hook stops when it finds the file that records
        # its run.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            hook = Path(repo, ".git", "hooks", "post-commit")
            hook.write_text(
                "#!/bin/sh\n"
                '[ -e "$RAN" ] && exit 0\n'
                'echo ran >"$RAN"\n'
                "echo gen >gen.txt\n"
                "git add gen.txt\n"
                "git commit -q --no-verify -m gen\n"
            )
            hook.chmod(0o755)
            landing = self.land(repo, env)
            self.assert_failed(repo, env, landing, "TREEMISMATCH")
            self.assertEqual(self.action(landing[1]), self.CHECKOUT.format(repo))

    def test_note_after_second_sync_that_fails_for_same_reason(self):
        # The base branch holds another content of the file of the task,
        # so each landing ends in CONFLICT.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            Path(repo, self.FILE).write_text("other\n")
            git("add", "-A", cwd=repo, env=env)
            git("commit", "-q", "--no-verify", "-m", "other", cwd=repo, env=env)
            moved = f"The base branch main moved under the task. {self.SYNC}"
            # A sync follows the first failure and the second failure.
            for _ in range(2):
                self.assertEqual(self.action(self.failed(repo, env, "CONFLICT")), moved)
            self.assertEqual(
                self.action(self.failed(repo, env, "CONFLICT")),
                f"{moved} The task has ended in CONFLICT 3 times. When the last"
                " two syncs of the task failed for the same reason, note the"
                f" task in place of another sync: {self.NOTE_COMMAND}.",
            )
            self.assertEqual(self.failures(tmp), {"CONFLICT": 3})

    def test_action_of_down_service(self):
        repair = " Repair the service and land again. Do not sync the task."
        with tempfile.TemporaryDirectory() as tmp:
            # The service is down before the landing starts.
            repo, env = self.start_task(tmp, "--health", self.HEALTH)
            for _ in range(2):
                self.assertEqual(
                    self.action(self.failed(repo, env, "HEALTHFAIL")),
                    "The health command failed before the merge, so a service"
                    f" that the check or a commit hook requires is down.{repair}",
                )
            # The run counts no landing that the service kept from its start.
            self.assertEqual(self.failures(tmp), {})
        with tempfile.TemporaryDirectory() as tmp:
            # Each check stops the service.
            repo, env = self.start_task(
                tmp, "--check", self.STOP, "--health", self.HEALTH
            )
            Path(env["ENGINE"]).touch()
            self.assertEqual(
                self.action(self.failed(repo, env, "HEALTHFAIL")),
                "The health command failed after the check failed, so a service"
                f" stopped during the check.{repair}",
            )
            Path(env["ENGINE"]).touch()
            log = Path(tmp, "run").resolve() / "logs" / f"{REF}.check.log"
            self.assertEqual(
                self.action(self.failed(repo, env, "HEALTHFAIL")),
                "The health command failed after a failed step of this task 2"
                f" times. Do not land the task again. Read {log}. When the log"
                " shows that the change causes the failure, such as with a test"
                " that stops the service, sync the task with that log as the"
                f" reason: {self.SYNC_COMMAND}. Otherwise note the task:"
                f" {self.NOTE_COMMAND}.",
            )
            self.assertEqual(self.failures(tmp), {"HEALTHFAIL": 2})

    def test_landing_names_failure_of_environment(self):
        # name: (the step whose log holds the line, the line, the cause)
        cases = {
            "a test that the kernel killed": (
                "check",
                "signal: killed",
                "a lack of memory",
            ),
            "a process that the shell reports as killed": (
                "check",
                "sh: line 1: 4242 Killed go test ./...",
                "a lack of memory",
            ),
            "the exit status of a killed process": (
                "commit",
                "FAIL app/store [exit status 137]",
                "a lack of memory",
            ),
            "a full disk": (
                "commit",
                "write /tmp/go-build/b001: No space left on device",
                "a full disk",
            ),
            # The line is only part of the output of a failed test. So the
            # action also says what to do for a fault in the change.
            "a failed test that reports a killed process": (
                "check",
                'run_test.go:42: got error "signal: killed", want "deadline"',
                "a lack of memory",
            ),
        }
        for name, (step, line, cause) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                fails = f"echo 'ok app/api'; echo '{line}'; echo 'FAIL'; exit 1"
                if step == "check":
                    repo, env = self.start_task(tmp, "--check", fails)
                else:
                    repo, env = self.start_task(tmp, hook=fails)
                result = f"{step.upper()}FAIL"
                landing = self.land(repo, env)
                self.assert_failed(repo, env, landing, result)
                # The output names the line after the end of the log.
                named = f"the log of the {step} names {cause}: {line}"
                self.assertEqual(self.detail(landing[1])[-2:], ["FAIL", named])
                log = Path(tmp, "run").resolve() / "logs" / f"{REF}.{step}.log"
                self.assertEqual(
                    self.action(landing[1]),
                    f"A line of {log} names {cause}, and the output quotes that"
                    " line before this ACTION line. When that line shows why the"
                    f" {step} failed, the environment stopped the {step}. In that"
                    " case, repair the environment and land again, and do not"
                    " sync the task. When that line is only part of the output of"
                    " a failed test, such as a test that reports a killed process,"
                    " find the cause in the failing output, and act on it as"
                    f" {REFERENCES / 'landing.md'} says for {result}.",
                )
                # The second failure of the task with the same cause.
                self.assertEqual(
                    self.action(self.failed(repo, env, result)),
                    f"The log of the {step} names {cause}, and this is failed"
                    " landing 2 of the task with that cause. Do not land the task"
                    f" again. Read {log}. When the log shows that the change"
                    " causes the failure, such as with a test that fills the"
                    " memory or the disk, or with a failed test whose output only"
                    " quotes such a line, sync the task with that log as the"
                    f" reason: {self.SYNC_COMMAND}. Otherwise note the task:"
                    f" {self.NOTE_COMMAND}.",
                )
                self.assertEqual(self.failures(tmp), {cause: 2})

    def test_failed_step_whose_log_names_no_failure_of_environment(self):
        # The log holds words that look like a killed process.
        fails = "echo 'FAIL: TestKilledWorker (exit status 1)'; exit 1"
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--check", fails)
            log = Path(tmp, "run").resolve() / "logs" / f"{REF}.check.log"
            action = (
                "The check failed, which does not show that the task must change."
                f" Find the cause in the failing output and in {log}. Act on that"
                f" cause as {REFERENCES / 'landing.md'} says for CHECKFAIL."
            )
            lines = self.failed(repo, env, "CHECKFAIL")
            self.assertEqual(self.action(lines), action)
            self.assertEqual(
                self.detail(lines), ["FAIL: TestKilledWorker (exit status 1)"]
            )
            self.assertEqual(
                self.action(self.failed(repo, env, "CHECKFAIL")),
                f"{action} The task has ended in CHECKFAIL 2 times.",
            )
            self.assertEqual(self.failures(tmp), {"CHECKFAIL": 2})

    def test_environment_failure_reads_whole_log(self):
        script = load_script()
        # name: (the lines of the log, what the function returns)
        cases = {
            "no line names a failure": (["ok", "FAIL app", "exit status 1"], None),
            "a line far from the end of the log": (
                ["signal: killed", *["ok"] * 100],
                ("a lack of memory", "signal: killed"),
            ),
            "the first line that names a failure": (
                ["cp: No space left on device", "Killed"],
                ("a full disk", "cp: No space left on device"),
            ),
            "a failed allocation": (
                ["fork: Cannot allocate memory"],
                ("a lack of memory", "fork: Cannot allocate memory"),
            ),
            "the status of make": (
                ["make: *** [Makefile:4: test] Error 137"],
                ("a lack of memory", "make: *** [Makefile:4: test] Error 137"),
            ),
            "a word that holds the marker": (["TestKilledWorker", "Error 1375"], None),
        }
        for name, (lines, want) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                log = Path(tmp, "step.log")
                log.write_text("\n".join(lines) + "\n")
                self.assertEqual(script.environment_failure(log), want)

    def test_action_of_stopped_step(self):
        with tempfile.TemporaryDirectory() as top:
            tmp, repo, env, _, (status, lines) = self.land_hung(
                top, "--check", self.HANG
            )
            result = f"RESULT {REF} CHECKTIMEOUT"
            self.assertEqual((status, lines[-1]), (2, result), lines)
            log = Path(tmp, "run").resolve() / "logs" / f"{REF}.check.log"
            action = (
                "The landing stopped the check, which does not show that the task"
                f" must change. Find the cause in the last lines of {log}. Act on"
                f" that cause as {REFERENCES / 'landing.md'} says for"
                " CHECKTIMEOUT, before you start another landing."
            )
            self.assertEqual(self.action(lines), action)
            self.assert_ended(self.hung_process(env))
            # The second landing stops the step after the same step
            # timeout. On a loaded host, that stop might end the step
            # before the step records its process. The action is the same
            # in both cases, so the test reads no process of this landing.
            self.assertEqual(
                self.action(self.failed(repo, env, "CHECKTIMEOUT")),
                f"{action} The task has ended in CHECKTIMEOUT 2 times. When the"
                " log ends at the same place as in the earlier landing, do not"
                " land the task again. Sync the task with the log when the log"
                f" shows that the change causes the wait: {self.SYNC_COMMAND}."
                f" Otherwise note the task: {self.NOTE_COMMAND}.",
            )

    def test_action_of_missing_worktree(self):
        # The worktree of the task disappears after its review.
        # name: whether the branch of the task remains
        cases = {"the branch stays": True, "the branch is gone as well": False}
        for name, keeps in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp)
                wt, branch = self.worktree(repo), f"task/{REF}"
                clone = work_clone(repo)
                git("worktree", "remove", "--force", str(wt), cwd=clone, env=env)
                if not keeps:
                    git("branch", "-q", "-D", branch, cwd=clone, env=env)
                landing = self.land(repo, env)
                self.assert_failed(repo, env, landing, "NOWORKTREE")
                action = self.action(landing[1])
                lost = (
                    "The worktree of the task went missing after its review, and"
                    " the run records no commit of the task on main. Run git"
                    f" worktree prune in the clone {clone}."
                )
                self.assertEqual(self.task_states(tmp), {REF: "approved"})
                self.assertEqual(self.failures(tmp), {"NOWORKTREE": 1})
                if keeps:
                    add = shlex.join(("git", "worktree", "add", str(wt), branch))
                    self.assertEqual(
                        action,
                        f"{lost} Then run {add} there, record the repair in"
                        " notes.md, and land the task again.",
                    )
                    git("worktree", "prune", cwd=clone, env=env)
                    git("worktree", "add", "-q", str(wt), branch, cwd=clone, env=env)
                    self.assert_landed(repo, env, self.land(repo, env))
                else:
                    self.assertEqual(
                        action,
                        f"{lost} The branch {branch} is gone as well, so relaunch"
                        f" the task with ultraclose.py args {REF}. The relaunch"
                        " starts from main at the implementer. Land the task after"
                        " its Workflow ends approved or landable.",
                    )
                    git("worktree", "prune", cwd=clone, env=env)
                    launch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
                    self.assertNotIn("resume", launch["task"])

    def killed_at(self, tmp, env, command):
        """An environment in which a git command ends the land command.

        A git wrapper comes first on the PATH of the environment. For a
        git command whose first arguments are the words of the command
        text, the wrapper sends SIGKILL to the process that runs git, and
        it exits without running git. So a landing stops at that command,
        as a landing that a signal ends between two of its steps does.
        """
        wrapper = Path(tmp, "wrapper")
        wrapper.mkdir()
        real = shutil.which("git", path=env["PATH"])
        args = " ".join(f"${n}" for n in range(1, len(command.split()) + 1))
        (wrapper / "git").write_text(
            "#!/bin/sh\n"
            f'if [ "{args}" = "{command}" ]; then\n'
            "  kill -KILL $PPID\n"
            "  exit 1\n"
            "fi\n"
            f'exec "{real}" "$@"\n'
        )
        (wrapper / "git").chmod(0o755)
        return {**env, "PATH": f"{wrapper}{os.pathsep}{env['PATH']}"}

    def test_landing_after_landing_that_stopped_before_task_landed(self):
        # A signal ends the first landing before it deletes the branch.
        # So that landing records its commit, removes the worktree, and
        # then stops, and the task remains approved.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            killed = self.killed_at(tmp, env, "branch -q -D")
            status, lines = self.land(repo, killed)
            self.assertEqual(status, -signal.SIGKILL, lines)
            self.assertEqual(
                git("log", "-1", "--format=%s", cwd=repo, env=env), self.SUBJECT
            )
            self.assertEqual(self.task_states(tmp), {REF: "approved"})
            self.assertFalse(self.worktree(repo).exists())
            commit = git("rev-parse", "--short", "HEAD", cwd=repo, env=env)
            self.assertEqual(
                self.action(self.failed(repo, env, "NOWORKTREE")),
                f"An earlier landing recorded the commit {commit} of the task on"
                " main, removed the worktree, and then stopped. The task has"
                f" landed. Run ultraclose.py set {REF} landed, which sets the"
                " aven task to done.",
            )
            # The base branch holds the change of the branch, so the
            # command deletes the branch.
            out = ultraclose("set", REF, "landed", cwd=repo, env=env)
            self.assertEqual(out.splitlines(), [f"{REF} landed"])
            self.assertEqual(branches(work_clone(repo), env), ["main"])
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
            self.assertIn(ENDED, ultraclose("status", cwd=repo, env=env).splitlines())

    def test_relaunch_drops_commit_of_earlier_landing(self):
        # The first landing lands the task and records its commit. The
        # relaunch starts a new attempt, whose commit the base branch
        # lacks, and the worktree of that attempt disappears.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            self.assert_landed(repo, env, self.land(repo, env))
            self.assertIn("commit", state_of(Path(tmp, "run"))["tasks"][REF])
            ultraclose("args", REF, cwd=repo, env=env)
            self.assertNotIn("commit", state_of(Path(tmp, "run"))["tasks"][REF])
            wt, branch = self.worktree(repo), f"task/{REF}"
            Path(wt, "b.txt").write_text("b\n")
            git("add", "-A", cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "wip", cwd=wt, env=env)
            clone = work_clone(repo)
            git("worktree", "remove", "--force", str(wt), cwd=clone, env=env)
            add = shlex.join(("git", "worktree", "add", str(wt), branch))
            self.assertEqual(
                self.action(self.failed(repo, env, "NOWORKTREE")),
                "The worktree of the task went missing after its review, and the"
                " run records no commit of the task on main. Run git worktree"
                f" prune in the clone {clone}. Then run {add} there, record"
                " the repair in notes.md, and land the task again.",
            )

    def test_landing_after_landing_that_stopped_before_it_removed_worktree(self):
        # A signal ends the first landing before it removes the worktree.
        # So that landing records its commit and then stops, and the task
        # remains approved with its worktree and its branch.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            killed = self.killed_at(tmp, env, "worktree remove --force")
            status, lines = self.land(repo, killed)
            self.assertEqual(status, -signal.SIGKILL, lines)
            self.assertEqual(
                git("log", "-1", "--format=%s", cwd=repo, env=env), self.SUBJECT
            )
            self.assertEqual(self.task_states(tmp), {REF: "approved"})
            self.assertTrue(self.worktree(repo).exists())
            commit = git("rev-parse", "--short", "HEAD", cwd=repo, env=env)
            landed = f"ultraclose.py set {REF} landed"
            # A second landing of the task has nothing to commit.
            self.assertEqual(
                self.action(self.failed(repo, env, "EMPTY")),
                f"An earlier landing of the task recorded the commit {commit} on"
                " main, and then it stopped before it removed the worktree. The"
                f" task has landed. Run {landed}, which sets the aven task to"
                " done and removes the worktree and the branch. Do not sync the"
                " task.",
            )
            out = ultraclose("set", REF, "landed", cwd=repo, env=env)
            self.assertEqual(out.splitlines(), [f"{REF} landed"])
            self.assertFalse(self.worktree(repo).exists())
            self.assertEqual(branches(work_clone(repo), env), ["main"])
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")
            self.assertIn(ENDED, ultraclose("status", cwd=repo, env=env).splitlines())

    def test_action_of_change_that_base_branch_holds(self):
        close = f"ultraclose.py set {REF} closed --note '<evidence>'"
        landed = f"ultraclose.py set {REF} landed"
        found = (
            "A commit of main made the change of the task. Find that commit,"
            " such as with git log --oneline main -- <file> for a file of the"
            " task. When the commit comes from this task, the task has landed,"
            f" so run {landed}."
        )
        other = (
            " When another commit made the change, such as the commit of a task"
            f" that covers this task, close the task: {close}."
        )
        with tempfile.TemporaryDirectory() as tmp:
            # Another commit of the base branch adds the file of the task.
            repo, env = self.start_task(tmp)
            Path(repo, self.FILE).write_text("a\n")
            git("add", "-A", cwd=repo, env=env)
            git("commit", "-q", "--no-verify", "-m", "other", cwd=repo, env=env)
            self.assertEqual(
                self.action(self.failed(repo, env, "EMPTY")),
                f"{found}{other} Do not sync the task.",
            )
        with tempfile.TemporaryDirectory() as tmp:
            # The pull request of the task merges during its relaunch.
            repo, env = self.start_task(tmp, "--target", "pr")
            self.land(repo, env)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            ultraclose("args", REF, "--sync", "a conflict", cwd=repo, env=env)
            tip = fetched(repo, env, HEAD)
            git("merge", "-q", "--squash", tip, cwd=repo, env=env)
            git("commit", "-q", "--no-verify", "-m", "squash", cwd=repo, env=env)
            self.assertEqual(
                self.action(self.failed(repo, env, "EMPTY")),
                f"{found} The merge of the pull request {URL} of the task is such"
                " a commit, so read the state of that pull request with"
                f" mcp__github__pull_request_read.{other} Close the pull request"
                f" {URL} first when it is open. Do not sync the task.",
            )
            # The task has landed, and the base branch holds its change.
            ultraclose("set", REF, "landed", cwd=repo, env=env)
            self.assertEqual(branches(work_clone(repo), env), ["main"])
            self.assertFalse(self.worktree(repo).exists())
            self.assertEqual(aven_edits(env)[-1], f"{REF} --status done")

    def test_action_of_branch_without_change_of_its_own(self):
        def unchanged(branch):
            """The start of the action for a branch without a change."""
            return (
                f"{branch} holds no change of its own. Read the summary and the"
                " notes of the Workflow result of the task. When they say that"
                " the task does not need a change, close the task: ultraclose.py"
                f" set {REF} closed --note '<evidence>'."
            )

        def reset(wt):
            """The part of the action that resets the task branch."""
            steps = shlex.join(("git", "-C", str(wt), "reset", "-q", "--hard", "main"))
            return (
                f" Otherwise run {steps}, and relaunch the task with ultraclose.py"
                f" args {REF}."
            )

        # The relaunch of a proposed task removes the file that the commit
        # of its pull request added. The action closes the pull request
        # with the task. The push of the reset branch replaces the branch
        # of the pull request on the remote.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp, "--target", "pr")
            self.land(repo, env)
            ultraclose("opened", REF, URL, cwd=repo, env=env)
            ultraclose("args", REF, "--sync", "a conflict", cwd=repo, env=env)
            wt = self.worktree(repo)
            git("rm", "-q", self.FILE, cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "undo", cwd=wt, env=env)
            self.assertEqual(
                self.action(self.failed(repo, env, "EMPTY")),
                f"{unchanged(HEAD)} Close the pull request {URL} first when it is"
                f" open.{reset(wt)} The remote holds the branch of that pull"
                " request, so set force_with_lease on the next push. Do not sync"
                " the task.",
            )
        # The second commit of the task branch removes the file that the
        # first commit added.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env = self.start_task(tmp)
            wt = self.worktree(repo)
            git("rm", "-q", self.FILE, cwd=wt, env=env)
            git("commit", "-q", "--no-verify", "-m", "undo", cwd=wt, env=env)
            self.assertEqual(
                self.action(self.failed(repo, env, "EMPTY")),
                f"{unchanged(f'task/{REF}')}{reset(wt)} Do not sync the task.",
            )
            # After the reset, the relaunch starts at the implementer.
            git("reset", "-q", "--hard", "main", cwd=wt, env=env)
            launch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            self.assertNotIn("resume", launch["task"])
            self.assertEqual(
                self.action(self.failed(repo, env, "EMPTY")),
                f"{unchanged(f'task/{REF}')} Otherwise note the task, which has"
                f" ended in EMPTY 2 times: {self.NOTE_COMMAND}. Do not sync the"
                " task.",
            )

    def test_slow_steps(self):
        script = load_script()
        # name: (the time of each step, the median of each step, the slow
        # steps)
        cases = {
            "more than twice the median and a minute longer": (
                {"check": 200, "commit": 81},
                {"check": 90, "commit": 20},
                ["check", "commit"],
            ),
            "twice the median": ({"check": 180}, {"check": 90}, []),
            "a minute longer than the median": ({"commit": 80}, {"commit": 20}, []),
            "less than a minute longer than twice the median": (
                {"commit": 70},
                {"commit": 20},
                [],
            ),
            "a step without a median": ({"check": 9000}, {"commit": 20}, []),
        }
        for name, (times, typical, want) in cases.items():
            with self.subTest(name):
                self.assertEqual(script.slow_steps(times, typical), want)

    def test_landing_names_slow_step(self):
        def landing(**times):
            return {"ref": "APP-0001", "result": "OK", "times": times}

        # The check and the commit of the test take less than a second.
        # The median of a recorded step is less than zero, so that such a
        # step takes more than a minute longer than its median.
        # name: (the times of the earlier landing, the slow steps)
        cases = {
            "a slow check": ({"check": -100, "commit": 20}, ["check"]),
            "a slow commit": ({"check": 80, "commit": -100}, ["commit"]),
            "no slow step": ({"check": 80, "commit": 20}, []),
        }
        for name, (times, slow) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env = self.start_task(tmp, "--check", self.RECORD)
                state = Path(tmp, "run", "state.json")
                st = json.loads(state.read_text())
                st["landings"] = [landing(**times)]
                state.write_text(json.dumps(st))
                landing_ = self.land(repo, env)
                self.assert_landed(repo, env, landing_)
                # Each SLOW line follows the TIMES line.
                lines = landing_[1]
                at = [n for n, x in enumerate(lines) if x.startswith("TIMES ")][0]
                found = lines[at + 1 : -2]
                self.assertEqual(len(found), len(slow), lines)
                for line, step in zip(found, slow):
                    self.assertRegex(
                        line,
                        rf"^SLOW the {step} took \d+s, more than twice its median"
                        r" of -100s\. Find the cause before you start another"
                        r" landing\.",
                    )


def land_results():
    """Each result that the land command can print.

    The cmd_land function of ultraclose.py passes the result of each
    failed landing to its fail() function or to its failed_step()
    function. It passes the result of each other landing to its record()
    function.
    """
    [land] = [
        node
        for node in ast.walk(ast.parse(SCRIPT.read_text()))
        if isinstance(node, ast.FunctionDef) and node.name == "cmd_land"
    ]
    return {
        call.args[0].value
        for call in ast.walk(land)
        if isinstance(call, ast.Call)
        and isinstance(call.func, ast.Name)
        and call.func.id in ("fail", "failed_step", "record")
        and call.args
        and isinstance(call.args[0], ast.Constant)
    }


def action_commands():
    """The commands of ultraclose.py that print an ACTION line.

    Some commands call print_action() through another function. So the
    function follows the calls from the function of each command.
    """
    calls = {
        node.name: {
            call.func.id
            for call in ast.walk(node)
            if isinstance(call, ast.Call) and isinstance(call.func, ast.Name)
        }
        for node in ast.parse(SCRIPT.read_text()).body
        if isinstance(node, ast.FunctionDef)
    }
    printers = {"print_action"}
    while more := {name for name in calls if calls[name] & printers} - printers:
        printers |= more
    return {
        name.removeprefix("cmd_") for name in printers if name.startswith("cmd_")
    }


def skill_section(name):
    """The text of the section of SKILL.md with the given heading."""
    _, section = SKILL.read_text().split(f"\n## {name}\n")
    return section.split("\n## ", 1)[0]


def reference(name):
    """The text of one file of the references directory."""
    return (REFERENCES / name).read_text()


def flat_source(path):
    """The text of SKILL.md or of a script, on one line.

    A script can break a sentence between two lines of a comment or
    between the parts of a string. The function joins those lines, and
    it drops the backslash before each backtick of a template string.
    """
    text = path.read_text()
    if path.suffix != ".md":
        text = text.replace("\\`", "`")
        text = re.sub(r"[\"'`]\s*\n\s*f?[\"'`]", "", text)
        text = re.sub(r"\n\s*(?://|#)", "\n", text)
    return " ".join(text.split())


def landing_facts(code):
    """Facts of a landing with the given result, for each action of the script.

    The facts hold each key that an action reads. The landing failed
    for the first time, and the script named no cause for it.
    """
    return {
        "ref": REF,
        "base": "main",
        "branch": f"task/{REF}",
        "wt": "WT",
        "repo": "REPO",
        "git": "GIT",
        "msg": "MSG",
        "next": True,
        "code": code,
        "n": 1,
        "step": "check",
        "log": "LOG",
        "cause": "",
        "unrestored": False,
        "lock": "LOCK",
        "state": "approved",
        "commit": "",
        "has_branch": True,
        "own": True,
        "owners": None,
        "url": "",
        "head": "feat/a",
        "held": "",
        "unremoved": "",
        "undeleted": False,
        "open": False,
        "others": [],
        "name": "",
        "merged": [],
        "stopped": "",
        "squash": "",
    }


def script_constant(name):
    """The value that ultraclose.py assigns to a name at its top level."""
    [value] = [
        node.value
        for node in ast.parse(SCRIPT.read_text()).body
        if isinstance(node, ast.Assign)
        and [target.id for target in node.targets if isinstance(target, ast.Name)]
        == [name]
    ]
    return ast.literal_eval(value)


def loop_step_one():
    """The text of step 1 of the Loop section of SKILL.md."""
    _, loop = SKILL.read_text().split("\n## Loop\n")
    return loop.split("\n1. ", 1)[1].split("\n2. ", 1)[0]


class SkillTest(unittest.TestCase):
    """What SKILL.md tells the orchestrator about ultraclose.py."""

    def test_skill_survives_a_compaction(self):
        self.assertLessEqual(len(SKILL.read_bytes()), SKILL_BYTES)

    def test_help_fits_the_context_of_a_caller(self):
        # SKILL.md sends the orchestrator to the help for the commands and
        # their flags. So the help must not print the docstring.
        with tempfile.TemporaryDirectory() as tmp:
            text = ultraclose("--help", cwd=tmp, env=clean_env())
        self.assertLessEqual(len(text), 2_000)
        for command in re.findall(r"^    ([a-z]+)  ", text, re.MULTILINE):
            with self.subTest(command):
                self.assertRegex(
                    SKILL.read_text(), rf"`(?:ultraclose\.py )?{command}\b"
                )

    def test_skill_sends_orchestrator_to_action_of_each_result(self):
        # The scripts print the action of each result, and SKILL.md holds
        # no table of those actions. So SKILL.md must name the output
        # that carries the action.
        landing = " ".join(skill_section("Landing").split())
        self.assertIn("Take the action that the `ACTION` line gives.", landing)
        loop = " ".join(skill_section("Loop").split())
        self.assertIn(
            "take the action that the `action` field of the result gives.", loop
        )

    def test_skill_lists_each_command_that_prints_an_action(self):
        # The list tells the orchestrator which output holds its next step.
        _, listed = skill_section("Tools").split("\nBoth tools print what you do next")
        item = listed.split("\n- ", 2)[1]
        self.assertEqual(set(re.findall(r"`([a-z]+)`", item)), action_commands())

    def test_skill_and_script_name_the_reference_files(self):
        files = {path.name for path in REFERENCES.iterdir()}
        listed = set(re.findall(r"^\| `([a-z-]+\.md)` \|", SKILL.read_text(), re.M))
        self.assertEqual(listed, files)
        named = set(re.findall(r"reference\('([^']+)'\)", SCRIPT.read_text()))
        self.assertLessEqual({"landing.md", "pull-requests.md"}, named)
        self.assertLessEqual(named, files)

    def test_landing_file_covers_each_result_whose_action_names_it(self):
        # The action of a result names landing.md when only the failing
        # output shows the cause. The file then gives the action for each
        # cause of that result.
        script = load_script()
        sent = [
            code
            for code, action in script.ACTIONS.items()
            if str(REFERENCES / "landing.md") in action(landing_facts(code))
        ]
        self.assertEqual(
            sorted(sent), ["CHECKFAIL", "CHECKTIMEOUT", "COMMITFAIL", "COMMITTIMEOUT"]
        )
        landing = reference("landing.md")
        for code in sent:
            with self.subTest(code):
                self.assertIn(f"`{code}`", landing)

    def test_sources_name_no_other_skill(self):
        # The skills of a session change apart from this skill. So
        # SKILL.md and the scripts tell an agent to search its session
        # for the skills that cover a piece of work. They name no skill of
        # this repository. A source names a skill when the name stands
        # right before the word skill, in code font or not, or in the
        # first code span after that word in its sentence. Elsewhere the
        # same word can name something else, such as a state, a command,
        # or a tool, so the test reads only those places.
        others = sorted(
            path.name
            for path in SKILL.parent.parent.iterdir()
            if path.is_dir() and path != SKILL.parent
        )
        if not others:
            self.skipTest("no other skill sits beside this skill")
        skill = r"\b[Ss]kills?\b"
        for source in (SKILL, *sorted(REFERENCES.iterdir()), WORKFLOW, SCRIPT):
            flat = flat_source(source)
            for name in others:
                with self.subTest(source.name, skill=name):
                    word = re.escape(name)
                    forms = [
                        rf"`{word}`\s+{skill}",
                        rf"(?<![\w-]){word}\s+{skill}",
                        rf"{skill}[^.`]*`{word}`",
                    ]
                    self.assertEqual(re.findall("|".join(forms), flat), [])

    def test_loop_step_one_runs_next_after_each_set_that_frees_work(self):
        # A task that leaves the locking states frees its files, and an
        # inflight task also frees its slot. A settled task frees each
        # task that comes after it, and next starts a pending task.
        # Step 1 tells the orchestrator to skip next after each action
        # that it does not name. So the freed work waits for a wake that
        # might never come.
        locking = script_constant("LOCKING")
        freeing = {state for state in script_constant("STATES") if state not in locking}
        named = set(re.findall(r"`set <ref> ([a-z]+)`", loop_step_one()))
        self.assertEqual(freeing - named, set())

    def test_resume_file_tells_a_headless_run_to_allow_workflow(self):
        # Workflow asks the user to review each script before it runs it.
        # Nobody answers that review in a headless session, so each launch
        # fails there unless the command line allows Workflow. The flag
        # takes each later word as a tool name, so the example puts the
        # prompt before the flag.
        resume = reference("resume.md")
        self.assertIn(
            "`Review dynamic workflow before running`", " ".join(resume.split())
        )
        self.assertRegex(
            resume, r'claude -p "/aven-ultraclose[^"]*" --allowedTools Workflow\n'
        )

    def test_resume_file_tells_how_to_check_a_usage_limit(self):
        resume = " ".join(reference("resume.md").split())
        self.assertIn("## Usage limits", resume)
        self.assertIn("ultraclose.py stopped <ref> <output-file>", resume)
        self.assertIn("run `ultraclose.py next --usage-reset`", resume)
        # The reset names only the tasks that the limit stopped.
        self.assertIn("record its full command in `notes.md`", resume)
        self.assertIn("run each relaunch that you recorded in step 1", resume)
        self.assertIn("the model that the `usage limit` line names", resume)

    def test_resume_file_tells_how_to_go_on_after_an_expired_login(self):
        resume = " ".join(reference("resume.md").split())
        self.assertIn("## Expired login", resume)
        self.assertIn("Ask the user to run `/login`", resume)
        self.assertIn("run `ultraclose.py next --signed-in`", resume)

    def test_resume_file_tells_how_to_go_on_after_a_refused_launch(self):
        # A refused launch leaves its task inflight with no Workflow. The
        # resumed session keeps its id, so the session line of status does
        # not send the orchestrator to the steps for an interrupted run. So
        # resume.md gives the resume command, with the prompt before the
        # flag, and says how to launch each task whose launch failed.
        resume = reference("resume.md")
        self.assertRegex(
            resume, r'claude -p --resume <[^>]+> "[^"]*" --allowedTools Workflow\n'
        )
        prose = " ".join(resume.split())
        self.assertIn("`session` line of `ultraclose.py status`", prose)
        self.assertIn("launch each object whose launch failed again", prose)
        self.assertIn("run `ultraclose.py args <ref>` for the task", prose)
        self.assertIn("start `ultraclose.py watch` again", prose)


# The Workflow tool runs the body of close-task.js inside an async
# function, and passes it the input and an agent function. The driver
# does the same under Node with scripted agents. It reads the input and
# one result per agent label from standard input. It prints the result of
# the script and each agent call.
DRIVER_HEAD = """\
const scenario = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))
const calls = []
const scripted = async (prompt, opts) => {
  const { label, schema, model } = opts
  calls.push({ label, prompt, schema, model, options: Object.keys(opts).sort() })
  if (!(label in scenario.agents)) throw new Error(`no result for ${label}`)
  return scenario.agents[label]
}
const workflow = async (args, agent, log) => {
"""
DRIVER_TAIL = """
}
workflow(scenario.args, scripted, () => {}).then(result => {
  process.stdout.write(JSON.stringify({ result, calls }))
})
"""

FINDING = {
    "severity": "major",
    "location": "a.py:1",
    "problem": "p",
    "evidence": "e",
    "fix": "f",
    "regression": False,
}
APPROVE = {
    "verdict": "approve",
    "findings": [],
    "improves_base": True,
    "reject_reason": "",
}
CHANGES = {**APPROVE, "verdict": "changes", "findings": [FINDING]}
REJECT = {
    **CHANGES,
    "verdict": "reject",
    "improves_base": False,
    "reject_reason": "the approach cannot work",
}


def described(author):
    """The summary and the notes that one agent returns."""
    return {"summary": f"summary by {author}", "notes": f"notes by {author}"}


# The summary and the notes that the agents of an earlier launch stored,
# and the two values of a task whose agents stored nothing.
STORED = described("the earlier launch")
UNSTORED = {"summary": "", "notes": ""}
# The resume field of the input that `ultraclose.py args` prints for a
# task with one finished round, without and with --sync.
RELAUNCH = {"round": 2, "lastRound": 6, **STORED}
SYNC = {"round": 2, "lastRound": 3, "sync": "the merge conflicts", **STORED}


def defect(author):
    """The defect outside the task that one agent reports."""
    return {
        "title": f"defect by {author}",
        "type": "fix",
        "description": f"## Observed\nthe fault that {author} found",
    }


def listed(*authors):
    """The defects of the authors as the prompt of a fixer or the narrowing
    agent lists them."""
    head = "The defects outside the task that the change reports so far:\n"
    if not authors:
        return head + "none\n"
    return head + "".join(
        f"{n}. defect by {author} (fix)\n"
        f"   ## Observed\n   the fault that {author} found\n"
        for n, author in enumerate(authors, 1)
    )


IMPLEMENTED = {
    "status": "implemented",
    **described("the implementer"),
    "defects": [defect("the implementer")],
}
SYNCED = {
    "status": "synced",
    "report": "report by the sync agent",
    **described("the sync agent"),
    "defects": [defect("the sync agent")],
}
NARROWED = {
    "followups": [{"title": "t", "type": "fix", "description": "d"}],
    **described("the narrowing agent"),
    "defects": [defect("the narrowing agent")],
}


def fixed(n, gave_up=False, withdrawn=(), merge=""):
    """The result of fixer n, which reports one defect of its own.

    The withdrawn argument holds the numbers of the defects so far that
    the fixer withdraws. The merge argument holds the report on the merge
    of the base branch, or an empty text for a fixer without a merge.
    """
    return {
        "responses": [{"finding": 1, "action": "fixed", "detail": "d"}],
        "gave_up": gave_up,
        **described(f"fixer {n}"),
        "merge": merge,
        "defects": [defect(f"fixer {n}")],
        "withdrawn_defects": list(withdrawn),
    }


@unittest.skipUnless(NODE, "node is not on PATH")
class WorkflowCase(unittest.TestCase):
    """The base of each test that runs close-task.js under Node."""

    def label(self, short):
        """Turn a short label such as "fix r1" into the label of the script."""
        kind, _, rest = short.partition(" ")
        return f"{kind} {REF} {rest}".strip()

    def run_workflow(
        self,
        agents,
        rounds=6,
        resume=None,
        args=None,
        models=None,
        landing=None,
        pull=None,
    ):
        """Run close-task.js with scripted agents.

        The agents argument maps each short agent label to the result of
        that agent, in the order that the script must call them. The args
        argument holds the input of the script as `ultraclose.py` printed
        it, and the driver then runs the copy of the script that the input
        names. Without it, the input names a task outside any run, with
        the given rounds and resume field. That input holds the rounds
        field only when the rounds argument is not None, and the models
        field only when the models argument is not None. The landing
        argument holds the pr field of that input and the branch of its
        task, and the input holds neither field without it. The pull
        argument holds the pull request that the task of that input
        records, and the task holds no pr field without it. Return the
        result of the script and each agent call by short label. Each call
        holds the label, the prompt, the schema, and the sorted names of
        the options of the agent. It holds the model only when the call
        has one.
        """
        task = {
            "ref": REF,
            "title": "t",
            "wt": "/repo/wt",
            "dir": f"/run/tasks/{REF}",
        }
        if resume:
            task["resume"] = resume
        if pull:
            task["pr"] = pull
        outside = {
            "run": "/run",
            "repo": "/repo",
            "base": "main",
            "task": task,
        }
        if rounds is not None:
            outside["rounds"] = rounds
        if models is not None:
            outside["models"] = models
        if landing is not None:
            outside["pr"], task["branch"] = landing
        scenario = {
            "args": args or outside,
            "agents": {self.label(short): r for short, r in agents.items()},
        }
        script = Path(args["script"]) if args else WORKFLOW
        body = script.read_text().replace("export const meta", "const meta", 1)
        with tempfile.TemporaryDirectory() as tmp:
            driver = Path(tmp, "driver.js")
            driver.write_text(DRIVER_HEAD + body + DRIVER_TAIL)
            p = subprocess.run(
                [NODE, str(driver)],
                input=json.dumps(scenario),
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(p.returncode, 0, p.stderr)
        ran = json.loads(p.stdout)
        self.assertEqual([c["label"] for c in ran["calls"]], list(scenario["agents"]))
        return ran["result"], dict(zip(agents, ran["calls"]))

    def every_agent(self, models=None, landing=None):
        """Return one call of each agent that the script starts, by short
        label.

        The models argument holds the models field of the input, or None
        for an input without the field. The landing argument holds the pr
        field of the input and the branch of its task, or None for an
        input without the two fields.
        """
        # The first run reaches every agent except the sync agent.
        _, calls = self.run_workflow(
            {
                "impl": IMPLEMENTED,
                "review r1": CHANGES,
                "fix r1": fixed(1),
                "review final": CHANGES,
                "narrow": NARROWED,
            },
            rounds=1,
            models=models,
            landing=landing,
        )
        _, synced = self.run_workflow(
            {"sync": SYNCED, "review r2": APPROVE},
            resume=SYNC,
            models=models,
            landing=landing,
        )
        calls["sync"] = synced["sync"]
        return calls


class WorkflowRulesTest(WorkflowCase):
    """The ground rules that the prompt of every agent carries."""

    def test_every_new_task_names_a_type_out_of_the_track_issue_types(self):
        # The orchestrator files each defect and each followup with the
        # track-issue skill, which labels the task with its type.
        skill = Path(__file__).parents[2] / "track-issue" / "SKILL.md"
        title = skill.read_text().split("\n## Title\n", 1)[1].split("\n## ", 1)[0]
        listed = title.split("Pick the type from", 1)[1].split(":", 1)[0]
        types = re.findall(r"`([a-z]+)`", listed)
        self.assertIn("fix", types)
        calls = self.every_agent()
        fields = 0
        for label, call in calls.items():
            for field in ("defects", "followups"):
                item = call["schema"]["properties"].get(field, {}).get("items")
                if item is None:
                    continue
                fields += 1
                with self.subTest(label=label, field=field):
                    self.assertEqual(
                        sorted(item["required"]), ["description", "title", "type"]
                    )
                    self.assertEqual(item["properties"]["type"]["enum"], types)
                    self.assertNotIn(
                        "Conventional Commits subject",
                        item["properties"]["title"]["description"],
                    )
                    # The file command takes the description as it is, so
                    # the agent writes the summary that opens it.
                    self.assertIn(
                        "opens with a summary",
                        item["properties"]["description"]["description"],
                    )
        # The defects of the implementer, the sync agent, the fixer, and the
        # narrowing agent, and the followups of the narrowing agent.
        self.assertEqual(fields, 5)

    def test_every_agent_learns_who_handles_user_messages(self):
        calls = self.every_agent()
        self.assertEqual(
            set(calls),
            {"impl", "sync", "review r1", "fix r1", "review final", "narrow"},
        )
        # The rule says who handles a message of the user, and what a
        # relayed message does not change.
        rule = (
            "The orchestrator of this run reads and handles every message "
            "that the user sends during the run",
            "does not cancel, replace, or narrow your assignment",
        )
        for label, call in calls.items():
            with self.subTest(label):
                for sentence in rule:
                    self.assertIn(sentence, call["prompt"])

    def test_every_agent_learns_how_many_commands_to_run_at_once(self):
        calls = self.every_agent()
        self.assertEqual(
            set(calls),
            {"impl", "sync", "review r1", "fix r1", "review final", "narrow"},
        )
        # The agents of a run share the memory of one machine. The rule
        # limits the commands that one agent runs at the same time, and
        # forbids load that the agent creates. It also says how to
        # reproduce a failure that appears only under load.
        rule = (
            "Run at most two build, test, or probe commands at the same time.",
            "Never create load on the machine to reproduce a failure.",
            "do not run copies of a test at the same time with "
            "`rust-parallel`, `xargs -P`, or background jobs, and do not "
            "run a stress tool.",
            "repeat the test in sequence, or limit the test to one CPU",
        )
        for label, call in calls.items():
            with self.subTest(label):
                for sentence in rule:
                    self.assertIn(sentence, call["prompt"])

    def test_every_agent_learns_where_its_shell_commands_run(self):
        calls = self.every_agent()
        self.assertEqual(
            set(calls),
            {"impl", "sync", "review r1", "fix r1", "review final", "narrow"},
        )
        # The shell of an agent starts each command in the directory where
        # the session started, which is the main checkout. A command that
        # runs a probe script by a relative path writes its output there.
        # A script that writes its output by relative paths does too. The
        # next landing then stops with the result DIRTY. So the rule
        # names the directory of each command, and it asks for an absolute
        # path for each script and each output. Its example starts with a
        # `cd`, because the absolute paths in the command leave the
        # relative paths of the script in the main checkout.
        scratch = f"/run/tasks/{REF}/scratch"
        rule = (
            "Your shell does not keep a `cd` from one command to the next.",
            "Each command starts in the directory where your session started,"
            " which can be the main checkout /repo.",
            "A relative path in a command, such as the script that it runs or"
            " the file that a redirect writes, then names a file there, and so"
            " does each relative path that a script writes to.",
            "So start every shell command with a `cd` to the directory that it"
            f" works in, such as `cd /repo/wt && ` or `cd {scratch} && `.",
            "Name each script that you run and each file that a command writes"
            f" with an absolute path, such as `cd {scratch} && python3"
            f" {scratch}/probe.py > {scratch}/probe.out`.",
            f"Put probe files and other throwaway output in {scratch}/, never"
            " in the worktree or in the main checkout /repo.",
        )
        for label, call in calls.items():
            with self.subTest(label):
                for sentence in rule:
                    self.assertIn(sentence, call["prompt"])

    def test_merging_agents_keep_branch_name_out_of_merge_commit(self):
        # The default message of a merge names the task branch, whose
        # name holds the task ref. A pull request publishes the commit.
        merge = '`cd /repo/wt && git merge --no-verify -m "Merge main" main`'
        for label, call in self.every_agent().items():
            with self.subTest(label):
                self.assertEqual(merge in call["prompt"], label in ("sync", "fix r1"))

    def test_every_agent_learns_its_branch_and_how_the_change_lands(self):
        commits = "into one commit on main later, and that commit takes the message"
        proposes = "The orchestrator opens a pull request against main later."
        # name: (the landing argument of every_agent, the branch that the
        # rules name, the sentence that the rules hold, the sentence that
        # they leave out)
        cases = {
            "an input without the fields": (None, f"task/{REF}", commits, proposes),
            "a run that commits on its base branch": (
                (False, f"task/{REF}"),
                f"task/{REF}",
                commits,
                proposes,
            ),
            "a run that proposes pull requests": (
                (True, f"task/{REF}"),
                f"task/{REF}",
                proposes,
                commits,
            ),
            "a task whose landing named its branch": (
                (True, "fix/retry-a-timeout"),
                "fix/retry-a-timeout",
                proposes,
                commits,
            ),
        }
        for name, (landing, branch, held, left_out) in cases.items():
            calls = self.every_agent(landing=landing)
            self.assertEqual(
                set(calls),
                {"impl", "sync", "review r1", "fix r1", "review final", "narrow"},
            )
            for label, call in calls.items():
                with self.subTest(name, agent=label):
                    self.assertIn(
                        f"on branch {branch}, which was cut from main.",
                        call["prompt"],
                    )
                    self.assertIn(held, call["prompt"])
                    self.assertNotIn(left_out, call["prompt"])
                    # The message file holds the title and the body of
                    # the pull request.
                    if held == proposes:
                        self.assertIn(
                            f"The first line of the message in /run/tasks/{REF}"
                            "/msg.txt becomes its title, and the rest of the"
                            " message becomes its body.",
                            call["prompt"],
                        )
                    # The landing squashes the commits of the branch, and
                    # the message file holds the message of that commit.
                    else:
                        self.assertIn(
                            f"The orchestrator squashes {branch} into one"
                            " commit on main later, and that commit takes the"
                            f" message in /run/tasks/{REF}/msg.txt.",
                            call["prompt"],
                        )

    def test_agents_that_commit_follow_the_skills_of_their_session(self):
        # label: whether the agent commits
        commits = {
            "impl": True,
            "sync": True,
            "fix r1": True,
            "narrow": True,
            "review r1": False,
            "review final": False,
        }
        msg = f"/run/tasks/{REF}/msg.txt"
        lead = (
            f"Commits: before you first commit or write {msg}, search the"
            " skills that your session lists for each skill that covers"
        )
        # The rules that every agent that commits carries, whatever its
        # run. The agent follows the skills of its session, and its own
        # judgment where the session lists no such skill. The rules of the
        # run override each skill, and each rule names the effect to
        # avoid.
        held = (
            "Load each skill that you find, and follow it where it applies.",
            "Where your session lists no such skill for a part of this work,"
            " use your own judgment for that part, such as to write a commit"
            " message that says what the commit changes.",
            "When a step of this prompt gives the command of a commit, such as"
            " a merge, run that command for that commit.",
            "These rules override each skill that you load:",
            "- Run each git command in the worktree, and start it with"
            " `cd /repo/wt && `.",
            "Read the state of the worktree with `cd /repo/wt && git status`"
            " and `cd /repo/wt && git diff HEAD`.",
            "- Never let a commit run the commit hooks of the project. Create"
            " each commit with git, and pass `--no-verify` to each git command"
            " that creates one.",
            "When a skill commits through another tool that cannot skip the"
            " hooks, use that tool only to stage changes.",
            "Never create, switch, or rename a branch. Never rewrite a commit"
            " that the branch holds. Do not change the content or the message"
            " of such a commit, and do not combine, split, reorder, or drop"
            " one. Add new commits instead.",
            "- Never push, and never open a pull request, even where a skill"
            " says to.",
            "- Never write a task ref in a commit message, even where a skill"
            " asks for an issue or a ticket.",
            "- Where a skill disagrees with rules.md, follow rules.md.",
        )
        # The rule of a run that commits on its base branch. The message
        # file holds the message of the one commit that the landing makes.
        committing = (
            f"{lead} committing.",
            "Follow a skill that covers committing for each commit on"
            " {branch}, and write"
            f" {msg} the way that skill writes the message of one commit that"
            " holds the whole change.",
        )
        # The rule of a run that proposes pull requests. The message file
        # holds the title and the body of the pull request, and the push
        # publishes the message of each commit.
        proposing = (
            f"{lead} committing or writing a pull request.",
            "Follow a skill that covers committing for each commit on {branch}.",
            f"Write {msg} the way a skill that covers writing a pull request"
            " writes its title and its body, and skip each other step of that"
            " skill.",
            "The orchestrator pushes the branch and opens the pull request.",
            "The push publishes each commit of {branch} with its message.",
        )
        # The commands that the rule gives. The rule does not give a
        # command that commits. It does not name a skill, and git is the
        # only tool that it names, so it holds when the skills of a session
        # change.
        commands = {
            "--no-verify",
            "cd /repo/wt && ",
            "cd /repo/wt && git status",
            "cd /repo/wt && git diff HEAD",
        }
        # name: (the landing argument of every_agent, the branch that the
        # rules name, whether the run proposes pull requests)
        cases = {
            "an input without the fields": (None, f"task/{REF}", False),
            "a run that commits on its base branch": (
                (False, f"task/{REF}"),
                f"task/{REF}",
                False,
            ),
            "a task whose landing named its branch": (
                (True, "fix/retry-a-timeout"),
                "fix/retry-a-timeout",
                True,
            ),
        }
        for name, (landing, branch, proposes) in cases.items():
            calls = self.every_agent(landing=landing)
            self.assertEqual(set(calls), set(commits))
            for label, call in calls.items():
                with self.subTest(name, agent=label):
                    prompt = call["prompt"]
                    self.assertEqual(lead in prompt, commits[label])
                    if not commits[label]:
                        # A reviewer is read-only on the worktree.
                        self.assertNotIn("git commit", prompt)
                        self.assertNotIn("--no-verify", prompt)
                        continue
                    self.assertEqual(prompt.count(lead), 1)
                    for sentence in held:
                        self.assertIn(sentence, prompt)
                    self.assertIn(f"- Commit on {branch}.", prompt)
                    # The rule of this run, and the rule of the other kind
                    # of run.
                    kept, dropped = (
                        (proposing, committing)
                        if proposes
                        else (committing, proposing)
                    )
                    for sentence in kept:
                        self.assertIn(sentence.format(branch=branch), prompt)
                    for sentence in dropped:
                        self.assertNotIn(sentence.format(branch=branch), prompt)
                    rule = prompt[prompt.index(lead) :]
                    rule = rule[: rule.index("\n\nStored summary and notes:")]
                    self.assertEqual(
                        set(re.findall(r"`([^`]+)`", rule)), commands
                    )
                    self.assertNotIn("wip", rule)


class WorkflowModelTest(WorkflowCase):
    """Each agent runs on the model that the input names for its role."""

    # The role of each agent, by the first word of its label.
    ROLE = {
        "impl": "implementer",
        "sync": "sync",
        "review": "reviewer",
        "fix": "fixer",
        "narrow": "narrow",
    }
    # The options that the call of every agent carries.
    OPTIONS = ["label", "phase", "schema"]

    def assert_models(self, calls, models):
        """Each call carries the model of its role, by short label.

        An agent call without a model option follows the session model.
        So the call of a role without a model carries no such option.
        """
        for label, call in calls.items():
            with self.subTest(label):
                want = models.get(self.ROLE[label.split()[0]])
                self.assertEqual(call.get("model"), want)
                named = ["model"] if want else []
                self.assertEqual(call["options"], sorted(self.OPTIONS + named))

    def test_each_agent_runs_on_model_of_its_role(self):
        # name: the models field of the input, or None for an input
        # without the field
        cases = {
            "an input without the field": None,
            "no role": {},
            "every role": {role: f"model-of-{role}" for role in ROLES},
            "the implementer": {"implementer": FABLE},
            "the reviewer and the fixer": {"reviewer": OPUS, "fixer": FABLE},
            "the sync agent and the narrowing agent": {"sync": OPUS, "narrow": FABLE},
        }
        for name, models in cases.items():
            with self.subTest(name):
                calls = self.every_agent(models)
                self.assertEqual(
                    set(calls),
                    {"impl", "sync", "review r1", "fix r1", "review final", "narrow"},
                )
                self.assert_models(calls, models or {})

    def test_retry_runs_on_model_of_its_role(self):
        models = {"implementer": FABLE, "reviewer": OPUS}
        _, calls = self.run_workflow(
            {
                "impl": None,
                "impl retry": IMPLEMENTED,
                "review r1": None,
                "review r1 retry": CHANGES,
                "fix r1": None,
                "fix r1 retry": fixed(1),
                "review r2": APPROVE,
            },
            models=models,
        )
        self.assert_models(calls, models)

    def test_agents_run_on_models_of_run(self):
        # The input that `ultraclose.py` prints carries the models of the
        # run config to the agents of the copy of the script. So a
        # relaunch runs on the models of the run, and on each model that
        # the config command changed.
        with tempfile.TemporaryDirectory() as tmp:
            flags = model_flags({"implementer": FABLE, DEFAULT_ROLE: OPUS})
            repo, env, launch = running_task(tmp, flags=flags)
            first = {**dict.fromkeys(ROLES, OPUS), "implementer": FABLE}
            agents = {"impl": IMPLEMENTED, "review r1": CHANGES, "fix r1": fixed(1)}
            _, calls = self.run_workflow({**agents, "review r2": APPROVE}, args=launch)
            self.assert_models(calls, first)
            ultraclose("config", "--model=reviewer=", cwd=repo, env=env)
            ultraclose("config", f"--model=fixer={FABLE}", cwd=repo, env=env)
            relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            _, calls = self.run_workflow(
                {"review r1": CHANGES, "fix r1": fixed(1), "review r2": APPROVE},
                args=relaunch,
            )
            self.assert_models(calls, {**first, "fixer": FABLE})
            ultraclose("config", f"--model={DEFAULT_ROLE}=", cwd=repo, env=env)
            relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            _, calls = self.run_workflow(
                {"review r1": CHANGES, "fix r1": fixed(1), "review r2": APPROVE},
                args=relaunch,
            )
            self.assert_models(calls, {"implementer": FABLE, "fixer": FABLE})

    def test_final_relaunch_runs_narrowing_agent_on_corrected_model(self):
        # A narrowing agent that returns nothing ends its task as
        # unconverged, not as error. After a config command corrects the
        # model of the narrow role, args --final relaunches the task. The
        # narrowing agent of the relaunch runs on the corrected model.
        with tempfile.TemporaryDirectory() as tmp:
            wrong = "claude-opsu-5-5"
            flags = ["--rounds=1", *model_flags({"narrow": wrong})]
            repo, env, launch = running_task(tmp, flags=flags)
            capped = {"review r1": CHANGES, "fix r1": fixed(1), "review final": CHANGES}
            result, calls = self.run_workflow(
                {"impl": IMPLEMENTED, **capped, "narrow": None, "narrow retry": None},
                args=launch,
            )
            self.assertEqual(result["status"], "unconverged")
            self.assertIn("the narrowing agent returned nothing", result["notes"])
            self.assert_models(calls, {"narrow": wrong})
            ultraclose("config", f"--model=narrow={OPUS}", cwd=repo, env=env)
            relaunch = json.loads(ultraclose("args", REF, "--final", cwd=repo, env=env))
            result, calls = self.run_workflow(
                {**capped, "narrow": NARROWED}, args=relaunch
            )
            self.assertEqual(result["status"], "landable")
            self.assert_models(calls, {"narrow": OPUS})

    def test_sync_relaunch_runs_sync_agent_on_corrected_model(self):
        # A sync agent that returns nothing ends its task as error. Then a
        # config command corrects the model of the sync role. Only a
        # relaunch with the --sync reason starts a sync agent, and that
        # agent runs on the corrected model. A relaunch without the reason
        # starts with the review of the unsynced branch.
        reason = "the merge conflicts"
        with tempfile.TemporaryDirectory() as tmp:
            wrong = "claude-opsu-5-5"
            repo, env, _ = running_task(tmp, flags=model_flags({"sync": wrong}))
            launch = json.loads(
                ultraclose("args", REF, "--sync", reason, cwd=repo, env=env)
            )
            result, calls = self.run_workflow(
                {"sync": None, "sync retry": None}, args=launch
            )
            self.assertEqual(result["status"], "error")
            self.assertIn("the sync agent returned nothing", result["notes"])
            self.assert_models(calls, {"sync": wrong})
            ultraclose("config", f"--model=sync={OPUS}", cwd=repo, env=env)
            relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            _, calls = self.run_workflow({"review r1": APPROVE}, args=relaunch)
            self.assertNotIn("sync", calls)
            relaunch = json.loads(
                ultraclose("args", REF, "--sync", reason, cwd=repo, env=env)
            )
            result, calls = self.run_workflow(
                {"sync": SYNCED, "review r1": APPROVE}, args=relaunch
            )
            self.assertEqual(result["status"], "approved")
            self.assertIn(reason, calls["sync"]["prompt"])
            self.assert_models(calls, {"sync": OPUS})


class WorkflowActionTest(WorkflowCase):
    """Each result names the action that the orchestrator takes.

    The action field holds the `ultraclose.py` command of the status. For
    an agent that returned nothing, it names the model that the run gives
    the role of that agent.
    """

    LAND = (
        f"Land the task: run `ultraclose.py land {REF} --next` in a background"
        " Bash call."
    )
    FILE = (
        "File each entry of followups as an aven task: run"
        f" `ultraclose.py file {REF} <output-file> F1` with the path that the"
        " <output-file> tag of the notification names. When the command fails,"
        " repair the cause that its error names, and run it again. Then land the"
        f" task: run `ultraclose.py land {REF} --next` in a background Bash call."
    )
    BOUNDED = (
        " The last review covered only the final fixes and any merge of the base"
        " branch that came with them, so record the task in notes.md."
    )
    CLOSE = (
        f"lose the task: run `ultraclose.py set {REF} closed --note '<the"
        " evidence>'` with the evidence that the notes give. The command adds"
        " the note to the aven task and sets the aven task to done."
    )
    NOTE_COMMAND = (
        f"ultraclose.py set {REF} noted --note '<the reason and the open findings>'"
    )
    NOTE = (
        f"Note the task: run `{NOTE_COMMAND}`. The command adds the note to the"
        " aven task, with each branch of the task and the work clone that holds"
        " it, sets the aven task to todo, and keeps the branch. Describe the"
        " findings in the note, and do not count the review rounds there. Do not"
        " force the task through."
    )
    # The start of the action of each result that ends a launch because an
    # agent returned nothing.
    CHECK = (
        f"First run `ultraclose.py stopped {REF} <output-file>` with the path that"
        " the <output-file> tag of the notification names. When its ACTION line"
        " names a usage limit or an expired login, take only that action."
        " Otherwise take the action that follows. "
    )
    # The rest of the action of an error result, with the command of the
    # relaunch, and the end of that action.
    RELAUNCH = "elaunch the task one time: run `{}`, and launch the object"
    SECOND = (
        " that it prints from the path in its script field. If that relaunch"
        f" ends in error as well, note the task with `{NOTE_COMMAND}`."
    )
    # What an action says about the model of a role, with the model and
    # the role.
    MODEL = (
        "The run names the model {} for the {} role. Check that Workflow can run"
        " that model, and correct a wrong model with the --model flag of"
        " `ultraclose.py config`. "
    )

    def test_result_names_action_of_its_status(self):
        first_fix = {"impl": IMPLEMENTED, "review r1": CHANGES, "fix r1": fixed(1)}
        # name: (run_workflow arguments, status, action)
        cases = {
            "the first review approves": (
                {"agents": {"impl": IMPLEMENTED, "review r1": APPROVE}},
                "approved",
                self.LAND,
            ),
            "the final cycle approves": (
                {"agents": {**first_fix, "review final": APPROVE}, "rounds": 1},
                "approved",
                self.LAND + self.BOUNDED,
            ),
            "the change lands with open findings": (
                {
                    "agents": {
                        **first_fix,
                        "review final": CHANGES,
                        "narrow": NARROWED,
                    },
                    "rounds": 1,
                },
                "landable",
                self.FILE + self.BOUNDED,
            ),
            "the change lands with two follow-ups": (
                {
                    "agents": {
                        **first_fix,
                        "review final": CHANGES,
                        "narrow": {**NARROWED, "followups": NARROWED["followups"] * 2},
                    },
                    "rounds": 1,
                },
                "landable",
                self.FILE.replace(" F1`", " F1 F2`") + self.BOUNDED,
            ),
            "the change lands without a follow-up": (
                {
                    "agents": {
                        **first_fix,
                        "review final": CHANGES,
                        "narrow": {**NARROWED, "followups": []},
                    },
                    "rounds": 1,
                },
                "landable",
                self.LAND + self.BOUNDED,
            ),
            "the implementer finds the task obsolete": (
                {"agents": {"impl": {**IMPLEMENTED, "status": "obsolete"}}},
                "obsolete",
                "C" + self.CLOSE,
            ),
            "the implementer abandons the task": (
                {"agents": {"impl": {**IMPLEMENTED, "status": "abandoned"}}},
                "abandoned",
                self.NOTE,
            ),
            "a review rejects the change": (
                {"agents": {"impl": IMPLEMENTED, "review r1": REJECT}},
                "rejected",
                self.NOTE,
            ),
            "the final review leaves a change that cannot land": (
                {"agents": {**first_fix, "review final": REJECT}, "rounds": 1},
                "unconverged",
                self.NOTE,
            ),
            "the final reviewer returns nothing": (
                {
                    "agents": {
                        **first_fix,
                        "review final": None,
                        "review final retry": None,
                    },
                    "rounds": 1,
                    "models": {"reviewer": OPUS},
                },
                "unconverged",
                self.CHECK + self.NOTE,
            ),
        }
        for name, (kwargs, status, action) in cases.items():
            with self.subTest(name):
                result, _ = self.run_workflow(**kwargs)
                self.assertEqual((result["status"], result["action"]), (status, action))
                # Only a result whose agent returned nothing names the
                # relaunch that follows a usage limit.
                self.assertEqual(
                    result.get("relaunch"),
                    f"ultraclose.py args {REF}" if self.CHECK in action else None,
                )

    def test_result_starts_with_action_status_and_ref(self):
        # The notification of a Workflow shows only the first 8000
        # characters of its result.
        long = {**IMPLEMENTED, "summary": "s" * 9000, "notes": "n" * 9000}
        # name: (run_workflow arguments, status)
        cases = {
            "a result with the action of its status": (
                {"agents": {"impl": long, "review r1": APPROVE}},
                "approved",
            ),
            "a result with fields and an action of its own": (
                {
                    "agents": {
                        "impl": long,
                        "review r1": CHANGES,
                        "fix r1": None,
                        "fix r1 retry": None,
                    }
                },
                "error",
            ),
        }
        for name, (kwargs, status) in cases.items():
            with self.subTest(name):
                result, _ = self.run_workflow(**kwargs)
                self.assertGreater(len(result["summary"]), 8000)
                self.assertEqual(list(result)[:3], ["action", "status", "ref"])
                self.assertEqual((result["status"], result["ref"]), (status, REF))

    def test_action_names_pull_request_of_task(self):
        # The relaunch of a proposed task works on the branch of its pull
        # request.
        opened = (
            f" Leave the pull request {URL} open for the user, and record it in"
            " notes.md."
        )
        close = (
            f"Close the pull request {URL} with mcp__github__update_pull_request"
            " when it is open, and record it in notes.md. Then c"
        )
        # name: (the result of the first reviewer, status, action)
        cases = {
            "a relaunch that ends rejected": (REJECT, "rejected", self.NOTE + opened),
            "a relaunch that ends approved": (APPROVE, "approved", self.LAND),
        }
        for name, (review, status, action) in cases.items():
            with self.subTest(name):
                result, _ = self.run_workflow(
                    {"review r2": review}, resume=RELAUNCH, pull=URL
                )
                self.assertEqual((result["status"], result["action"]), (status, action))
        result, _ = self.run_workflow(
            {"impl": {**IMPLEMENTED, "status": "obsolete"}}, pull=URL
        )
        self.assertEqual(result["action"], close + self.CLOSE)

    def test_action_of_agent_that_returned_nothing(self):
        plain = f"ultraclose.py args {REF}"
        sync = f"{plain} --sync '{SYNC['sync']}'"
        first_fix = {"impl": IMPLEMENTED, "review r1": CHANGES}
        # name: (run_workflow arguments, the role of the agent that
        # returned nothing, the command of the relaunch)
        cases = {
            "the implementer": (
                {"agents": {"impl": None, "impl retry": None}},
                "implementer",
                plain,
            ),
            "a reviewer": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": None,
                        "review r1 retry": None,
                    }
                },
                "reviewer",
                plain,
            ),
            "a fixer": (
                {"agents": {**first_fix, "fix r1": None, "fix r1 retry": None}},
                "fixer",
                plain,
            ),
            "the sync agent": (
                {"agents": {"sync": None, "sync retry": None}, "resume": SYNC},
                "sync",
                sync,
            ),
        }
        for name, (kwargs, role, relaunch) in cases.items():
            # The run names a model for the role, of its own or as the
            # default model, or it names none.
            for models in ({}, {role: OPUS}, {"implementer": FABLE, "narrow": FABLE}):
                with self.subTest(name, models=models):
                    result, _ = self.run_workflow(**kwargs, models=models)
                    end = self.RELAUNCH.format(relaunch) + self.SECOND
                    if role in models:
                        action = self.MODEL.format(models[role], role) + "Then r" + end
                    else:
                        action = "R" + end
                    self.assertEqual(
                        (result["status"], result["action"], result["relaunch"]),
                        ("error", self.CHECK + action, relaunch),
                    )

    def test_action_of_narrowing_agent_that_returned_nothing(self):
        agents = {
            "impl": IMPLEMENTED,
            "review r1": CHANGES,
            "fix r1": fixed(1),
            "review final": CHANGES,
            "narrow": None,
            "narrow retry": None,
        }
        # The note follows only a model that is right, because a relaunch
        # starts a new Workflow of the task.
        final = (
            "When the model was wrong, relaunch the task after you correct it:"
            f" run `ultraclose.py args {REF} --final`, and do not note the task."
            " When the model is right, do not relaunch the task, and note it"
            " instead"
        )
        # name: (the models of the run, the action)
        cases = {
            "a run without a model": ({}, self.NOTE),
            "a model for another role": ({"reviewer": OPUS}, self.NOTE),
            "a model for the narrow role": (
                {"narrow": FABLE},
                self.MODEL.format(FABLE, "narrow")
                + final
                + self.NOTE.removeprefix("Note the task"),
            ),
        }
        for name, (models, action) in cases.items():
            with self.subTest(name):
                result, _ = self.run_workflow(agents, rounds=1, models=models)
                self.assertEqual(
                    (result["status"], result["action"], result["relaunch"]),
                    (
                        "unconverged",
                        self.CHECK + action,
                        f"ultraclose.py args {REF} --final",
                    ),
                )

    def test_stopped_command_takes_the_result_of_the_script(self):
        # The stopped command reads the result from the output file, as
        # the script returned it.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, launch = running_task(tmp)
            result, _ = self.run_workflow({"impl": None, "impl retry": None}, args=launch)
            file = output_file(tmp, LIMIT, LIMIT, **result)
            ultraclose("stopped", REF, file, cwd=repo, env=env)
            reset = finished("next", "--usage-reset", cwd=repo, env=env)
            self.assertIn(f"`{result['relaunch']}`", reset.stderr)

    def test_relaunch_of_stopped_sync_agent_keeps_the_reason(self):
        # The relaunch can wait days for the reset, so the action holds the
        # reason that started the sync agent, quoted for a shell.
        reason = "main's merge conflicts in app.py:\nsay \"hi\" $HOME 'twice'"
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, _ = running_task(tmp)
            launch = json.loads(
                ultraclose("args", REF, "--sync", reason, cwd=repo, env=env)
            )
            result, _ = self.run_workflow({"sync": None, "sync retry": None}, args=launch)
            file = output_file(tmp, LIMIT, LIMIT, **result)
            ultraclose("stopped", REF, file, cwd=repo, env=env)
            reset = finished("next", "--usage-reset", cwd=repo, env=env)
            command = result["relaunch"]
            self.assertIn(f"`{command}`", reset.stderr)
            self.assertEqual(
                shlex.split(command), ["ultraclose.py", "args", REF, "--sync", reason]
            )
            relaunch = ultraclose(*shlex.split(command)[1:], cwd=repo, env=env)
            self.assertEqual(json.loads(relaunch)["task"]["resume"]["sync"], reason)

    def test_relaunch_of_stopped_final_launch_keeps_the_flag(self):
        # A plain relaunch gives the task each round up to the five of the
        # run.
        nothing = {"review r3": None, "review r3 retry": None}
        cycle = {"review r3": CHANGES, "fix r3": fixed(3)}
        # name: (the flags of the launch, the agents, whether the fixer
        # recorded its round, the flags of the relaunch)
        cases = {
            "reviewer": (["--final"], nothing, False, ["--final"]),
            "fixer": (
                ["--final"],
                {"review r3": CHANGES, "fix r3": None, "fix r3 retry": None},
                False,
                ["--final"],
            ),
            "final reviewer": (
                ["--final"],
                {**cycle, "review final": None, "review final retry": None},
                True,
                ["--final"],
            ),
            "sync agent": (
                ["--final", "--sync", "the merge conflicts"],
                {"sync": None, "sync retry": None},
                False,
                ["--final", "--sync", "the merge conflicts"],
            ),
            "reviewer of a plain launch": ([], nothing, False, []),
        }
        for name, (flags, agents, recorded, expected) in cases.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                repo, env, first = running_task(tmp, flags=("--rounds", "5"))
                history = Path(first["task"]["dir"], "history.md")
                # The section of a sync agent is not a round.
                history.write_text("## Round 1\n\n## Sync\n\n## Round 2\n")
                launch = json.loads(ultraclose("args", REF, *flags, cwd=repo, env=env))
                result, _ = self.run_workflow(agents, args=launch)
                if recorded:
                    history.write_text(history.read_text() + "\n## Round 3\n")
                command = shlex.split(result["relaunch"])
                self.assertEqual(command, ["ultraclose.py", "args", REF, *expected])
                file = output_file(tmp, LIMIT, LIMIT, **result)
                ultraclose("stopped", REF, file, cwd=repo, env=env)
                finished("next", "--usage-reset", cwd=repo, env=env)
                relaunch = json.loads(ultraclose(*command[1:], cwd=repo, env=env))
                resume = relaunch["task"]["resume"]
                self.assertEqual(resume["round"], 4 if recorded else 3)
                self.assertEqual(
                    resume["lastRound"], resume["round"] if expected else 5
                )


class WorkflowRegressionTest(WorkflowCase):
    """What a reviewer reports as a regression."""

    def test_reviewers_learn_what_a_regression_is(self):
        calls = self.every_agent()
        # The scripted run names its base branch main. A fault in added
        # code is a regression only when it is a fault in behavior.
        rule = (
            "A finding is a regression only when it reports a fault in "
            "behavior that the change introduced",
            "A fault that main also has is not a regression.",
            "A missing or weak test leaves the behavior as it is, and so "
            "does a doc, comment, or convention fault.",
            "None of these faults is a regression, even in code that the "
            "change added.",
            "Text that an agent acts on is behavior, so a wrong instruction "
            "in a prompt, a skill, an agent definition, a CLAUDE.md file, or "
            "other such text is a fault in behavior.",
        )
        for label in ("review r1", "review final"):
            with self.subTest(label):
                call = calls[label]
                finding = call["schema"]["properties"]["findings"]["items"]
                field = finding["properties"]["regression"]["description"]
                for sentence in rule:
                    # The reviewer reads the rule in the prompt and beside
                    # the field that it sets.
                    self.assertIn(sentence, call["prompt"])
                    self.assertIn(sentence, field)


class WorkflowHistoryTest(WorkflowCase):
    """What a fixer records in history.md."""

    def test_fixers_learn_how_to_start_each_entry(self):
        _, calls = self.run_workflow(
            {
                "impl": IMPLEMENTED,
                "review r1": CHANGES,
                "fix r1": fixed(1),
                "review r2": APPROVE,
            }
        )
        prompt = calls["fix r1"]["prompt"]
        # `ultraclose.py args` counts these headings to find the next round.
        self.assertIn("Head it `## Round 1`.", prompt)
        # Each entry keeps the severity, so the file shows how severity
        # changed from round to round.
        self.assertIn("its severity in brackets", prompt)
        self.assertIn("such as `1. [minor] a.py:1`", prompt)


class WorkflowMergeTest(WorkflowCase):
    """The merge of the base branch that a fixer makes, and its review."""

    MERGE = "0123abcd merged main with a conflict in a.py"
    # The start of the note on the merge, up to the report.
    NOTE = (
        "The fixer of the last round also merged main into the branch. Its"
        f" report: {MERGE}\n"
    )
    # What only the scope of a bounded review with a merge holds.
    SCOPE = (
        "check only these findings and what their fixes and the merge changed.",
        "or when one of these fixes or the merge introduced it.",
    )

    def test_fixers_merge_base_branch_before_full_check(self):
        # name: the first review, which starts a full round or a bounded
        # cycle
        cases = {"a full round": CHANGES, "a bounded cycle": MINOR_ONLY}
        for name, review in cases.items():
            with self.subTest(name):
                bounded = review is MINOR_ONLY
                _, calls = self.run_workflow(
                    {
                        "impl": IMPLEMENTED,
                        "review r1": review,
                        "fix r1": fixed(1),
                        "review r1 bounded" if bounded else "review r2": APPROVE,
                    }
                )
                call = calls["fix r1"]
                self.assertIn("merge", call["schema"]["required"])
                # The fixer merges only commits that the branch lacks. It
                # merges after the fixes, so the merge misses fewer commits,
                # and before the check, so the check covers the merge.
                steps = [
                    "Fix each finding that is right",
                    "`cd /repo/wt && git log --stat HEAD..main`",
                    "When you find none, skip the merge. Otherwise, commit your"
                    " fixes first",
                    "git merge --no-verify",
                    # After an attempt that stops at a clean merge, the branch
                    # holds every commit of main and the worktree is clean.
                    # So the retry looks for the merge itself, and adapts
                    # the change to it.
                    "So also find each merge commit that brought main into the"
                    " branch and that no `## Sync` section and no section of an earlier"
                    f" round in /run/tasks/{REF}/history.md names.",
                    "Take step 4 for your merge and for each merge that you find"
                    " here. When you have neither, continue with step 5.",
                    "\n4. Adapt the code, tests, and docs of this task",
                    "\n5. Make the full check pass",
                    "\n7. Write the report on the merge",
                    "Also cover each merge of an earlier attempt that you found",
                    "\n8. Append a section to",
                    "add the report on the merge",
                ]
                found = [call["prompt"].find(step) for step in steps]
                self.assertNotIn(-1, found)
                self.assertEqual(found, sorted(found))
                # No other sentence lets the fixer skip the adaptation.
                self.assertEqual(call["prompt"].count("continue with step 5"), 1)

    def test_sync_agent_names_its_merge_for_later_fixers(self):
        # A fixer reports each merge that history.md does not name. The full
        # review after the sync covers the merge of the sync agent, so that
        # agent names the merge there.
        _, calls = self.run_workflow(
            {"sync": SYNCED, "review r2": APPROVE}, resume=SYNC
        )
        prompt = calls["sync"]["prompt"]
        steps = [
            "\n4. Make the full check pass",
            f"\n6. Append a section to /run/tasks/{REF}/history.md, creating the"
            " file if it does not exist. Head it `## Sync`. Give the ID of each"
            " merge commit that brought main into the branch,",
            "\n8. Commit the work in progress.",
        ]
        found = [prompt.find(step) for step in steps]
        self.assertNotIn(-1, found)
        self.assertEqual(found, sorted(found))

    def test_only_review_after_merge_learns_of_it(self):
        merged = fixed(1, merge=self.MERGE)
        # name: (the agents, the rounds, the label of each review that
        # covers the merge: whether that review is bounded)
        cases = {
            "a full review": (
                {
                    "impl": IMPLEMENTED,
                    "review r1": CHANGES,
                    "fix r1": merged,
                    "review r2": CHANGES,
                    "fix r2": fixed(2),
                    "review r3": APPROVE,
                },
                6,
                {"review r2": False},
            ),
            "a bounded review before the cap": (
                {
                    "impl": IMPLEMENTED,
                    "review r1": MINOR_ONLY,
                    "fix r1": merged,
                    "review r1 bounded": CHANGES,
                    "fix r2": fixed(2),
                    "review r3": APPROVE,
                },
                6,
                {"review r1 bounded": True},
            ),
            "a final review": (
                {
                    "impl": IMPLEMENTED,
                    "review r1": CHANGES,
                    "fix r1": merged,
                    "review final": APPROVE,
                },
                1,
                {"review final": True},
            ),
            # The full review takes the place of the bounded one, so it
            # covers the merge.
            "a bounded reviewer that returns nothing": (
                {
                    "impl": IMPLEMENTED,
                    "review r1": MINOR_ONLY,
                    "fix r1": merged,
                    "review r1 bounded": None,
                    "review r1 bounded retry": None,
                    "review r2": APPROVE,
                },
                6,
                {
                    "review r1 bounded": True,
                    "review r1 bounded retry": True,
                    "review r2": False,
                },
            ),
        }
        for name, (agents, rounds, covers) in cases.items():
            _, calls = self.run_workflow(agents, rounds=rounds)
            for label, call in calls.items():
                with self.subTest(f"{name}, {label}"):
                    prompt = call["prompt"]
                    self.assertEqual(self.NOTE in prompt, label in covers)
                    self.assertEqual(
                        "git show --remerge-diff <commit>" in prompt, label in covers
                    )
                    for text in self.SCOPE:
                        self.assertEqual(text in prompt, covers.get(label, False))


class WorkflowRoundCapTest(WorkflowCase):
    """The round that ends the review loop."""

    def test_input_without_rounds_caps_at_second_round(self):
        # run_workflow fails when the script calls other agents than these.
        result, _ = self.run_workflow(
            {
                "impl": IMPLEMENTED,
                "review r1": CHANGES,
                "fix r1": fixed(1),
                "review r2": CHANGES,
                "fix r2": fixed(2),
                "review final": APPROVE,
            },
            rounds=None,
        )
        self.assertEqual(result["status"], "approved")
        self.assertTrue(result["boundedReview"])


MINOR = {**FINDING, "severity": "minor"}
MINOR_ONLY = {**CHANGES, "findings": [MINOR]}
# The sentence of the prompt of a fixer in a bounded cycle.
EXACT = "Keep this pass minimal"


class WorkflowMinorRoundTest(WorkflowCase):
    """A round whose findings are all minor and none a regression.

    Such a round starts the bounded cycle before the cap. Each other
    round takes a full round.
    """

    # The agents of a task whose first round has only a minor finding,
    # up to the bounded review of that round.
    MINOR_ROUND = {"impl": IMPLEMENTED, "review r1": MINOR_ONLY, "fix r1": fixed(1)}

    def test_minor_round_starts_bounded_cycle(self):
        result, calls = self.run_workflow({**self.MINOR_ROUND, "review r1 bounded": APPROVE})
        self.assertEqual(result["status"], "approved")
        self.assertTrue(result["boundedReview"])
        self.assertEqual(result["rounds"], 2)
        self.assertIn(EXACT, calls["fix r1"]["prompt"])
        self.assertIn("This review is narrow.", calls["review r1 bounded"]["prompt"])
        self.assertIn("1. [minor] a.py:1", calls["review r1 bounded"]["prompt"])

    def test_minor_findings_of_bounded_review_land(self):
        result, calls = self.run_workflow(
            {**self.MINOR_ROUND, "review r1 bounded": MINOR_ONLY, "narrow": NARROWED}
        )
        self.assertEqual(result["status"], "landable")
        self.assertEqual(result["followups"], NARROWED["followups"])
        self.assertEqual(result["findings"], [MINOR])
        self.assertTrue(result["boundedReview"])
        self.assertIn("1. [minor] a.py:1", calls["narrow"]["prompt"])

    def test_rounds_that_take_a_full_round(self):
        # name: the findings of the first review
        cases = {
            "a minor regression": [{**MINOR, "regression": True}],
            "a minor and a major finding": [MINOR, FINDING],
            "a major finding": [FINDING],
        }
        for name, findings in cases.items():
            with self.subTest(name):
                result, calls = self.run_workflow(
                    {
                        "impl": IMPLEMENTED,
                        "review r1": {**CHANGES, "findings": findings},
                        "fix r1": fixed(1),
                        "review r2": APPROVE,
                    }
                )
                self.assertEqual(result["status"], "approved")
                self.assertFalse(result["boundedReview"])
                self.assertNotIn(EXACT, calls["fix r1"]["prompt"])

    def test_bounded_review_before_cap_goes_on(self):
        # name: (the agents after the minor round, status, the fields of
        # the result)
        cases = {
            "a major finding": (
                {
                    "review r1 bounded": CHANGES,
                    "fix r2": fixed(2),
                    "review r3": APPROVE,
                },
                "approved",
                {"boundedReview": False, "rounds": 3},
            ),
            "a minor finding of a change that is no improvement": (
                {
                    "review r1 bounded": {**MINOR_ONLY, "improves_base": False},
                    "fix r2": fixed(2),
                    "review r2 bounded": APPROVE,
                },
                "approved",
                {"boundedReview": True, "rounds": 3},
            ),
            "a reject": (
                {"review r1 bounded": REJECT},
                "rejected",
                {"notes": REJECT["reject_reason"], "findings": [FINDING]},
            ),
            # Minor findings of an improvement land without the reject,
            # so only the verdict keeps this one from the narrowing agent.
            "a reject of minor findings of an improvement": (
                {
                    "review r1 bounded": {
                        **MINOR_ONLY,
                        "verdict": "reject",
                        "improves_base": True,
                        "reject_reason": "r",
                    }
                },
                "rejected",
                {"notes": "r", "findings": [MINOR]},
            ),
            "an approval of a change that is no improvement": (
                {"review r1 bounded": {**APPROVE, "improves_base": False}},
                "approved",
                {"boundedReview": True},
            ),
            "a bounded reviewer that returns nothing": (
                {
                    "review r1 bounded": None,
                    "review r1 bounded retry": None,
                    "review r2": APPROVE,
                },
                "approved",
                {"boundedReview": False, "rounds": 2},
            ),
        }
        for name, (agents, status, fields) in cases.items():
            with self.subTest(name):
                result, calls = self.run_workflow({**self.MINOR_ROUND, **agents})
                self.assertEqual(result["status"], status)
                for key, value in fields.items():
                    self.assertEqual(result[key], value, key)
                self.assertNotIn("narrow", calls)
                if "fix r2" in calls:
                    self.assertEqual(
                        EXACT in calls["fix r2"]["prompt"],
                        name != "a major finding",
                    )

    def test_bounded_reviewer_that_returns_nothing_leads_to_full_review(self):
        _, calls = self.run_workflow(
            {
                **self.MINOR_ROUND,
                "review r1 bounded": None,
                "review r1 bounded retry": None,
                "review r2": APPROVE,
            }
        )
        prompt = calls["review r2"]["prompt"]
        self.assertIn("Then review the whole diff afresh", prompt)
        self.assertNotIn("This review is narrow.", prompt)

    def test_minor_round_at_cap_runs_final_cycle(self):
        # The bounded review at the cap keeps the label of the final
        # review, and an open finding that is no regression lands.
        result, _ = self.run_workflow(
            {
                "impl": IMPLEMENTED,
                "review r1": CHANGES,
                "fix r1": fixed(1),
                "review r2": MINOR_ONLY,
                "fix r2": fixed(2),
                "review final": CHANGES,
                "narrow": NARROWED,
            },
            rounds=2,
        )
        self.assertEqual(result["status"], "landable")
        self.assertEqual(result["findings"], [FINDING])


class WorkflowReviewScopeTest(WorkflowCase):
    """How much of the change each reviewer reviews.

    A reviewer of the loop reviews the whole diff. The final reviewer
    checks only the findings of the last round and their fixes.
    """

    def test_reviewers_learn_how_much_to_review(self):
        proof = "the proof that the finding is wrong"
        rebuts = {
            **fixed(1),
            "responses": [{"finding": 1, "action": "rebutted", "detail": proof}],
        }
        # The notes that the prompt of a reviewer can carry. The scripted
        # run names its base branch main.
        notes = {
            "history": (
                "Earlier review rounds already happened, and "
                f"/run/tasks/{REF}/history.md records each finding with the "
                "fixer's answer. Read it. Verify each claimed fix in the "
                "code. Do not raise a rebutted finding again unless the "
                "rebuttal is wrong, and then say why."
            ),
            "rebuttals": f"Rebuttals so far:\n- a.py:1: p\n  Rebuttal: {proof}\n",
            "afresh": (
                "Then review the whole diff afresh, because fixes introduce "
                "new faults."
            ),
            "sync": "Review the whole diff against main again.",
            "bounded": (
                "This review is narrow. A fixer applied only the exact fixes "
                "of the findings below. Do not review the whole diff again. "
                "In the review steps, check only these findings and what "
                "their fixes changed. Report a finding only when it is one "
                "of these findings and it is still open, or when one of "
                "these fixes introduced it.\n"
                "1. [major] a.py:1\n   Problem: p\n   Evidence: e\n   Fix: f\n"
            ),
        }
        # The final reviewer reads the history and the rebuttals, but no
        # sentence that asks for a review of the whole diff.
        loop = {"history", "rebuttals", "afresh"}
        final = {"history", "rebuttals", "bounded"}
        # name: (run_workflow arguments, label: the notes of the prompt)
        cases = {
            "a cap at the first round": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": CHANGES,
                        "fix r1": fixed(1),
                        "review final": APPROVE,
                    },
                    "rounds": 1,
                },
                {"review r1": set(), "review final": {"history", "bounded"}},
            ),
            "a cap at a later round": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": CHANGES,
                        "fix r1": rebuts,
                        "review r2": CHANGES,
                        "fix r2": fixed(2),
                        "review final": APPROVE,
                    },
                    "rounds": 2,
                },
                {"review r1": set(), "review r2": loop, "review final": final},
            ),
            "a cap after a sync": (
                {
                    "agents": {
                        "sync": SYNCED,
                        "review r2": CHANGES,
                        "fix r2": rebuts,
                        "review r3": CHANGES,
                        "fix r3": fixed(3),
                        "review final": APPROVE,
                    },
                    "resume": SYNC,
                },
                {
                    "review r2": {"history", "afresh", "sync"},
                    "review r3": loop | {"sync"},
                    "review final": final,
                },
            ),
        }
        for name, (kwargs, want) in cases.items():
            _, calls = self.run_workflow(**kwargs)
            for label, carried in want.items():
                prompt = calls[label]["prompt"]
                for note, text in notes.items():
                    with self.subTest(f"{name}, {label}, {note}"):
                        self.assertEqual(text in prompt, note in carried)


class WorkflowResultTest(WorkflowCase):
    """The summary, the notes, and the defects of a result.

    The summary and the notes follow the last change. A relaunch starts
    from the summary and the notes that the earlier launch stored. The
    defects add up over the agents of one launch.
    """

    def test_result_describes_last_change(self):
        first_fix = {"impl": IMPLEMENTED, "review r1": CHANGES, "fix r1": fixed(1)}
        rejected = {"summary": fixed(1)["summary"], "notes": REJECT["reject_reason"]}
        # name: (run_workflow arguments, status, the summary and the notes)
        cases = {
            "the first review approves": (
                {"agents": {"impl": IMPLEMENTED, "review r1": APPROVE}},
                "approved",
                IMPLEMENTED,
            ),
            "a fix round": (
                {"agents": {**first_fix, "review r2": APPROVE}},
                "approved",
                fixed(1),
            ),
            "two fix rounds": (
                {
                    "agents": {
                        **first_fix,
                        "review r2": CHANGES,
                        "fix r2": fixed(2),
                        "review r3": APPROVE,
                    }
                },
                "approved",
                fixed(2),
            ),
            "the final cycle approves": (
                {"agents": {**first_fix, "review final": APPROVE}, "rounds": 1},
                "approved",
                fixed(1),
            ),
            "the change lands with open findings": (
                {
                    "agents": {
                        **first_fix,
                        "review final": CHANGES,
                        "narrow": NARROWED,
                    },
                    "rounds": 1,
                },
                "landable",
                NARROWED,
            ),
            "a fixer gives up": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": CHANGES,
                        "fix r1": fixed(1, gave_up=True),
                    }
                },
                "abandoned",
                fixed(1),
            ),
            "the implementer finds the task obsolete": (
                {"agents": {"impl": {**IMPLEMENTED, "status": "obsolete"}}},
                "obsolete",
                IMPLEMENTED,
            ),
            "a review rejects after a fix round": (
                {"agents": {**first_fix, "review r2": REJECT}},
                "rejected",
                rejected,
            ),
            "the final review leaves a change that cannot land": (
                {"agents": {**first_fix, "review final": REJECT}, "rounds": 1},
                "unconverged",
                rejected,
            ),
            "a reviewer returns nothing after a fix round": (
                {
                    "agents": {
                        **first_fix,
                        "review r2": None,
                        "review r2 retry": None,
                    }
                },
                "error",
                {
                    "summary": fixed(1)["summary"],
                    "notes": "the reviewer of round 2 returned nothing",
                },
            ),
            "a sync agent abandons the task": (
                {
                    "agents": {"sync": {**SYNCED, "status": "abandoned"}},
                    "resume": SYNC,
                },
                "abandoned",
                SYNCED,
            ),
            "a relaunch with a fix round": (
                {
                    "agents": {
                        "review r2": CHANGES,
                        "fix r2": fixed(2),
                        "review r3": APPROVE,
                    },
                    "resume": RELAUNCH,
                },
                "approved",
                fixed(2),
            ),
            "a relaunch that the first review approves": (
                {"agents": {"review r2": APPROVE}, "resume": RELAUNCH},
                "approved",
                STORED,
            ),
            "a relaunch of a task that stored nothing": (
                {
                    "agents": {"review r2": APPROVE},
                    "resume": {**RELAUNCH, **UNSTORED},
                },
                "approved",
                UNSTORED,
            ),
            "a relaunch that the first review rejects": (
                {"agents": {"review r2": REJECT}, "resume": RELAUNCH},
                "rejected",
                {"summary": STORED["summary"], "notes": REJECT["reject_reason"]},
            ),
            "a sync that the review approves": (
                {
                    "agents": {"sync": SYNCED, "review r2": APPROVE},
                    "resume": SYNC,
                },
                "approved",
                SYNCED,
            ),
            # A sync relaunch runs the review rounds of every other launch,
            # so it can reach the cap. SKILL.md says to land a synced task
            # that ends approved or landable.
            "a sync that lands with open findings": (
                {
                    "agents": {
                        "sync": SYNCED,
                        "review r2": CHANGES,
                        "fix r2": fixed(2),
                        "review r3": CHANGES,
                        "fix r3": fixed(3),
                        "review final": CHANGES,
                        "narrow": NARROWED,
                    },
                    "resume": SYNC,
                },
                "landable",
                NARROWED,
            ),
            "a sync agent returns nothing": (
                {"agents": {"sync": None, "sync retry": None}, "resume": SYNC},
                "error",
                {
                    "summary": STORED["summary"],
                    "notes": "the sync agent returned nothing",
                },
            ),
        }
        for name, (kwargs, status, want) in cases.items():
            with self.subTest(name):
                result, _ = self.run_workflow(**kwargs)
                self.assertEqual(
                    (result["status"], result["summary"], result["notes"]),
                    (status, want["summary"], want["notes"]),
                )

    def test_relaunch_returns_what_the_agents_stored(self):
        # The implementer stores its summary and notes, and its launch
        # returns no result. The input that the args command prints
        # carries both to the next launch.
        with tempfile.TemporaryDirectory() as tmp:
            repo, env, launch = running_task(tmp)
            _, calls = self.run_workflow(
                {"impl": IMPLEMENTED, "review r1": APPROVE}, args=launch
            )
            self.assertIn(store_step(launch["task"]["dir"]), calls["impl"]["prompt"])
            for key, name in STORED_FILES.items():
                Path(launch["task"]["dir"], name).write_text(IMPLEMENTED[key] + "\n")
            relaunch = json.loads(ultraclose("args", REF, cwd=repo, env=env))
            result, _ = self.run_workflow({"review r1": APPROVE}, args=relaunch)
            self.assertEqual(
                (result["status"], result["summary"], result["notes"]),
                ("approved", IMPLEMENTED["summary"], IMPLEMENTED["notes"]),
            )

    def test_agents_receive_last_summary_and_notes(self):
        both, review = ["summary", "notes"], ["summary"]
        fix_round = {"review r2": CHANGES, "fix r2": fixed(2), "review r3": APPROVE}
        # name: (run_workflow arguments, label: (the author whose words
        # the prompt carries, the fields))
        cases = {
            "a first launch": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": CHANGES,
                        "fix r1": fixed(1),
                        "review r2": CHANGES,
                        "fix r2": fixed(2),
                        "review final": CHANGES,
                        "narrow": NARROWED,
                    },
                    "rounds": 2,
                },
                {
                    "review r1": (IMPLEMENTED, review),
                    "fix r1": (IMPLEMENTED, both),
                    "review r2": (fixed(1), review),
                    "fix r2": (fixed(1), both),
                    "review final": (fixed(2), review),
                    "narrow": (fixed(2), both),
                },
            ),
            "a relaunch": (
                {"agents": fix_round, "resume": RELAUNCH},
                {
                    "review r2": (STORED, review),
                    "fix r2": (STORED, both),
                    "review r3": (fixed(2), review),
                },
            ),
            "a sync": (
                {"agents": {"sync": SYNCED, **fix_round}, "resume": SYNC},
                {
                    "sync": (STORED, both),
                    "review r2": (SYNCED, review),
                    "fix r2": (SYNCED, both),
                    "review r3": (fixed(2), review),
                },
            ),
        }
        authors = [STORED, IMPLEMENTED, SYNCED, fixed(1), fixed(2), NARROWED]
        for name, (kwargs, want) in cases.items():
            _, calls = self.run_workflow(**kwargs)
            for label, (author, fields) in want.items():
                with self.subTest(f"{name}, {label}"):
                    prompt = calls[label]["prompt"]
                    for field in fields:
                        self.assertIn(author[field], prompt)
                    # No prompt carries the words of an earlier or a later
                    # author.
                    for other in authors:
                        if other != author:
                            self.assertNotIn(other["summary"], prompt)
                            self.assertNotIn(other["notes"], prompt)

    def test_reviewer_receives_report_of_sync_agent(self):
        _, calls = self.run_workflow(
            {"sync": SYNCED, "review r2": APPROVE}, resume=SYNC
        )
        # The summary of the sync agent describes the whole change, so its
        # account of the merge takes a field of its own.
        sync, review = calls["sync"], calls["review r2"]
        self.assertIn("report", sync["schema"]["required"])
        self.assertIn("Return in report what the merge required", sync["prompt"])
        self.assertIn(f"Its report: {SYNCED['report']}\n", review["prompt"])

    def test_agents_that_change_the_work_return_and_store_summary_and_notes(self):
        calls = self.every_agent()
        # label: whether the result of the agent carries the summary and
        # the notes of the change
        want = {
            "impl": True,
            "sync": True,
            "fix r1": True,
            "narrow": True,
            "review r1": False,
            "review final": False,
        }
        self.assertEqual(set(calls), set(want))
        for label, returns in want.items():
            with self.subTest(label):
                schema, prompt = calls[label]["schema"], calls[label]["prompt"]
                self.assertEqual(
                    {"summary", "notes"} <= set(schema["required"]), returns
                )
                # An agent that returns both also stores both, in the files
                # that the args command reads.
                store = store_step(f"/run/tasks/{REF}")
                self.assertEqual("Stored summary and notes:" in prompt, returns)
                self.assertEqual(store in prompt, returns)
                if not returns:
                    continue
                # The agent stores both in the step right before it commits
                # the work in progress, the way it writes msg.txt before
                # that commit. So an agent that stops after its commit
                # leaves text that describes the commit.
                commit = "Commit the work in progress."
                self.assertEqual(prompt.count(commit), 1)
                self.assertEqual(prompt.count(store), 1)
                self.assertRegex(
                    prompt, re.escape(store) + r"\n\d+\. " + re.escape(commit)
                )

    def test_result_lists_defects_of_each_agent(self):
        first_fix = {"impl": IMPLEMENTED, "review r1": CHANGES, "fix r1": fixed(1)}
        second_fix = {**first_fix, "review r2": CHANGES}
        relaunched_fix = {"review r2": CHANGES, "fix r2": fixed(2)}
        # name: (run_workflow arguments, status, the agents whose defects
        # the result lists)
        cases = {
            "the first review approves": (
                {"agents": {"impl": IMPLEMENTED, "review r1": APPROVE}},
                "approved",
                ["the implementer"],
            ),
            "the implementer reports no defect": (
                {
                    "agents": {
                        "impl": {**IMPLEMENTED, "defects": []},
                        "review r1": APPROVE,
                    }
                },
                "approved",
                [],
            ),
            "a fixer adds a defect": (
                {"agents": {**first_fix, "review r2": APPROVE}},
                "approved",
                ["the implementer", "fixer 1"],
            ),
            "each fixer adds a defect": (
                {"agents": {**second_fix, "fix r2": fixed(2), "review r3": APPROVE}},
                "approved",
                ["the implementer", "fixer 1", "fixer 2"],
            ),
            "a fixer withdraws the defect of the implementer": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": CHANGES,
                        "fix r1": fixed(1, withdrawn=[1]),
                        "review r2": APPROVE,
                    }
                },
                "approved",
                ["fixer 1"],
            ),
            "a fixer withdraws the defect of an earlier fixer": (
                {
                    "agents": {
                        **second_fix,
                        "fix r2": fixed(2, withdrawn=[2]),
                        "review r3": APPROVE,
                    }
                },
                "approved",
                ["the implementer", "fixer 2"],
            ),
            # Number 2 names no defect so far. The defect that the fixer
            # adds takes that number only in the next round.
            "a fixer withdraws a number that the list lacks": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": CHANGES,
                        "fix r1": fixed(1, withdrawn=[0, 2]),
                        "review r2": APPROVE,
                    }
                },
                "approved",
                ["the implementer", "fixer 1"],
            ),
            "the change lands with open findings": (
                {
                    "agents": {
                        **first_fix,
                        "review final": CHANGES,
                        "narrow": NARROWED,
                    },
                    "rounds": 1,
                },
                "landable",
                ["the implementer", "fixer 1", "the narrowing agent"],
            ),
            "a fixer gives up": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": CHANGES,
                        "fix r1": fixed(1, gave_up=True),
                    }
                },
                "abandoned",
                ["the implementer", "fixer 1"],
            ),
            "the implementer finds the task obsolete": (
                {"agents": {"impl": {**IMPLEMENTED, "status": "obsolete"}}},
                "obsolete",
                ["the implementer"],
            ),
            "the implementer abandons the task": (
                {"agents": {"impl": {**IMPLEMENTED, "status": "abandoned"}}},
                "abandoned",
                ["the implementer"],
            ),
            "a review rejects after a fix round": (
                {"agents": {**first_fix, "review r2": REJECT}},
                "rejected",
                ["the implementer", "fixer 1"],
            ),
            "the final review leaves a change that cannot land": (
                {"agents": {**first_fix, "review final": REJECT}, "rounds": 1},
                "unconverged",
                ["the implementer", "fixer 1"],
            ),
            "a fixer returns nothing": (
                {
                    "agents": {
                        "impl": IMPLEMENTED,
                        "review r1": CHANGES,
                        "fix r1": None,
                        "fix r1 retry": None,
                    }
                },
                "error",
                ["the implementer"],
            ),
            "a sync agent abandons the task": (
                {
                    "agents": {"sync": {**SYNCED, "status": "abandoned"}},
                    "resume": SYNC,
                },
                "abandoned",
                ["the sync agent"],
            ),
            "a sync that the review approves": (
                {
                    "agents": {"sync": SYNCED, "review r2": APPROVE},
                    "resume": SYNC,
                },
                "approved",
                ["the sync agent"],
            ),
            "a sync with a fix round": (
                {
                    "agents": {
                        "sync": SYNCED,
                        **relaunched_fix,
                        "review r3": APPROVE,
                    },
                    "resume": SYNC,
                },
                "approved",
                ["the sync agent", "fixer 2"],
            ),
            "a relaunch that the first review approves": (
                {"agents": {"review r2": APPROVE}, "resume": RELAUNCH},
                "approved",
                [],
            ),
            "a relaunch with a fix round": (
                {
                    "agents": {**relaunched_fix, "review r3": APPROVE},
                    "resume": RELAUNCH,
                },
                "approved",
                ["fixer 2"],
            ),
        }
        for name, (kwargs, status, authors) in cases.items():
            with self.subTest(name):
                result, _ = self.run_workflow(**kwargs)
                self.assertEqual(
                    (result["status"], result["defects"]),
                    (status, [defect(author) for author in authors]),
                )

    def test_agents_receive_defects_so_far(self):
        _, calls = self.run_workflow(
            {
                "impl": IMPLEMENTED,
                "review r1": CHANGES,
                "fix r1": fixed(1),
                "review r2": CHANGES,
                "fix r2": fixed(2, withdrawn=[1]),
                "review r3": CHANGES,
                "fix r3": fixed(3),
                "review final": CHANGES,
                "narrow": NARROWED,
            },
            rounds=3,
        )
        # label: the agents whose defects the prompt lists, by number
        want = {
            "fix r1": ["the implementer"],
            "fix r2": ["the implementer", "fixer 1"],
            "fix r3": ["fixer 1", "fixer 2"],
            "narrow": ["fixer 1", "fixer 2", "fixer 3"],
        }
        for label, authors in want.items():
            with self.subTest(label):
                self.assertIn(listed(*authors), calls[label]["prompt"])

    def test_agents_that_report_defects_learn_the_rule(self):
        calls = self.every_agent()
        # label: the fields for defects that the schema of the agent requires
        want = {
            "impl": {"defects"},
            "sync": {"defects"},
            "fix r1": {"defects", "withdrawn_defects"},
            "review r1": set(),
            "review final": set(),
            "narrow": {"defects"},
        }
        self.assertEqual(set(calls), set(want))
        for label, fields in want.items():
            with self.subTest(label):
                schema, prompt = calls[label]["schema"], calls[label]["prompt"]
                self.assertEqual(
                    {f for f in schema["properties"] if "defects" in f}, fields
                )
                self.assertLessEqual(fields, set(schema["required"]))
                # An agent learns the rule only when its result has the field.
                self.assertEqual("Defects outside the task:" in prompt, bool(fields))
                if fields:
                    self.assertEqual(
                        schema["properties"]["defects"]["items"]["required"],
                        ["title", "type", "description"],
                    )

    def test_agents_after_relaunch_learn_what_exists(self):
        fix_round = {"review r2": CHANGES, "fix r2": fixed(2), "review r3": APPROVE}
        synced = {"sync": SYNCED, **fix_round}
        nothing = {"summary": "none", "notes": "none"}
        # name: (run_workflow arguments, the agent, the summary and the
        # notes that it receives, the agents whose defects it receives or
        # None for an agent that receives no defects)
        cases = {
            "the fixer of a relaunch": (
                {"agents": fix_round, "resume": RELAUNCH},
                "fix r2",
                STORED,
                [],
            ),
            "the fixer of a relaunch that stored nothing": (
                {"agents": fix_round, "resume": {**RELAUNCH, **UNSTORED}},
                "fix r2",
                nothing,
                [],
            ),
            "the sync agent": (
                {"agents": synced, "resume": SYNC},
                "sync",
                STORED,
                None,
            ),
            "the sync agent of a task that stored nothing": (
                {"agents": synced, "resume": {**SYNC, **UNSTORED}},
                "sync",
                nothing,
                None,
            ),
            "the fixer after a sync": (
                {"agents": synced, "resume": SYNC},
                "fix r2",
                SYNCED,
                ["the sync agent"],
            ),
        }
        for name, (kwargs, label, want, reporters) in cases.items():
            with self.subTest(name):
                _, calls = self.run_workflow(**kwargs)
                prompt = calls[label]["prompt"]
                self.assertIn(
                    f"The summary of the change so far:\n{want['summary']}\n", prompt
                )
                self.assertIn(
                    f"The notes of the change so far:\n{want['notes']}\n", prompt
                )
                if reporters is not None:
                    self.assertIn(listed(*reporters), prompt)


@unittest.skipUnless(NODE, "node is not on PATH")
class WorkflowOtherRepoTest(WorkflowCase):
    """The prompts of a task that changes other repositories name each worktree."""

    # The other repository of the task, as ultraclose.py names it in the
    # repos field of the task. Its base branch differs from the base
    # branch of the run.
    THEIRS = {
        "name": "x",
        "repo": "/repos/x",
        "base": "dev",
        "wt": f"/repos/x/.claude/worktrees/t-{REF}",
        "branch": f"task/{REF}",
        "msg": f"/run/tasks/{REF}/msg-x.txt",
    }
    # The pull request that the task records in the other repository.
    THEIR_URL = "https://github.com/example/x/pull/3"

    def args(self, resume=None, pull=None, theirs=None):
        """The Workflow input of a task that changes the other repository.

        The resume argument holds the resume field of the task. The pull
        argument holds the pull request that the task records in the
        repository of the run, and theirs holds the one in the other
        repository.
        """
        other = {**self.THEIRS, **({"pr": theirs} if theirs else {})}
        task = {
            "ref": REF,
            "title": "t",
            "wt": "/repo/wt",
            "branch": f"task/{REF}",
            "dir": f"/run/tasks/{REF}",
            "repos": [other],
            **({"resume": resume} if resume else {}),
            **({"pr": pull} if pull else {}),
        }
        return {
            "run": "/run",
            "repo": "/repo",
            "base": "main",
            "pr": True,
            "rounds": 1,
            "script": str(WORKFLOW),
            "task": task,
        }

    def test_every_agent_learns_each_worktree(self):
        _, calls = self.run_workflow(
            {
                "impl": IMPLEMENTED,
                "review r1": CHANGES,
                "fix r1": fixed(1),
                "review final": CHANGES,
                "narrow": NARROWED,
            },
            args=self.args(),
        )
        _, synced = self.run_workflow(
            {"sync": SYNCED, "review r2": APPROVE}, args=self.args(resume=SYNC)
        )
        calls["sync"] = synced["sync"]
        wt = self.THEIRS["wt"]
        named = f"{wt}, on branch task/{REF}, which was cut from dev of /repos/x."
        diff = f"`cd {wt} && git diff dev...HEAD`"
        # A command that works in the scratch directory starts with a `cd`
        # there. So the rule sends only the commands that act on a worktree
        # to that worktree.
        cd = (
            "start every shell command that acts on one of them with a `cd`"
            " to that worktree."
        )
        for label, call in calls.items():
            with self.subTest(label):
                prompt = call["prompt"]
                self.assertIn(named, prompt)
                self.assertIn(cd, prompt)
                self.assertIn(self.THEIRS["msg"], prompt)
                self.assertIn("rules.md gives the rules of each repository", prompt)
                # The implementer writes the diff, and the narrowing agent
                # does not read it.
                if label not in ("impl", "narrow"):
                    self.assertIn(diff, prompt)
        merge = f'`cd {wt} && git merge --no-verify -m "Merge dev" dev`'
        for label in ("sync", "fix r1"):
            self.assertIn(merge, calls[label]["prompt"])
        self.assertIn(
            f"`cd {wt} && git log --stat HEAD..dev`", calls["fix r1"]["prompt"]
        )
        # The base branches of the repositories can have different names.
        merges = (
            "each merge commit that brought a base branch into a branch of the task"
        )
        for label in ("sync", "fix r1"):
            self.assertIn(merges, calls[label]["prompt"])
        self.assertIn("merges after the pull requests of the other", calls["impl"]["prompt"])
        # The commit of the task branch in the other repository is on no
        # remote, so no pin can name it before its pull request merges.
        pin = (
            "Keep each pin in /repo to a commit of another repository of the task"
            " at its old value, and name each such pin in the notes."
        )
        for label, call in calls.items():
            with self.subTest(label):
                self.assertIn(pin, call["prompt"])
                self.assertNotIn("names a commit of the branch of the task", call["prompt"])

    def test_task_of_one_repository_learns_no_other_repository(self):
        for label, call in self.every_agent(landing=(True, f"task/{REF}")).items():
            with self.subTest(label):
                self.assertNotIn("other repositories", call["prompt"])

    def test_action_names_each_pull_request(self):
        urls = f"pull requests {URL} and {self.THEIR_URL}"
        # name: (the result of the implementer, the words of the action)
        cases = {
            "obsolete": ("obsolete", f"Close the {urls} with"),
            "abandoned": ("abandoned", f"Leave the {urls} open for the user"),
        }
        for name, (status, words) in cases.items():
            with self.subTest(name):
                result, _ = self.run_workflow(
                    {"impl": {**IMPLEMENTED, "status": status}},
                    args=self.args(pull=URL, theirs=self.THEIR_URL),
                )
                self.assertIn(words, result["action"])


# The count of test processes that a parallel run keeps running. The
# count does not follow the CPUs of the host, because other builds and
# test runs share the host.
WORKERS = 4
# The environment variable that marks each test process of a parallel
# run. A marked process refuses to start a parallel run of its own. So a
# fault that sends a test process into run_parallel() ends that process
# and does not start the whole run again in each test.
CHILD = "ULTRACLOSE_TEST_CHILD"
# Each signal that stops a parallel run, with the signal that the run
# sends to the process group of each test that runs. A SIGHUP means that
# the terminal closed, so the tests get the SIGTERM that ends a command.
STOPS = {
    signal.SIGINT: signal.SIGINT,
    signal.SIGTERM: signal.SIGTERM,
    signal.SIGHUP: signal.SIGTERM,
}
# The seconds that a stopped run waits for the process groups of its
# tests to end. The run then kills each group that is left with SIGKILL.
STOP_WAIT = 20
# The count of skips in the last line that unittest prints for a run.
SKIPS = re.compile(r"^(?:OK|FAILED) \(.*?\bskipped=(\d+)", re.MULTILINE)


def suite_tests(suite):
    """Each test of a test suite and of the suites inside it."""
    for item in suite:
        if isinstance(item, unittest.TestSuite):
            yield from suite_tests(item)
        else:
            yield item


def start_order(test):
    """The sort key of a test in a parallel run.

    The slowest tests wait for a lock or for a step timeout to end. They
    start first, so that no such test runs alone at the end of the run.
    """
    if isinstance(test, LockTest):
        return 0
    return 1 if isinstance(test, LandCase) else 2


def parallel_names(module):
    """The name of each test of a module, in the order of a parallel run.

    unittest.main() takes each name as an argument.
    """
    suite = unittest.defaultTestLoader.loadTestsFromModule(module)
    return [
        test.id().removeprefix(f"{module.__name__}.")
        for test in sorted(suite_tests(suite), key=start_order)
    ]


def run_parallel(module):
    """Run each test of a module in a process of its own.

    WORKERS processes run at the same time. Each process runs the file of
    the module with the name of one test as its argument. The run prints
    the output of each test that fails, and it ends with a summary line.
    Return the exit status of the run, which is 1 when a test failed.

    A SIGINT, a SIGTERM, or a SIGHUP stops the run. The exit status is
    then 128 plus the number of the signal, such as 130 for SIGINT and
    143 for SIGTERM. The run starts no more tests, and it sends the
    signal of STOPS to the process group of each test that runs. It waits
    for those groups to end, for STOP_WAIT seconds at most or until a
    second signal arrives. Then it kills each group that is left with
    SIGKILL. The summary counts only the tests that finished before the
    first signal. A signal that the caller ignores remains ignored, as in
    a serial run.

    An error that ends the run, such as a fork that fails, stops the
    tests that run in the same way, with SIGTERM. The error then reaches
    the caller. A reader that closes the standard error of the run, such
    as head, does not end the run, and the run still returns its status.

    The run marks each test process with CHILD in its environment. In a
    marked process, the run does not start any test. It prints an error
    and returns 2.
    """
    if CHILD in os.environ:
        print(
            f"error: {CHILD} is set, so this process is a test process of a"
            " parallel run, and it does not start a parallel run of its own."
            " Name the tests to run them in this process.",
            file=sys.stderr,
        )
        return 2
    began = time.monotonic()
    waiting = deque(parallel_names(module))
    # The name and the output file of the test of each process.
    running = {}
    # Each signal of STOPS that arrived, in order.
    stops = []
    # The handler appends the signal to stops and returns. So a signal
    # cannot end the run between the start of a test and the record of
    # its process.
    old = {}
    for sig in STOPS:
        if signal.getsignal(sig) != signal.SIG_IGN:
            old[sig] = signal.signal(sig, lambda signum, frame: stops.append(signum))
    try:
        ran, failed, skipped = run_tests(module, waiting, running, stops)
    finally:
        # A signal or an error can end run_tests() while tests run. Each
        # test runs in a process group of its own, so the end of the run
        # does not end the test. The run stops the tests itself.
        stop_tests(running, stops)
        for process, (_, output) in running.items():
            process.wait()
            output.close()
        for sig, handler in old.items():
            if handler is not None:
                signal.signal(sig, handler)
    report(
        f"Ran {ran} tests in {time.monotonic() - began:.1f}s,"
        f" {failed} failed, {skipped} skipped"
    )
    if stops:
        return 128 + stops[0]
    return 1 if failed else 0


def run_tests(module, waiting, running, stops):
    """Run the waiting tests of a parallel run until a signal arrives.

    The run takes each test from waiting. For each process that runs,
    running holds the name and the output file of its test. Print the
    output of each test that fails. Return the counts of the tests that
    ran, failed, and skipped.
    """
    ran = failed = skipped = 0
    while (waiting or running) and not stops:
        while waiting and len(running) < WORKERS and not stops:
            name = waiting.popleft()
            # A process that a test leaves behind can hold the output of
            # the test open. So the run writes the output to a file and
            # not to a pipe that the run reads to its end.
            output = tempfile.TemporaryFile("w+", errors="replace")
            # In a process group of its own, a test does not get the
            # SIGINT of a Ctrl+C in the terminal. The run sends it one.
            process = subprocess.Popen(
                [sys.executable, module.__file__, name],
                env={**os.environ, CHILD: "1"},
                stdin=subprocess.DEVNULL,
                stdout=output,
                stderr=output,
                process_group=0,
            )
            running[process] = name, output
        time.sleep(0.01)
        for process in [p for p in running if p.poll() is not None]:
            name, output = running.pop(process)
            with output:
                output.seek(0)
                text = output.read()
            ran += 1
            skips = SKIPS.findall(text)
            skipped += int(skips[-1]) if skips else 0
            if process.returncode:
                failed += 1
                # A process that a signal ended might print nothing, so
                # the run names the test itself.
                report(f"{name} ended with status {process.returncode}:\n{text}")
    return ran, failed, skipped


def report(text):
    """Print a line of a parallel run to its standard error.

    When the reader of the standard error has exited, such as a head
    that read its lines, the run drops the rest of its output.
    """
    try:
        print(text, file=sys.stderr, flush=True)
    except OSError:
        # The standard error now writes to /dev/null. So the later lines
        # and the flush at exit do not fail.
        null = os.open(os.devnull, os.O_WRONLY)
        os.dup2(null, sys.stderr.fileno())
        os.close(null)


def stop_tests(running, stops):
    """Stop the process group of each test of a parallel run that runs.

    Send each group the signal of STOPS for the first signal of stops, or
    SIGTERM when no signal arrived, as when an error ends the run. Wait
    for the groups to end, for STOP_WAIT seconds at most or until another
    signal arrives. Then kill each group that is left with SIGKILL.
    """
    if not running:
        return
    # The count of signals that the wait allows. A signal beyond it ends
    # the wait.
    allowed = min(len(stops), 1)
    sig = STOPS[stops[0]] if stops else signal.SIGTERM

    def signal_group(process, sig):
        # The group of a test that ended after the last poll might not exist.
        with suppress(ProcessLookupError, PermissionError):
            os.killpg(process.pid, sig)

    def left():
        # A group ends when its test process and each process that the
        # test started in the group end. A group keeps its ID while a
        # process of the group runs, so no new process takes that ID.
        groups = []
        for process in running:
            if process.poll() is None:
                groups.append(process)
                continue
            with suppress(ProcessLookupError, PermissionError):
                os.killpg(process.pid, 0)
                groups.append(process)
        return groups

    for process in running:
        signal_group(process, sig)
    deadline = time.monotonic() + STOP_WAIT
    while left() and len(stops) <= allowed and time.monotonic() < deadline:
        time.sleep(0.01)
    for process in left():
        signal_group(process, signal.SIGKILL)


def main(module):
    """Run the tests of a module, as its __main__ block does.

    Without an argument, run_parallel() runs every test. With an
    argument, such as the name of a test or a flag, unittest.main() reads
    the arguments and runs the tests in this process.
    """
    if sys.argv[1:]:
        unittest.main(module)
    else:
        sys.exit(run_parallel(module))


# The start of each probe module, which runs its own tests as this module
# does. The probe directory holds the module and the files of its tests.
PROBE = f"""\
import os
import sys
import tempfile
import time
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, {str(Path(__file__).resolve().parent)!r})
# The import of test_ultraclose creates the RUNS directory of the process,
# and only an exit hook removes it. Many probe processes end without that
# hook, such as on os._exit or SIGKILL. So each RUNS directory goes in the
# probe directory, which the test removes.
tempfile.tempdir = str(Path(__file__).parent)
import test_ultraclose

TOP = Path(__file__).parent


def count(pattern):
    return len(list(TOP.glob(pattern)))
"""


class RunnerTest(unittest.TestCase):
    """How python3 test_ultraclose.py runs the tests.

    Each test runs a probe module of a few tests in place of this module.
    """

    # The __main__ block of a probe module, as this module has it.
    MAIN = 'if __name__ == "__main__":\n    test_ultraclose.main(sys.modules[__name__])\n'

    def probe(self, tmp, tests, end=MAIN):
        """Write a probe module with the tests, and return its path.

        The end of the module is its __main__ block.
        """
        path = Path(tmp, "probe.py")
        path.write_text(f"{PROBE}\n\n{tests}\n\n{end}")
        return path

    def environment(self):
        """The environment of a probe run.

        A parallel run of this module marks the process of this test with
        CHILD. The probe run drops the mark, so that it can start a
        parallel run of its own.
        """
        return {k: v for k, v in os.environ.items() if k != CHILD}

    def run_probe(self, path, *args):
        """Run a probe module, and return its process."""
        return subprocess.run(
            [sys.executable, str(path), *args],
            env=self.environment(),
            input="the standard input of the run",
            capture_output=True,
            text=True,
            check=False,
            timeout=120,
        )

    def test_counts_results_as_serial_run_does(self):
        tests = """\
class Outcomes(unittest.TestCase):
    def test_pass(self):
        pass

    def test_fail(self):
        self.fail("probe failure")

    def test_error(self):
        raise RuntimeError("probe error")

    def test_dies(self):
        if len(sys.argv) == 2 and sys.argv[1].endswith("test_dies"):
            os.kill(os.getpid(), 9)

    def test_skip(self):
        self.skipTest("probe skip")

    def test_skip_subtests(self):
        for n in range(2):
            with self.subTest(n):
                self.skipTest("probe skip")


@unittest.skip("probe skip")
class Skipped(unittest.TestCase):
    def test_skipped_class(self):
        pass
"""
        with tempfile.TemporaryDirectory() as tmp:
            path = self.probe(tmp, tests)
            parallel = self.run_probe(path)
            serial = self.run_probe(path, "Outcomes", "Skipped")
        # The test_dies test kills its process only when the process runs
        # that test alone, as the processes of a parallel run do.
        self.assertIn("Ran 7 tests", serial.stderr)
        self.assertIn("FAILED (failures=1, errors=1, skipped=4)", serial.stderr)
        self.assertEqual(parallel.returncode, 1, parallel.stderr)
        self.assertRegex(
            parallel.stderr.splitlines()[-1],
            r"^Ran 7 tests in [\d.]+s, 3 failed, 4 skipped$",
        )
        for want in (
            "Outcomes.test_fail ended with status 1:",
            "AssertionError: probe failure",
            "RuntimeError: probe error",
            "Outcomes.test_dies ended with status -9:",
        ):
            self.assertIn(want, parallel.stderr)
        self.assertNotIn("test_pass", parallel.stderr)

    def test_runs_each_test_in_own_process_with_workers_at_a_time(self):
        # Each test waits until WORKERS tests have started, so the run
        # passes only when that many run at the same time. The last test
        # starts after one of them ends.
        tests = """\
class Meet(unittest.TestCase):
    def meet(self):
        name = self.id().rsplit(".", 1)[1]
        self.assertEqual(sys.argv[1:], [f"Meet.{name}"])
        self.assertEqual(os.getpgrp(), os.getpid())
        self.assertEqual(sys.stdin.read(), "")
        self.assertEqual(os.environ.get(test_ultraclose.CHILD), "1")
        (TOP / f"running-{name}").touch()
        self.assertLessEqual(count("running-*"), test_ultraclose.WORKERS)
        (TOP / f"arrived-{name}").touch()
        deadline = time.monotonic() + 60
        while count("arrived-*") < test_ultraclose.WORKERS:
            self.assertLess(time.monotonic(), deadline, "too few tests run")
            time.sleep(0.01)
        # A process beyond WORKERS has this time to start.
        time.sleep(0.5)
        (TOP / f"running-{name}").unlink()


for n in range(test_ultraclose.WORKERS + 1):
    setattr(Meet, f"test_{n}", Meet.meet)
"""
        with tempfile.TemporaryDirectory() as tmp:
            p = self.run_probe(self.probe(tmp, tests))
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertRegex(p.stderr, r"^Ran 5 tests in [\d.]+s, 0 failed, 0 skipped\n$")

    def test_argument_runs_named_tests_in_one_process(self):
        tests = """\
class Named(unittest.TestCase):
    def test_named(self):
        (TOP / f"named-{os.getpid()}").touch()

    def test_other(self):
        (TOP / "other").touch()
"""
        with tempfile.TemporaryDirectory() as tmp:
            p = self.run_probe(self.probe(tmp, tests), "Named.test_named")
            ran = sorted(f.name.split("-")[0] for f in Path(tmp).glob("[no]*"))
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertEqual(ran, ["named"])
        self.assertIn("Ran 1 test in ", p.stderr)
        self.assertTrue(p.stderr.endswith("\nOK\n"), p.stderr)

    def stop_run(self, tmp, tests, signals, env=()):
        """Run a probe module, and stop it with signals.

        The run gets the signals after WORKERS tests have started. Each
        signal comes with the seconds to wait before the run gets it. The
        signals reach only the run, as kill does. Return the process of
        the run, its standard error, and the seconds from the first signal
        to the end of the run.
        """
        p = subprocess.Popen(
            [sys.executable, str(self.probe(tmp, tests))],
            env={**self.environment(), **dict(env)},
            stderr=subprocess.PIPE,
            text=True,
        )
        try:
            deadline = time.monotonic() + 60
            while len(list(Path(tmp).glob("started-*"))) < WORKERS:
                self.assertLess(time.monotonic(), deadline, "too few tests run")
                time.sleep(0.01)
            began = time.monotonic()
            for sig, wait in signals:
                time.sleep(wait)
                p.send_signal(sig)
            error = p.communicate(timeout=30)[1]
            return p, error, time.monotonic() - began
        finally:
            p.kill()
            p.wait()

    def assert_stopped(self, tmp, started=WORKERS):
        """Assert that only the first waiting tests of a probe run started.

        The tests test_1 to test_<started>, inclusive, start. Assert as
        well that each test process that started and each child process
        of such a test have ended. Each test writes its own pid and the
        pid of its child to a file.
        """
        names = [f"test_{n}" for n in range(1, started + 1)]
        self.assertEqual(
            sorted(f.name for f in Path(tmp).glob("started-*")),
            [f"started-{name}" for name in names],
        )
        pids = [
            int(pid) for f in Path(tmp).glob("pids-*") for pid in f.read_text().split()
        ]
        self.assertEqual(len(pids), 2 * started)
        deadline = time.monotonic() + 10
        for pid in pids:
            while True:
                try:
                    os.kill(pid, 0)
                except ProcessLookupError:
                    break
                self.assertLess(time.monotonic(), deadline, f"process {pid} runs on")
                time.sleep(0.01)

    def test_signal_stops_run(self):
        # The first test passes at once, and each other test waits. Each
        # waiting test and its child end on SIGINT and on SIGTERM.
        tests = """\
import signal
import subprocess


class Wait(unittest.TestCase):
    def test_0(self):
        pass

    def wait(self):
        name = self.id().rsplit(".", 1)[1]

        def end(signum, frame):
            (TOP / f"got-{signal.Signals(signum).name}-{name}").touch()
            os._exit(128 + signum)

        for sig in (signal.SIGINT, signal.SIGTERM):
            signal.signal(sig, end)
        child = subprocess.Popen(["sleep", "60"])
        (TOP / f"pids-{name}").write_text(f"{os.getpid()} {child.pid}")
        (TOP / f"started-{name}").touch()
        time.sleep(60)


for n in range(1, test_ultraclose.WORKERS + 3):
    setattr(Wait, f"test_{n}", Wait.wait)
"""
        # Each signal that stops the run, with the signal that each test
        # gets.
        cases = (
            (signal.SIGINT, signal.SIGINT),
            (signal.SIGTERM, signal.SIGTERM),
            (signal.SIGHUP, signal.SIGTERM),
        )
        for sent, forwarded in cases:
            with (
                self.subTest(sent.name),
                tempfile.TemporaryDirectory() as tmp,
                tempfile.TemporaryDirectory() as tmpdir,
            ):
                if signal.getsignal(sent) == signal.SIG_IGN:
                    self.skipTest(f"the caller of the test ignores {sent.name}")
                # Each test process ends without its exit hooks. So each
                # probe process must put its RUNS directory in the probe
                # directory, not in the directory that TMPDIR names.
                p, error, _ = self.stop_run(
                    tmp, tests, [(sent, 0)], {"TMPDIR": tmpdir}
                )
                self.assertEqual(list(Path(tmpdir).iterdir()), [])
                self.assertEqual(p.returncode, 128 + sent, error)
                self.assertRegex(
                    error, r"^Ran 1 tests in [\d.]+s, 0 failed, 0 skipped\n$"
                )
                # The group of each test that ran got the signal.
                self.assertEqual(
                    sorted(f.name for f in Path(tmp).glob("got-*")),
                    [f"got-{forwarded.name}-test_{n}" for n in range(1, WORKERS + 1)],
                )
                self.assert_stopped(tmp)

    def test_stop_kills_tests_that_ignore_signal(self):
        if signal.getsignal(signal.SIGINT) == signal.SIG_IGN:
            self.skipTest("the caller of the test ignores SIGINT")
        # The child of each waiting test ignores SIGINT and SIGTERM, so
        # only SIGKILL ends it. A test with an odd number ends on SIGINT,
        # and each other test ignores SIGINT and SIGTERM as its child does.
        tests = """\
import signal
import subprocess

test_ultraclose.STOP_WAIT = float(os.environ["PROBE_STOP_WAIT"])


class Wait(unittest.TestCase):
    def test_0(self):
        pass

    def wait(self):
        name = self.id().rsplit(".", 1)[1]
        old = {}
        for sig in (signal.SIGINT, signal.SIGTERM):
            old[sig] = signal.signal(sig, signal.SIG_IGN)
        child = subprocess.Popen(["sleep", "60"])
        if int(name.removeprefix("test_")) % 2:
            for sig, handler in old.items():
                signal.signal(sig, handler)
        (TOP / f"pids-{name}").write_text(f"{os.getpid()} {child.pid}")
        (TOP / f"started-{name}").touch()
        time.sleep(60)


for n in range(1, test_ultraclose.WORKERS + 3):
    setattr(Wait, f"test_{n}", Wait.wait)
"""
        cases = (
            # A second signal ends the wait for the groups.
            ("second signal", 60, [(signal.SIGINT, 0), (signal.SIGINT, 0.5)]),
            # STOP_WAIT ends the wait for the groups.
            ("stop wait", 1, [(signal.SIGINT, 0)]),
        )
        for case, wait, signals in cases:
            with self.subTest(case), tempfile.TemporaryDirectory() as tmp:
                p, error, took = self.stop_run(
                    tmp, tests, signals, {"PROBE_STOP_WAIT": str(wait)}
                )
                self.assertEqual(p.returncode, 130, error)
                self.assertRegex(
                    error, r"^Ran 1 tests in [\d.]+s, 0 failed, 0 skipped\n$"
                )
                if case == "stop wait":
                    self.assertGreaterEqual(took, wait)
                self.assert_stopped(tmp)

    def test_error_stops_running_tests(self):
        # The probe replaces the subprocess module of the runner. Its
        # Popen fails when the run starts the test after the first
        # WORKERS tests, as a fork fails under a cap on processes. The
        # Popen waits until each test that runs has started, so that each
        # of them gets the SIGTERM.
        tests = """\
import errno
import signal
import subprocess
import types


def popen(*args, calls=[], **kwargs):
    calls.append(args)
    if len(calls) <= test_ultraclose.WORKERS:
        return subprocess.Popen(*args, **kwargs)
    deadline = time.monotonic() + 60
    while count("started-*") < test_ultraclose.WORKERS - 1:
        if time.monotonic() > deadline:
            break
        time.sleep(0.01)
    raise OSError(errno.EAGAIN, "probe fork failure")


test_ultraclose.subprocess = types.SimpleNamespace(
    DEVNULL=subprocess.DEVNULL, Popen=popen
)


class Wait(unittest.TestCase):
    def test_0(self):
        pass

    def wait(self):
        name = self.id().rsplit(".", 1)[1]

        def end(signum, frame):
            (TOP / f"got-{signal.Signals(signum).name}-{name}").touch()
            os._exit(128 + signum)

        for sig in (signal.SIGINT, signal.SIGTERM):
            signal.signal(sig, end)
        child = subprocess.Popen(["sleep", "60"])
        (TOP / f"pids-{name}").write_text(f"{os.getpid()} {child.pid}")
        (TOP / f"started-{name}").touch()
        time.sleep(60)


for n in range(1, test_ultraclose.WORKERS + 2):
    setattr(Wait, f"test_{n}", Wait.wait)
"""
        with tempfile.TemporaryDirectory() as tmp:
            p = self.run_probe(self.probe(tmp, tests))
            self.assertEqual(p.returncode, 1, p.stderr)
            # Python raises an OSError of EAGAIN as a BlockingIOError.
            self.assertIn("BlockingIOError: [Errno 11] probe fork failure", p.stderr)
            self.assertNotIn("Ran ", p.stderr)
            running = range(1, WORKERS)
            self.assertEqual(
                sorted(f.name for f in Path(tmp).glob("got-*")),
                [f"got-SIGTERM-test_{n}" for n in running],
            )
            self.assert_stopped(tmp, len(running))

    def test_closed_output_lets_run_end(self):
        # The first test fails with more output than a pipe holds. Each
        # other test ends after its sleep.
        tests = """\
class Output(unittest.TestCase):
    def test_0(self):
        sys.stderr.write("probe output\\n" * 20000)
        self.fail("probe failure")

    def wait(self):
        time.sleep(2)
        (TOP / f"ended-{self.id().rsplit('.', 1)[1]}").touch()


for n in range(1, test_ultraclose.WORKERS):
    setattr(Output, f"test_{n}", Output.wait)
"""
        with tempfile.TemporaryDirectory() as tmp:
            p = subprocess.Popen(
                [sys.executable, str(self.probe(tmp, tests))],
                env=self.environment(),
                stdin=subprocess.DEVNULL,
                stderr=subprocess.PIPE,
                text=True,
            )
            try:
                # The run gets a broken pipe on its next write, as with
                # python3 test_ultraclose.py 2>&1 | head -1.
                line = p.stderr.readline()
                p.stderr.close()
                p.wait(timeout=60)
            finally:
                p.kill()
                p.wait()
            ended = sorted(f.name for f in Path(tmp).glob("ended-*"))
        self.assertEqual(line, "Output.test_0 ended with status 1:\n")
        self.assertEqual(p.returncode, 1)
        # The run ended after each test of the run ended.
        self.assertEqual(ended, [f"ended-test_{n}" for n in range(1, WORKERS)])

    def test_test_process_refuses_parallel_run(self):
        # The __main__ block of the probe starts a parallel run in every
        # process, whatever its arguments. So each test process enters
        # run_parallel() again, as it does when main() ignores the name
        # of its test. The depth count of the probe ends each process two
        # levels down. So without the guard of run_parallel(), the test
        # fails and does not start processes without end.
        end = """\
if __name__ == "__main__":
    depth = int(os.environ.get("PROBE_DEPTH", "0"))
    if depth > 1:
        sys.exit("a test process started a parallel run")
    os.environ["PROBE_DEPTH"] = str(depth + 1)
    sys.exit(test_ultraclose.run_parallel(sys.modules[__name__]))
"""
        tests = """\
class Guarded(unittest.TestCase):
    def test_0(self):
        (TOP / f"ran-{os.getpid()}").touch()

    def test_1(self):
        (TOP / f"ran-{os.getpid()}").touch()
"""
        with tempfile.TemporaryDirectory() as tmp:
            p = self.run_probe(self.probe(tmp, tests, end))
            ran = list(Path(tmp).glob("ran-*"))
        self.assertEqual(p.returncode, 1, p.stderr)
        self.assertEqual(ran, [])
        self.assertNotIn("a test process started a parallel run", p.stderr)
        for name in ("Guarded.test_0", "Guarded.test_1"):
            self.assertIn(f"{name} ended with status 2:\n", p.stderr)
        self.assertEqual(
            p.stderr.count(f"error: {CHILD} is set, so this process is a test process"),
            2,
            p.stderr,
        )
        self.assertRegex(
            p.stderr.splitlines()[-1],
            r"^Ran 2 tests in [\d.]+s, 2 failed, 0 skipped$",
        )

    def test_slowest_tests_start_first(self):
        module = sys.modules[__name__]
        names = parallel_names(module)
        suite = unittest.defaultTestLoader.loadTestsFromModule(module)
        self.assertEqual(len(set(names)), suite.countTestCases())
        classes = [getattr(module, name.split(".")[0]) for name in names]
        ranks = [
            0 if c is LockTest else 1 if issubclass(c, LandCase) else 2 for c in classes
        ]
        self.assertEqual(ranks, sorted(ranks))
        self.assertEqual(set(ranks), {0, 1, 2})


if __name__ == "__main__":
    main(sys.modules[__name__])

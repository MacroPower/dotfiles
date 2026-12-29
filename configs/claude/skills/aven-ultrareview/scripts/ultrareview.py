#!/usr/bin/env python3
"""Run state and aven writes for the aven-ultrareview skill.

Run every command from inside the repository. The run directory holds
state.json, rules.md, notes.md, fixes.md, and one directory per task.
Each host records the path of the run directory of each repository in a
file of its own, in the directory that the DOTFILES_SKILL_RUNS_DIR
variable names. So a later session of the host finds the run without
arguments. Every session continues that run. Sandboxed commands can
write that directory, and they cannot write the git config of a
repository. Each host keeps its own records, because the run directory
of one host does not exist on another host that mounts the same
repository.

A run reviews aven tasks and changes only those tasks. The agents of
review_task.py edit the description, the title, the labels, and the
links of a task. This script writes the rest: the review marker, the
notes, and each field that the user decides.

The marker is the metadata key review. Its value counts the reviews that
the task has passed. A run with --pass N reviews each open task whose
count is less than N. Filters of the init command narrow the queue by
status, by priority, by label, and by epic. Each run adds at most one
review per task, so each approval of a task in one run writes the same
count. A task whose latest review did not end in an approval loses the
marker.

Each task runs in launches. A launch is a chain of subagents that run one
after another, such as a reviewer and a reviser. The loop of
review_task.py decides which agent comes next, and launch.py keeps the
state of the launch in the directory of the task. The next and relaunch
commands begin a launch, and they print one AGENT line per task. The line
holds the input of the Agent tool for the first agent. The caller starts
that agent, and Claude Code notifies the caller when it ends. The step
command then records the result of the agent and prints the AGENT line of
the next one. Each agent reads its assignment from a file and writes its
result to a file, so neither text enters the context of the caller.

After the last agent of a launch, the step command applies the result of
the launch. Each decision that belongs to the user becomes an ask. The
asks command prints the open asks as data, the caller writes the questions
of one AskUserQuestion call from them, and the answer command applies each
answer. The defer command ends asks without an answer and writes each one
into its task as a note. Each command that settles a task without a
launch also writes into the task each answer that no launch applied. A
fix that the review of another task handed to the task is such an answer.

An option of a question can name tasks to close, such as a duplicate of
the task under review. The answer command closes those tasks when the
user picks the option. A close ends the other open questions of the
closed task. The script writes each of them into the task as a note and
prints it, so that the caller can tell the user. The script does the same
for the open questions of a task that moves to another project or that the
set command settles. Such a task remains open, so the script also reports
its Close ask in this way.

A task that passed its review and then gets only such fixes takes a
light launch. One reviser checks and applies the fixes, and no reviewer
reads the task again unless the reviser asks for one. The next command
starts the light launches after every other task that can start, so one
launch collects the fixes of several reviews. A task that waits for its
light launch does not hold back the tasks that depend on it. The script
lists the queued fixes of the run in fixes.md. The agents read that file
and do not report the same fault again.

A run does not launch a task that moved to another project. Such a task
gets each later answer and each later fix as a note.

When a task becomes reviewed, the step command deletes each file larger
than 100 KiB in the scratch directory of the task. The smaller files
remain, such as patches and probe tests, because the agents of later
reviews read them. A task in any other state keeps every file.

After the asks command prints a batch, the user is answering until no
ask is open, and each action leads back to the asks command.

The file command turns accepted issue asks into tasks. It creates each
task with its type label, its epic, and its related links, adds the task
to the run, and writes a line to notes.md. It records each task that it
creates at once, with the type and the epic. So a second call after an
error finishes that task and does not create another one.

A launch ends in an error when one of its agents returns no valid result
twice. The step command still stores the questions, the proposal, the
issues, and the fixes of the agents that finished, and the task gets one
relaunch. An agent that a usage limit or an expired login stops does not
count. The launch then waits for the same agent, and the task remains
inflight. After a usage limit, the next command starts an agent again only
with --usage-reset, and the action says how to check that the limit has
reset. After an expired login, it starts an agent again only with
--signed-in, and the action says to ask the user to run /login. The step
command does not recognize every error text of an expired login, as the
comment of EXPIRED_LOGIN in launch.py says. An agent with another text
counts as an agent that returned nothing.

A launch outlives its session. In a new session, the step command without
an output file prints the agent that the launch waits for again, unless
that agent wrote its result before the earlier session ended.

The pause command records in state.json that the run is paused. The
next command then does not start a task, and relaunch takes only an
inflight task. So the reviews that already started can finish. The caller
still runs step for their agents and asks the open questions. Each ACTION line
says that the run is paused, and it names the resume command, which ends
the pause.

The build caches of the agents can fill the disk of the home directory.
Until the run ends, each ACTION line says when that disk has less free
space than the floor of the run. The --disk-floor-gb flag of init and
config sets the floor, and a floor of 0 turns the check off.

Each command that changes the run ends with an ACTION line, which names
what the caller does next. The line of a step that takes a longer
procedure names the file of the references directory that holds it.

A home-manager switch can also change SKILL.md while a session holds the
earlier text in its context. So the run records the version of the text
that each session loaded. After a command of the session finds another
version installed, each ACTION line tells the session to read SKILL.md
again before it takes the action.
"""

import argparse
import fcntl
import hashlib
import json
import os
import re
import shlex
import shutil
import socket
import subprocess
import sys
import time
from contextlib import contextmanager, suppress
from pathlib import Path

import launch
from review_task import DECISION, ORCHESTRATOR, close_as, review_task, survivor_of

STATES = ("pending", "inflight", "waiting", "reviewed", "closed", "noted")
# The states of a task that the run has finished with.
SETTLED = ("reviewed", "closed", "noted")
PRIORITY = {"urgent": 0, "high": 1, "medium": 2, "low": 3, "none": 4}
AVEN_OPEN = ("inbox", "backlog", "todo", "active")
# The statuses of the queue of a run without a --status filter. An
# active task has an implementer, so the queue leaves it out.
QUEUED = ("inbox", "backlog", "todo")
# The roles of review_task.py that take a model of their own. The
# challenger runs on the model of the reviewer role.
ROLES = ("reviewer", "reviser")
# The role whose model the agents of every other role run on, when
# their role has no model of its own.
DEFAULT_ROLE = "default"
# The environment variable that names the directory in which this host
# records the run directory of each repository. home/claude.nix sets it
# to a directory of the state home that sandboxed commands can write.
# configs/claude/skills/aven-ultraclose/scripts/ultraclose.py reads
# the same variable, and its record_file(), record_text(),
# recorded_run(), and record_run() match the functions of this
# script, so update both scripts together.
RUNS_DIR = "DOTFILES_SKILL_RUNS_DIR"
# The directory in RUNS_DIR that holds the records of this skill.
RECORDS = "aven-ultrareview"
# The directory in RECORDS that holds the work clone of each repository,
# as clone() names it.
WORK = "work"
# The environment variable in which Claude Code names the session of
# each command that it runs.
SESSION = "CLAUDE_CODE_SESSION_ID"
# The metadata key that counts the reviews that a task has passed.
MARKER = "review"
# The aven status that a close of each kind sets. The QUESTION and CLOSE
# schemas of review_task.py list the same kinds, so update both together.
CLOSE_STATUS = {
    "fixed": "done",
    "duplicate": "canceled",
    "invalid": "canceled",
    "wontfix": "canceled",
}
KINDS = ("question", "close", "proposal", "issue")
# The asks of a task that end when the task leaves the review.
OWN = ("question", "close")
# The outcome of each ask that a close of its task ends.
BY_CLOSE = "the user closed the task"
# The outcome of each ask that a move of its task to another project ends.
BY_MOVE = "the task moved to another project"
# The limits of one AskUserQuestion call. The asks command prints every
# open ask, because one question can cover several of them.
BATCH = 4
HEADER = 12
OPTIONS = (2, 4)
CREATE = "Create and review"
SKIP = "Skip"
CLOSE = "Close"
KEEP_OPEN = "Keep open"
APPLY = "Apply"
KEEP = "Keep"
# The Conventional Commits types that can label a task. Each issue names
# one, and the file command puts that label on the task of the issue.
# The ISSUE schema of review_task.py lists the same types, so update both
# together.
TYPES = ("feat", "fix", "docs", "refactor", "perf", "test", "build", "ci", "chore")
# The epic of each project that holds its standalone tasks. The
# track-issue skill tells every agent to use this exact title.
MISC = "Miscellaneous"
# The most open asks that the caller reads whole at one time. For more of
# them, each action names the short form of the asks command, because the
# whole data fills the context of the caller.
WHOLE_ASKS = 10
# The free space in GB that a run keeps on the disk when no
# --disk-floor-gb flag names another floor.
DISK_FLOOR_GB = 30


def skill_dir():
    """The directory of the skill, which holds the SKILL.md that the caller loaded.

    The path keeps the links of the skill directory.
    """
    return Path(__file__).absolute().parent.parent


def reference(name):
    """The path of a file in the references directory of the skill."""
    return skill_dir() / "references" / name


def text_version():
    """The version of the text that the skill gives the caller.

    The version is a hash of SKILL.md and of each file of the references
    directory. It leaves out the scripts, because the caller does not
    hold their text in its context.
    """
    skill = skill_dir()
    digest = hashlib.sha256()
    for file in (skill / "SKILL.md", *sorted(skill.glob("references/*.md"))):
        # A copy of the scripts without a SKILL.md still has a version.
        text = file.read_bytes() if file.is_file() else b""
        digest.update(file.name.encode() + hashlib.sha256(text).digest())
    return digest.hexdigest()[:12]


def die(msg):
    sys.exit(f"ultrareview: {msg}")


def warn(msg):
    print(f"ultrareview: warning: {msg}", file=sys.stderr)


def sh(*cmd, cwd, check=True):
    """Run a command, and return its process.

    With check, a failed command ends the script. The message gives the
    command quoted for a shell, so a caller can paste it to run it again.
    """
    p = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, check=False)
    if check and p.returncode:
        die(f"{shlex.join(cmd)} failed in {cwd}:\n{p.stdout}{p.stderr}")
    return p


def out(*cmd, cwd):
    return sh(*cmd, cwd=cwd).stdout.strip()


def aven_note(repo, ref, text):
    """Add a note to the aven task of a ref.

    The function sends the text to aven on standard input, so aven
    does not read a part of it as an option.
    """
    cmd = ["aven", "note", ref, "--stdin"]
    p = subprocess.run(
        cmd, cwd=repo, input=text, capture_output=True, text=True, check=False
    )
    if p.returncode:
        die(f"{shlex.join(cmd)} failed in {repo}:\n{p.stdout}{p.stderr}")


def shown(repo, ref):
    """The task of a ref as `aven show --full --json` prints it.

    The result is None when aven does not know the ref.
    """
    p = sh("aven", "show", ref, "--full", "--json", cwd=repo, check=False)
    if p.returncode:
        return None
    return json.loads(p.stdout)


def count_of(task):
    """The count of reviews that the marker of a shown task records.

    A task without the marker has the count 0, and so does a marker
    whose value is not an integer.
    """
    value = str((task.get("metadata") or {}).get(MARKER, ""))
    return int(value) if re.fullmatch(r"\d+", value) else 0


def is_open(task):
    return task["task"]["status"] in AVEN_OPEN and not task["task"]["deleted"]


def moved_to(st, full):
    """The project that a shown task of the run moved to, or None.

    aven finds a task by the part of its ref after the prefix. So the
    ref that the run holds still names a task after the move, though the
    prefix of the task changed. The result is None for a deleted task and
    for a task that aven does not know.
    """
    if full is None or full["task"]["deleted"]:
        return None
    project = full["task"]["project"]
    return project if project != st["config"]["project"] else None


def main_checkout():
    p = subprocess.run(
        ["git", "worktree", "list", "--porcelain"],
        capture_output=True,
        text=True,
        check=False,
    )
    if p.returncode:
        die("run this from inside a git repository")
    return p.stdout.splitlines()[0].split(" ", 1)[1]


def runs_top():
    """The directory that RUNS_DIR names.

    The command ends when RUNS_DIR does not name a directory.
    """
    top = os.environ.get(RUNS_DIR, "")
    if not top:
        die(
            f"the variable {RUNS_DIR} names no directory, so the command cannot"
            f" find the run of this repository. Set {RUNS_DIR} to the directory"
            " in which this host records its runs"
        )
    return top


def repo_key(repo):
    """The name of a main checkout and a hash of its path.

    Each repository of the host has a key of its own.
    """
    digest = hashlib.sha256(repo.encode()).hexdigest()[:16]
    return f"{Path(repo).name}-{digest}"


def record_file(repo):
    """The file in which this host records the run of a repository.

    The name of the file is the key of the repository, as repo_key()
    gives it. The command ends when RUNS_DIR does not name a directory.
    """
    return Path(runs_top(), RECORDS, f"{repo_key(repo)}.json")


def record_text(repo, run):
    """The text of the record that names a run directory of a repository.

    The record names the host as well. So a command can tell the run of
    another host when several hosts share the directory of RUNS_DIR.
    """
    record = {"repo": repo, "run": str(run), "host": socket.gethostname()}
    return json.dumps(record) + "\n"


def recorded_run(repo):
    """The run directory that this host records for a repository.

    Return the path of the run directory, the host that recorded it, and
    what keeps a command from the record. The path and the host are
    empty when this host does not record a run of the repository, or
    when the command cannot read the record. The last value then names
    the cause.
    """
    file = record_file(repo)
    try:
        record = json.loads(file.read_text())
        path, host = record["run"], record["host"]
        if not (isinstance(path, str) and path and isinstance(host, str)):
            raise ValueError("the record names no run directory or no host")
    except FileNotFoundError:
        return "", "", f"this host records no run of the repository in {file}"
    except (OSError, ValueError, KeyError, TypeError) as e:
        return "", "", f"the command cannot read the record {file} ({e!r})"
    return path, host, ""


def record_run(repo, run):
    """Record the run directory of a repository on this host.

    The function writes a new file and renames it over the record, so a
    reader never sees a part of a record. It raises OSError when it
    cannot write the record.
    """
    file = record_file(repo)
    tmp = file.with_name(f"{file.name}.{os.getpid()}.tmp")
    try:
        file.parent.mkdir(parents=True, exist_ok=True)
        tmp.write_text(record_text(repo, run))
        os.replace(tmp, file)
    finally:
        with suppress(OSError):
            tmp.unlink(missing_ok=True)


def named_run(repo):
    """The run directory that this host records for a repository.

    Return the directory, what keeps a command from the run, and whether
    the run belongs to another host. The directory is None when the host
    does not record a run, or when the directory does not hold a state
    file.
    The second value then names the cause. A run belongs to another host
    when another host recorded it and its directory does not exist on
    this host.
    """
    path, host, cause = recorded_run(repo)
    if not path:
        return None, cause, False
    if Path(path, "state.json").is_file():
        return Path(path), "", False
    if host != socket.gethostname() and not Path(path).exists():
        cause = (
            f"the host {host} recorded the run at {path} in {record_file(repo)},"
            " and that directory does not exist on this host"
        )
        return None, cause, True
    cause = f"{record_file(repo)} names the run at {path}, which holds no state.json"
    return None, cause, False


def run_dir(repo):
    run, cause, elsewhere = named_run(repo)
    if elsewhere:
        die(
            f"{cause}, so the run belongs to another host. This host has no run"
            " of this repository. Start one with init"
        )
    if run is None:
        die(f"no run found, because {cause}. Start one with init")
    return run


def session():
    """The ID of the Claude Code session that runs this command.

    The ID is empty for a command that runs outside a session.
    """
    return os.environ.get(SESSION, "")


@contextmanager
def locked(path):
    with open(path, "w") as f:
        fcntl.flock(f, fcntl.LOCK_EX)
        yield


def replace_text(path, text):
    """Write a file whole, so a reader never sees a part of it."""
    tmp = path.with_name(f"{path.name}.tmp")
    tmp.write_text(text)
    tmp.replace(path)


def fixes_text(st):
    """The text of fixes.md, which lists each fix that no launch has applied.

    Before an agent reports a fault in the text of another task, it prints
    the section of that task. The command in issues_rule() of
    review_task.py finds the section by its heading. Without the list, the
    reviews of several tasks report the same fault in other words.
    """
    parts = ["# Queued fixes\n"]
    for ref, t in sorted(st["tasks"].items()):
        rows = [
            f"- From the review of {x['from']}: {x['problem']}\n  Change: {x['fix']}\n"
            for x in t["answers"]
            if x.get("from")
        ]
        if rows:
            parts.append(f"## {ref}\n\n{''.join(rows)}")
    if len(parts) == 1:
        parts.append("No fix is queued.\n")
    return "\n".join(parts)


def save(run, st):
    replace_text(run / "state.json", json.dumps(st, indent=1, sort_keys=True) + "\n")
    replace_text(run / "fixes.md", fixes_text(st))


def record_loaded(loaded):
    """Record in loaded the version of the skill text that this session loaded.

    The session loaded the text immediately before its first command, so
    that command records the installed version. When a later command finds
    another version, it replaces the record with an empty text, which
    does not equal any version. The session then follows the text that
    reread() names in place of the one that it loaded. So reread() returns
    its instruction from then on, even after a switch installs the loaded
    version again.
    """
    if mine := session():
        version = text_version()
        if loaded.setdefault(mine, version) != version:
            loaded[mine] = ""


@contextmanager
def edited(run, claim=True):
    """Load state.json under a lock, and save it when the block ends.

    With claim, the state then names the session of the command. After
    that, status does not tell the caller to relaunch the inflight tasks
    of an earlier session.

    With or without claim, record_loaded() also updates the version of
    the skill text that the session loaded.

    The function also saves the state when the block ends the command
    with an error. A command records each aven write that it finishes,
    and the record must outlive a later write that fails. So each
    command changes the state of a task only after its last write.
    """
    with locked(run / "state.lock"):
        st = json.loads((run / "state.json").read_text())
        record_loaded(st.setdefault("loaded", {}))
        if claim and (mine := session()):
            st["session"] = mine
        try:
            yield st
        finally:
            save(run, st)


def read(run):
    """Load state.json under a lock, for a command that changes nothing."""
    with locked(run / "state.lock"):
        return json.loads((run / "state.json").read_text())


def held(st, ref):
    """The ref of a task of the run, as the state spells it."""
    for known in st["tasks"]:
        if known.lower() == ref.lower():
            return known
    die(f"the run does not hold {ref}. Add it with add {ref}")


def in_state(st, *states):
    return sorted(r for r, t in st["tasks"].items() if t["state"] in states)


def order(st, refs):
    """Sort refs by the priority of their tasks, highest first."""
    return sorted(refs, key=lambda r: (PRIORITY.get(st["tasks"][r]["priority"], 4), r))


def links(repo, ref):
    """The dependencies of a task, as `aven show` names them.

    Return the refs of the tasks that the task depends on and the refs
    of the tasks that depend on it. Both lists are empty when aven does
    not know the ref.
    """
    deps = (shown(repo, ref) or {}).get("dependencies") or {}
    return (
        [d["ref"] for d in deps.get("depends_on") or ()],
        [d["ref"] for d in deps.get("blocks") or ()],
    )


def blocker(st, ref):
    """The task of the run that keeps a pending task from starting.

    The reviewers of a task can read each task that it links with a
    dependency. So a task waits while a task that depends on it is
    inflight, and while a task that it depends on is unsettled. A task
    that it depends on settles first, so its reviewers read the settled
    text. The result is None when the task can start.

    A pending task whose next launch is light does not hold back the
    tasks that depend on it. A review already approved its text, and
    fixes.md lists its queued fixes. The reviews of those tasks can hand
    it more fixes, and its light launch then applies all of them.

    aven refuses a cycle of dependencies. So each chain of waits ends at
    a task that can start, at an inflight task, or at a waiting task.
    """
    unsettled = {
        r.lower(): r
        for r, t in st["tasks"].items()
        if r != ref and t["state"] in ("pending", "inflight", "waiting")
    }
    if not unsettled:
        return None
    after, before = links(st["config"]["repo"], ref)
    for dep in after:
        found = unsettled.get(dep.lower())
        if found and not (
            st["tasks"][found]["state"] == "pending" and light(st["tasks"][found])
        ):
            return found
    for dep in before:
        found = unsettled.get(dep.lower())
        if found and st["tasks"][found]["state"] == "inflight":
            return found
    return None


def light(t):
    """Whether the next launch of a task applies only fixes to an approved text.

    Such a launch runs one reviser, and the reviser asks for a reviewer
    only when a fix changes the work that the task describes. A task
    qualifies when its latest result was an approval and each of its
    answers is a fix from the review of another task. Any other answer,
    and the `add` command, bring the reviewer back. So does a light
    launch that ends in an error after its reviser finished, because the
    reviser asked for a reviewer.
    """
    return bool(
        t.get("passed")
        and not t.get("full")
        and t["answers"]
        and all(x.get("from") for x in t["answers"])
    )


def startable(st):
    """Yield each pending task that can start, highest priority first.

    The tasks whose launch is light come last, whatever their priority.
    The reviews that run before them can hand them more fixes, and one
    launch then applies all of them.

    The generator checks each task against the state at the moment that
    it reaches the task. So a caller that starts each task that it takes
    keeps a later task from starting beside a linked task.
    """
    refs = order(st, in_state(st, "pending"))
    for ref in sorted(refs, key=lambda r: light(st["tasks"][r])):
        if st["tasks"][ref]["state"] == "pending" and blocker(st, ref) is None:
            yield ref


# Queue


def listed(cfg):
    """The tasks that pass the filters of a run, as `aven list --json` prints them.

    aven refuses --open beside --status, so a run with a status filter
    lists the tasks of that status alone. aven list has no filter for an
    epic, so the function applies the epic filter itself.
    """
    f = cfg["filters"]
    cmd = ["aven", "list", "--json", "--project", cfg["project"]]
    cmd += ["--status", f["status"]] if f.get("status") else ["--open"]
    for dim in ("priority", "label"):
        if f.get(dim):
            cmd += [f"--{dim}", f[dim]]
    rows = json.loads(out(*cmd, cwd=cfg["repo"]))
    # A run can continue from a state file that has no epic filter.
    if epics := f.get("epic"):
        rows = [t for t in rows if (t.get("epic_parent") or {}).get("ref") in epics]
    return rows


def unheld(st):
    """The tasks of the queue that the run does not hold.

    The queue of a run with --manual is empty. `aven list --json` does
    not print metadata, so the function reads the count of each task
    from `aven show`.
    """
    cfg = st["config"]
    if cfg["manual"]:
        return []
    statuses = (cfg["filters"]["status"],) if cfg["filters"].get("status") else QUEUED
    rows = []
    for t in listed(cfg):
        if t["deleted"] or t["is_epic"] or t["status"] not in statuses:
            continue
        if t["ref"] in st["tasks"]:
            continue
        full = shown(cfg["repo"], t["ref"])
        if full is None or count_of(full) >= cfg["pass"]:
            continue
        rows.append({"ref": t["ref"], "title": t["title"], "priority": t["priority"]})
    return rows


def new_task(title, priority):
    return {
        "title": title,
        "priority": priority,
        "state": "pending",
        # The count of reviews that the task had passed at its first launch
        # of the run.
        "count": 0,
        # Whether the task carried the marker at its last launch.
        "marked": False,
        # The number of the next review round. The rounds of history.md
        # continue from one launch to the next.
        "round": 1,
        # Whether the next launch gets the full count of rounds, though it
        # follows a launch of the run. The add command sets it, and so does
        # an error after an agent changed the task. launch_rounds reads it.
        "full": False,
        # Whether the latest result of the task in the run was an
        # approval that still holds. An error keeps the approval only
        # when the task gets a relaunch and no agent of the launch changed
        # the task. light reads it.
        "passed": False,
        "launches": 0,
        # The errors since the last result. A launch that a usage limit
        # or an expired login stopped does not count.
        "errors": 0,
        # The answers of the user that a launch has not yet applied, and
        # the fixes that the reviews of other tasks handed to the task.
        # Each fix holds a from field with the ref of the task whose
        # review found it. launch_input passes each fix apart from the
        # answers of the user.
        "answers": [],
        # The questions and the issues of the earlier launches. The
        # agents of a later launch do not raise them again.
        "asked": [],
        "reported": [],
        # The aven writes of the result that the step command has
        # finished, so a second call does not repeat one.
        "applied": [],
        "snapshot": False,
    }


def sync_tasks(st):
    """Settle each waiting or pending task that left the queue outside the run.

    A task that someone closed becomes closed. An open task that someone
    moved to another project becomes noted, because the run reviews only
    the tasks of its own project. Each such task that aven still shows gets
    a note for each answer that no launch applied. A close also ends the
    open questions of the task, and a move also ends its Close ask. The task
    gets a note for each of them, and a warning names each of them.
    """
    cfg = st["config"]
    for ref in in_state(st, "pending", "waiting"):
        full = shown(cfg["repo"], ref)
        if full is None or not is_open(full):
            questions = asks_of(st, ref, kinds=("question",))
            if full is not None and not full["task"]["deleted"]:
                note_answers(st, cfg["repo"], ref)
                for ask in questions:
                    note_unanswered(cfg["repo"], ask)
            for ask in questions:
                warn_ended(ask, "closed outside the run")
            st["tasks"][ref]["state"] = "closed"
            for ask in asks_of(st, ref, kinds=(*OWN, "proposal")):
                settle(ask, "the task closed outside the run")
        elif project := moved_to(st, full):
            note_answers(st, cfg["repo"], ref)
            note_open(st, cfg["repo"], ref)
            st["tasks"][ref]["state"] = "noted"
            warn(f"{ref} moved to the project {project}, so this run stops its review")
            for ask in leave(st, ref, BY_MOVE):
                warn_ended(ask, "moved to another project")


# Asks


def asks_of(st, ref=None, kinds=KINDS, states=("open",)):
    return [
        a
        for a in st["asks"]
        if a["state"] in states
        and a["kind"] in kinds
        and (ref is None or a["ref"] == ref)
    ]


def answering(st):
    """Whether the user is answering the open asks of the run.

    The asks command records the batch that it prints. The user is
    answering from then until no ask is open.
    """
    return "batch" in st and bool(asks_of(st))


def many_asks(st):
    return len(asks_of(st)) > WHOLE_ASKS


def asks_command(st):
    """The form of the asks command that fits the number of open asks."""
    return f"`ultrareview.py asks{' --short' if many_asks(st) else ''}`"


def ask_again(st):
    """What an action that starts tasks adds while the user is answering."""
    if not answering(st):
        return ""
    return f" Then run {asks_command(st)} again in the same turn."


def new_ask(st, kind, ref, data):
    if not asks_of(st):
        # The user has answered or deferred each earlier ask, so the
        # user is not answering this one yet.
        st.pop("batch", None)
    n = st["nextAsk"]
    st["nextAsk"] = n + 1
    ask = {"id": f"A{n}", "kind": kind, "ref": ref, "state": "open", "data": data}
    st["asks"].append(ask)
    return ask


def settle(ask, how):
    ask["state"] = "settled"
    ask["outcome"] = how


def find_ask(st, ask_id, states=("open",)):
    for a in st["asks"]:
        if a["id"].lower() == ask_id.lower():
            if a["state"] not in states:
                die(f"the ask {a['id']} is {a['state']}, not {' or '.join(states)}")
            return a
    die(f"the run does not hold the ask {ask_id}. status lists each ask")


def clip(text, limit):
    text = " ".join(text.split())
    return text if len(text) <= limit else text[: limit - 3].rstrip() + "..."


def proposal_text(data):
    parts = [f"{k} {data[k]}" for k in ("status", "priority", "project") if data.get(k)]
    return ", ".join(parts)


def view_option(option):
    """An option of a question, whose closes name the surviving task of a duplicate."""
    if not option.get("closes"):
        return option
    closes = [{**c, "duplicate_of": survivor_of(c)} for c in option["closes"]]
    return {**option, "closes": closes}


def ask_view(st, ask):
    """One ask as the data from which the orchestrator writes its question.

    The orchestrator writes each question of its AskUserQuestion call
    itself. It adds what its session knows, marks the option that it
    recommends, and can add options of its own. The view names the ref,
    the title, and the evidence, because the dialog can hide the earlier
    output of the session. For the close, proposal, and issue kinds, the
    options hold the labels that the answer command acts on. Any other
    answer reaches the orchestrator as the user's own words. For the
    question kind, the answer command also acts on the label of an option
    with a closes list, and it closes each task of that list.
    """
    ref, d = ask["ref"], ask["data"]
    view = {"id": ask["id"], "kind": ask["kind"], "ref": ref, "title": st["tasks"][ref]["title"]}
    if ask["kind"] == "question":
        return {
            **view,
            "question": d["question"],
            "header": d.get("header") or "",
            "options": [view_option(o) for o in d["options"]],
        }
    if ask["kind"] == "close":
        status = CLOSE_STATUS[d["kind"]]
        view["close"] = d["kind"]
        if survivor := survivor_of(d):
            view["duplicate_of"] = survivor
        return {
            **view,
            "evidence": d["evidence"],
            "options": [
                {
                    "label": CLOSE,
                    "description": f"Set the task to {status}, and record the"
                    " evidence in a note.",
                },
                {
                    "label": KEEP_OPEN,
                    "description": "Keep the task open. The review continues, and"
                    " it treats the task as valid.",
                },
            ],
        }
    if ask["kind"] == "proposal":
        return {
            **view,
            "proposal": proposal_text(d),
            "reason": d.get("reason", ""),
            "options": [
                {"label": APPLY, "description": f"Set {proposal_text(d)}."},
                {"label": KEEP, "description": "Leave the task as it is."},
            ],
        }
    return {
        **view,
        "issue": d["title"],
        "type": d.get("type") or "",
        "split": bool(d.get("split")),
        "description": clip(d["description"], 400),
        "file": d["file"],
        "options": [
            {
                "label": CREATE,
                "description": "File the issue as a new task, and send that task"
                " through the review.",
            },
            {
                "label": SKIP,
                "description": "Do not file the issue. A note on the reviewed task"
                " records it.",
            },
        ],
    }


def release(st, ref):
    """Return a waiting task to pending after the last of its own asks."""
    t = st["tasks"][ref]
    if t["state"] == "waiting" and not asks_of(st, ref, kinds=OWN):
        t["state"] = "pending"


def hand_fix(st, repo, ref, fix):
    """Hand a fault that the review of ref found in another task to that task.

    A fault in the text of a task, such as a wrong claim or a stale title,
    takes an edit of that task, not a task of its own. So the user does
    not get a question about it. A task of the run gets the fix in its
    list of answers, tagged with the ref of the review that found it.
    The reviser of its next launch applies the fix. A settled task
    returns to pending for that launch, which is light when the task
    passed its review. When the task settles before a launch applies the
    fix, note_answers writes the fix into the task as a note. A closed
    task, a task that moved to another project, or a task outside the
    run gets the fix as a note at once.
    """
    target_ref = fix["ref"].strip().upper()
    question = f"The review of {ref} found a fault in the text of this task: {fix['problem']}"
    answer = f"Apply this fix: {fix['fix']}"
    target = st["tasks"].get(target_ref)
    full = shown(repo, target_ref)
    if target is not None and target["state"] != "closed" and not moved_to(st, full):
        target["answers"].append(
            {
                "question": question,
                "answer": answer,
                "from": ref,
                "problem": fix["problem"],
                "fix": fix["fix"],
            }
        )
        if target["state"] in SETTLED:
            target["state"] = "pending"
            target["errors"] = 0
        print(f"FIX {target_ref} gets the fix from {ref} in its next launch")
        return
    if full is None:
        warn(f"the review of {ref} names {target_ref}, which aven does not know: {fix['problem']}")
        return
    aven_note(repo, target_ref, f"{question}\n\n{answer}")
    print(f"FIX {target_ref} got the fix from {ref} as a note")


def note_answers(st, repo, ref):
    """Write into a task, as notes, each of its answers that no note records.

    Each command that settles a task without a launch calls this
    function before it settles the task. The answer command writes each
    answer of the user into a note when the user gives it. The other
    answers, such as a fix that the review of another task handed to
    this task, exist only in the run until a launch applies them. So
    without this note, a task that settles first loses them. Each answer
    remains in the run, so a later launch of the task still applies it.
    """
    for answer in st["tasks"][ref]["answers"]:
        if not answer.get("noted"):
            aven_note(repo, ref, f"{answer['question']}\n\n{answer['answer']}")
            answer["noted"] = True


def note_open(st, repo, ref):
    """Write each open ask that leave() ends into its task as a note.

    The writes can fail, so a caller runs this function before it changes
    the state of the task.
    """
    for ask in asks_of(st, ref, kinds=OWN):
        note_unanswered(repo, ask)


def leave(st, ref, how):
    """End the asks of a task that leaves the review and remains open.

    The function returns the asks that it ended. The caller writes them
    into the task with note_open() before the call, and reports them after
    it.
    """
    asks = asks_of(st, ref, kinds=OWN)
    for ask in asks:
        settle(ask, how)
    return asks


def decision(text):
    return f"{DECISION} {text}"


def note_once(repo, ask, ref, text):
    """Write a note that follows from the answer to an ask into a task.

    A later aven write of the command can fail and leave the ask unsettled
    for a second call. So the ask records the ref and the text of each
    note, and the second call does not write the same note again. An option
    can close several tasks with one text, and each of them gets the note.
    """
    written = ask.setdefault("notes", [])
    if [ref, text] not in written:
        aven_note(repo, ref, text)
        written.append([ref, text])


def unanswered(ask):
    """What the note of a question or Close ask says when it ends without an answer."""
    d = ask["data"]
    if ask["kind"] == "close":
        return (
            f"the review proposed to close this task as {close_as(d)}, and the user"
            f" has not decided. {d['evidence']}"
        )
    options = "; ".join(o["label"] for o in d["options"])
    return (
        f"the review asked a question that the user has not answered. {d['question']}"
        f" Options: {options}"
    )


def note_unanswered(repo, ask):
    """Write a question or Close ask that ends without an answer into its task.

    The ask records the note, so a second call of a command that failed
    after this write does not write the note again.
    """
    if not ask.get("noted"):
        aven_note(repo, ask["ref"], decision(unanswered(ask)))
        ask["noted"] = True


def ended_text(ask):
    """The question of a question or Close ask, as the caller tells it to the user."""
    d = ask["data"]
    if ask["kind"] == "close":
        return json.dumps(f"Close this task as {close_as(d)}? {d['evidence']}")
    return json.dumps(d["question"])


def print_ended(asks):
    """Print each ask that a command ended without an answer."""
    for ask in asks:
        print(f"ENDED {ask['id']} {ask['ref']} {ended_text(ask)}")


def warn_ended(ask, event):
    """Name an ask that an event outside the run ended without an answer."""
    warn(
        f"{ask['ref']} {event}, which ends the question {ask['id']} without an answer."
        f" Tell the user: {ended_text(ask)}"
    )


def option_of(ask, text):
    """The option of a question ask whose label an answer names, or None."""
    for option in ask["data"]["options"]:
        if chosen(text, option["label"]):
            return option
    return None


def close_task(st, repo, ask, ref, kind, survivor, body, keep=()):
    """Close a task that the user decided to close, and end its review.

    The answer to the ask decided the close. The survivor is the task that
    remains open after the close of a duplicate. The run might not hold the
    closed task. keep holds the asks that the caller settles itself.

    The close ends each other ask of the task except its issues. An open
    question can still matter after the close, so the function writes it
    into the task as a note and prints it. A Close ask or a Triage ask
    decides only a field of the closed task, so it ends without a note.
    """
    questions = [a for a in asks_of(st, ref, kinds=("question",)) if a not in keep]
    if kind == "duplicate":
        sh("aven", "related", "add", ref, survivor, cwd=repo, check=False)
    note_once(repo, ask, ref, decision(body))
    t = st["tasks"].get(ref)
    if t is not None:
        note_answers(st, repo, ref)
    for question in questions:
        note_unanswered(repo, question)
    sh("aven", "edit", ref, "--status", CLOSE_STATUS[kind], cwd=repo)
    if t is None:
        return
    t["state"] = "closed"
    for ended in asks_of(st, ref, kinds=(*OWN, "proposal")):
        if ended not in keep:
            settle(ended, BY_CLOSE)
    print_ended(questions)


# Worktrees


def clone_path(repo):
    """The path of the work clone of a repository, whose main checkout is repo."""
    return Path(runs_top(), RECORDS, WORK, repo_key(repo), "repo.git")


def clone(repo, base):
    """The work clone of a repository, created and synced with its main checkout.

    The agents build and test in a worktree of a bare clone of the
    repository. A sandboxed command cannot write the worktree records of
    the main checkout of the session. It can write the directory of
    RUNS_DIR, where the clone lies. The function creates the clone when
    it does not exist, and it sets the branch BASE of the clone to the
    branch BASE of the main checkout. Return the path of the clone.
    """
    path = clone_path(repo)
    if not (path / "HEAD").exists():
        path.parent.mkdir(parents=True, exist_ok=True)
        # git clones into a directory of its own, and a rename then puts
        # the clone at its path. So a command that stops during the clone
        # does not leave a part of a clone at the path.
        tmp = path.with_name(f"{path.name}.{os.getpid()}.tmp")
        shutil.rmtree(tmp, ignore_errors=True)
        sh(
            "git", "clone", "-q", "--bare", "--no-tags", "--single-branch",
            "--branch", base, repo, str(tmp), cwd=path.parent,
        )
        try:
            tmp.rename(path)
        except OSError:
            # Another command created the clone during this one.
            shutil.rmtree(tmp, ignore_errors=True)
            if not (path / "HEAD").exists():
                raise
    sh(
        "git", "fetch", "-q", "--no-tags", "--no-write-fetch-head", repo,
        f"+refs/heads/{base}:refs/heads/{base}", cwd=path,
    )
    return path


def worktree(run, ref):
    """The throwaway checkout in which the agents of a task build and test.

    The directory lies outside the repository, so git does not list it
    as an untracked file of the main checkout. Its name holds the ref,
    because git names the record of a worktree after its directory.
    """
    return run / "tasks" / ref / f"review-{ref}"


def drop_worktree(repo, wt):
    """Remove the worktree of a task, and return whether git removed it.

    The repo argument names the main checkout, and the worktree belongs
    to its work clone. A failure prints a warning and does not end the
    command, because the caller has already written the result of the
    task.
    """
    repo = clone_path(repo)
    if not repo.exists():
        shutil.rmtree(wt, ignore_errors=True)
        return not wt.exists()
    if not wt.exists():
        sh("git", "worktree", "prune", cwd=repo, check=False)
        return True
    p = sh("git", "worktree", "remove", "--force", str(wt), cwd=repo, check=False)
    if p.returncode and wt.exists():
        # git has no record of a directory that an earlier removal left
        # in part, so the script deletes that directory itself.
        shutil.rmtree(wt, ignore_errors=True)
        sh("git", "worktree", "prune", cwd=repo, check=False)
    if wt.exists():
        warn(
            f"cannot remove the worktree {wt}: {p.stderr.strip()}. Remove it with"
            f" `git worktree remove --force {shlex.quote(str(wt))}` in {repo}"
        )
        return False
    return True


def drop_scratch(repo, run, ref):
    """Delete each file larger than 100 KiB in the scratch directory of a task.

    The agents of later reviews read the smaller files, such as patches
    and probe tests. A failure prints a warning and does not end the
    command, because the caller has already written the result of the
    task.
    """
    scratch = str(run / "tasks" / ref / "scratch")
    # Go makes the directories of its module cache read-only, and find
    # cannot delete a file in a read-only directory.
    sh("chmod", "-R", "u+rwX", scratch, cwd=repo, check=False)
    large = ("-type", "f", "-size", "+100k")
    p = sh("find", scratch, *large, "-delete", cwd=repo, check=False)
    if p.returncode:
        # find prints one line per file that it cannot delete.
        cause = p.stderr.strip().partition("\n")[0]
        warn(f"cannot delete the large files of the directory {scratch}: {cause}")


def end_launch(repo, run, ref, why):
    """Remove the worktree of a launch that an answer ended, and return the action.

    The agent of the launch can still run, and the step command refuses its
    task. So the action tells the caller not to run step, and why completes
    that sentence.
    """
    drop_worktree(repo, worktree(run, ref))
    return (
        f" The agent of {ref} can still run. When it ends, do not run"
        f" `ultrareview.py step` for it, because {why}."
    )


def add_worktree(st, run, ref):
    """Create the worktree of a launch at the tip of the base branch.

    The worktree belongs to the work clone of the repository, as clone()
    says. The command ends when git cannot create the worktree. Return
    the path of the worktree.
    """
    cfg = st["config"]
    wt = worktree(run, ref)
    if not drop_worktree(cfg["repo"], wt):
        die(f"cannot remove the earlier worktree {wt}, so the command started no launch")
    work = clone(cfg["repo"], cfg["base"])
    sh("git", "worktree", "add", "-q", "--detach", str(wt), cfg["base"], cwd=work)
    return wt


# Launches


def models(cfg):
    """The model of each role of review_task.py that has one.

    A role without a model of its own takes the default model of the
    run. The result leaves out each role that then has no model, so the
    agents of that role follow the session model.
    """
    held_models = cfg.get("models", {})
    default = held_models.get(DEFAULT_ROLE)
    found = {role: held_models.get(role) or default for role in ROLES}
    return {role: model for role, model in found.items() if model}


def role_models(held_models, flags):
    """The models of a run after the --model flags of a command.

    A flag with an empty model removes the model of its role.
    """
    merged = dict(held_models)
    for role, model in flags or []:
        if model:
            merged[role] = model
        else:
            merged.pop(role, None)
    return merged


def held_launch(run, ref):
    """The launch of an inflight task, which must be able to continue."""
    try:
        return launch.Launch(run / "tasks" / ref, review_task)
    except launch.LaunchError as e:
        die(
            f"the launch of {ref} cannot continue: {e}. Start a new launch with"
            f" `ultrareview.py relaunch {ref}`"
        )


def print_agent(st, held_by):
    """Print the AGENT line of the agent that a launch waits for."""
    script = skill_dir() / "scripts" / "launch.py"
    print(f"AGENT {json.dumps(held_by.agent(models(st['config']), script))}")


def stopped_tasks(st):
    """The inflight tasks whose agent waits for the end of a usage limit or a login."""
    return [r for r in in_state(st, "inflight") if st["tasks"][r].get("stopped")]


def launch_rounds(cfg, t):
    """The count of review rounds of the next launch of a task.

    The cap of each launch counts from the first round of that launch. A
    launch that only applies answers to a task that an earlier launch of
    the run reviewed gets one round. Such answers are the answers of the
    user to questions and the fixes that the reviews of other tasks hand
    to the task. Each answer that changes what the task covers carries
    the full flag. A split, a routed issue, and a close that the user
    turned down give such answers. Each launch with such an answer gets
    the full count of the run. So do the first launch of a task, the
    launch after `add` of a settled task, and the launch after an error
    that left a change to the task without a review. A light launch
    reviews the task only when its reviser asks for a reviewer, and the
    count then applies to that review.
    """
    if (
        t["round"] > 1
        and t["answers"]
        and not t.get("full")
        and not any(x.get("full") for x in t["answers"])
    ):
        return 1
    return cfg["rounds"]


def launch_input(st, run, ref, wt):
    """The input of review_task() for the next launch of a task.

    The resume object passes the answers of the user, the answers of the
    orchestrator, and the routed fixes of the task in lists of their own.
    In one list, the agents read each fix or each answer of the
    orchestrator as an answer of the user and credit the user with it.
    Later reviews then quote that claim as a decision of the user. The
    light field tells the loop that the reviser of the fixes decides
    whether a reviewer reads the task.

    The input does not hold the models of the run. print_agent() reads
    them for each agent, so a config change applies to the next agent of a
    launch that runs.
    """
    cfg, t = st["config"], st["tasks"][ref]
    task = {"ref": ref, "title": t["title"], "dir": str(run / "tasks" / ref), "wt": str(wt)}
    if t["round"] > 1 or t["answers"] or t["asked"] or t["reported"]:
        task["resume"] = {
            "round": t["round"],
            "answers": [
                {"question": x["question"], "answer": x["answer"]}
                for x in t["answers"]
                if not x.get("from") and not x.get("reason")
            ],
            "orchestrated": [
                {"question": x["question"], "answer": x["answer"], "reason": x["reason"]}
                for x in t["answers"]
                if x.get("reason")
            ],
            "fixes": [
                {"from": x["from"], "problem": x["problem"], "fix": x["fix"]}
                for x in t["answers"]
                if x.get("from")
            ],
            "asked": t["asked"],
            "reported": t["reported"],
            "light": light(t),
        }
    return {
        "run": str(run),
        "repo": cfg["repo"],
        "base": cfg["base"],
        "rounds": launch_rounds(cfg, t),
        "task": task,
    }


def start(st, run, ref):
    """Start one launch of a task, and print the AGENT line of its first agent.

    The launch does not write an aven field. The first launch of a task in
    the run reads the count of the task, and a later launch keeps that
    count. The step command sets the marker to the count plus 1, so the
    run adds at most one review to the task.
    """
    cfg, t = st["config"], st["tasks"][ref]
    repo = cfg["repo"]
    full = shown(repo, ref)
    if full is None or not is_open(full):
        die(f"{ref} is not an open task of aven")
    if project := moved_to(st, full):
        die(
            f"{ref} moved to the project {project}, and this run reviews the project"
            f" {cfg['project']}. End its review in this run with"
            f" set {ref} noted --note '<reason>'"
        )
    d = run / "tasks" / ref
    (d / "scratch").mkdir(parents=True, exist_ok=True)
    before = d / "before.md"
    if not before.exists():
        # The agents rewrite the description. This file keeps the task
        # as it was before the first launch of the run.
        before.write_text(out("aven", "context", ref, "--full", cwd=repo) + "\n")
        (d / "before-description.md").write_text(full.get("description") or "")
    t["title"] = full["task"]["title"]
    t["priority"] = full["task"]["priority"]
    if not t["launches"]:
        # The marker of a later launch can hold the review that this run
        # added, or be missing after a result without an approval.
        t["count"] = count_of(full)
    t["marked"] = MARKER in (full.get("metadata") or {})
    wt = add_worktree(st, run, ref)
    launch.begin(d, launch_input(st, run, ref, wt))
    t.pop("stopped", None)
    for answer in t["answers"]:
        answer["sent"] = True
    t["applied"] = []
    t["launches"] += 1
    t["state"] = "inflight"
    t["startedAt"] = time.time()
    print_agent(st, held_launch(run, ref))


# Actions


def ended(st):
    return (
        not in_state(st, "pending", "inflight", "waiting")
        and not asks_of(st, states=("open", "accepted"))
        and not unheld(st)
    )


def stop_action(st):
    """The action while a cause of STOPS stops the launches of the run, or None."""
    if login := st.get("expiredLogin"):
        return (
            "Do not start an agent, because an expired login stopped an agent with"
            f" the error `{login['text']}`. When the user has not signed in since that"
            " error, ask the user to run `/login`, and end the turn. After the user"
            " signs in, run `ultrareview.py next --signed-in`, and take its action."
            f" {reference('resume.md')} gives the steps."
        )
    limit = st.get("usageLimit")
    if not limit:
        return None
    model = f" on the model {limit['model']}" if limit["model"] else ""
    return (
        "Do not start an agent, because a usage limit stopped an agent with the"
        f" error `{limit['text']}`. Tell the user. After the limit resets, start one"
        f" agent{model} that uses no tool and replies `ok`. When it replies, run"
        " `ultrareview.py next --usage-reset`, and take its action. When the limit"
        f" stops the agent as well, wait and check again. {reference('resume.md')}"
        " gives the steps."
    )


def ask_text(ask):
    """What one ask decides, as text that fits on one line."""
    d = ask["data"]
    if ask["kind"] == "issue":
        # An issue lacks a type when its agent did not give one, or when
        # the run stored it before issues carried a type.
        kind = f" type={d['type']}" if d.get("type") else ""
        return f"{json.dumps(d['title'])}{kind}"
    if ask["kind"] == "proposal":
        return proposal_text(d)
    if ask["kind"] == "close":
        return f"close as {d['kind']}"
    return json.dumps(clip(d["question"], 80))


def action(st):
    """What the caller does next, from the state of the run.

    print_action adds the pause of the run to the text.

    While the user is not answering, the caller asks only when no task is
    inflight and no task can start. So a run reviews every task that it
    can while the user is away. While the user is answering, the caller
    starts each task that can start and then asks again, whether or not a
    task is inflight.

    After a usage limit or an expired login stopped an agent, no agent can
    start. The caller then takes the action of stop_action(). While the
    user is answering, the caller asks first.

    While the run is paused, no task can start. A launch that a usage limit
    or an expired login stopped started before the pause, so its agent
    still starts again after the cause ends.
    """
    cfg = st["config"]
    inflight, stopped = in_state(st, "inflight"), stopped_tasks(st)
    free = cfg["limit"] - len(inflight)
    stop = stop_action(st)
    can_start = (
        free > 0
        and not st.get("paused")
        and (next(startable(st), None) or unheld(st))
    )
    if (stopped or can_start) and not (stop and answering(st)):
        if stop:
            return stop
        return (
            "Run `ultrareview.py next`, and start one agent per AGENT line"
            f" that it prints.{ask_again(st)}"
        )
    running = len(inflight) - len(stopped)
    if running and not answering(st):
        return (
            f"End the turn. {running} {'agents run' if running > 1 else 'agent runs'},"
            " and the notification of each agent wakes you."
        )
    if asks_of(st):
        then = (
            "take the action that it prints"
            if many_asks(st)
            else "pass its questions to AskUserQuestion"
        )
        return f"ask: run {asks_command(st)}, and {then}."
    if accepted := asks_of(st, states=("accepted",)):
        ids = ", ".join(a["id"] for a in accepted)
        return (
            f"File the task of each accepted issue ask ({ids}) with"
            " `ultrareview.py file <id>...`. `ultrareview.py status`"
            " prints the title, the type, and the description file of each, and"
            f" {reference('issues.md')} gives the steps."
        )
    if st.get("paused") and not ended(st):
        return (
            "Tell the user that no agent runs and that the rest of the queue waits"
            " for the end of the pause. Then end the turn."
        )
    return "The run has ended. Write the report."


def batch_action(st):
    """The next step after a command that can run in the middle of a batch.

    While an ask of the batch that asks printed last is open, the action
    of the run can send the caller to asks. That command prints the ask
    again, so the caller records the rest of the dialog first. The batch
    holds every open ask, and one dialog can leave some of them open,
    such as when they need more than one dialog or the user left a
    question unanswered. So after the dialog, the status command gives
    the action of the run.
    """
    if any(x["id"] in st.get("batch", ()) for x in asks_of(st)):
        return (
            "Record the answer to each other question of the dialog. After the"
            " last one, run `ultrareview.py status`, and take its action."
        )
    return action(st)


def elsewhere(st):
    """Whether another session than the one of this command holds the run."""
    mine = session()
    return bool(mine) and st["session"] not in ("", mine)


def status_action(st):
    """What the caller does next, when another session can hold the run.

    The agents of another session ended with it, so the caller continues
    each inflight task before it takes the action of the run. That action
    waits for a notification that never comes. No agent can start during a
    usage limit or with an expired login, so the caller first takes the
    steps for a recorded one.
    """
    if not (elsewhere(st) and in_state(st, "inflight")):
        return action(st)
    if stop := stop_action(st):
        return stop
    return (
        "Another session started the inflight tasks. When that session"
        " has ended, run `ultrareview.py step <ref>` for each of them, and start"
        f" the agent that it prints, as {reference('resume.md')} says."
        f" Then: {action(st)}"
    )


def reread(st):
    """The instruction to read SKILL.md again, or an empty text.

    The text is empty until a command of the session finds another version
    of the skill than the one that the session loaded. It is also empty
    outside a session.

    Claude Code does not read a skill again while a session runs, and a
    compaction puts the text that the session loaded back into the
    context. So every line of the session repeats the instruction, and it
    names the installed version. The caller can then tell whether its
    context still holds that version.
    """
    version = text_version()
    if st.get("loaded", {}).get(session(), version) == version:
        return ""
    return (
        "The installed aven-ultrareview skill changed after this session loaded"
        f" it. Unless your context still holds the whole text of version {version}"
        f" of {skill_dir() / 'SKILL.md'}, read that file now. A summary that says"
        " you read it does not count. Follow that file in place of the text that"
        " the session loaded, which a compaction puts back into your context. Also"
        " read each file of the references directory again before you follow it."
        " Then: "
    )


def low_disk(cfg):
    """The instruction to free space on a low disk, or an empty text.

    The function measures the file system of the home directory, which
    holds the build caches. A GB is 2**30 bytes.
    """
    # A run can continue from a state file that has no diskFloorGb key.
    floor = cfg.get("diskFloorGb", DISK_FLOOR_GB)
    free = shutil.disk_usage(Path.home()).free // 2**30
    if free >= floor:
        return ""
    return (
        f"The disk has {free} GB free, less than the floor of {floor} GB. Free"
        " space first, as the Disk rule of SKILL.md says. Then: "
    )


def print_action(st, text=None):
    """Print the ACTION line, with text or the action of the run.

    Every ACTION line comes from this function. After a compaction, the
    line can be all that the caller knows of the run. So each line of a
    paused run names the pause and the command that ends it. After the
    skill changes, each line also starts with the text of reread(),
    because the action can name a command that the caller does not know.
    Each line of a run that has not ended also names a low disk, because
    the builds of the agents fail on a full disk.
    """
    text = text or action(st)
    paused, low = st.get("paused"), low_disk(st["config"])
    if (paused or low) and ended(st):
        paused, low = False, ""
    if paused:
        text = (
            "The run is paused, so `ultrareview.py next` does not start a task. When the"
            " user asks to continue the run, run `ultrareview.py resume`. Until"
            f" then: {text}"
        )
    print(f"ACTION {reread(st)}{low}{text}")


# Commands


def projects(repo):
    """The key and the ref prefix of each aven project.

    `aven project list` prints one line per project, with the key first
    and the prefix after it.
    """
    found = {}
    for line in out("aven", "project", "list", cwd=repo).splitlines():
        key = line.split(" ", 1)[0]
        prefix = re.search(r"\bprefix=(\S+)", line)
        if key:
            found[key] = prefix.group(1) if prefix else ""
    return found


def check_project(repo, key):
    known = projects(repo)
    if key in known:
        return
    for name, prefix in known.items():
        if prefix.lower() == key.lower():
            die(
                f"--project takes the key of a project, and {key} is the prefix of"
                f" the refs of {name}. Pass --project {name}"
            )
    die(f"aven does not know the project {key}. `aven project list` prints each key")


def label_names(repo):
    return {
        line.split(" ", 1)[0]
        for line in out("aven", "label", "list", cwd=repo).splitlines()
        if line.strip()
    }


def check_label(repo, label):
    if label not in label_names(repo):
        die(f"aven does not know the label {label}. `aven label list` prints each label")


def epic_refs(repo, refs):
    """The ref of each epic of the --epic flags, as aven prints it.

    aven also takes a ref in lowercase or without its prefix. The queue
    compares each ref with the epic that aven prints for a task.
    """
    found = []
    for ref in refs:
        full = shown(repo, ref)
        if full is None:
            die(f"aven does not know the task {ref}")
        if not full["task"]["is_epic"]:
            die(
                f"{full['task']['ref']} is not an epic. `aven list --epics` prints the"
                " epics of the project"
            )
        found.append(full["task"]["ref"])
    return list(dict.fromkeys(found))


def free_dir(want):
    """The directory of a new run.

    A directory that holds an earlier run keeps the task directories of
    that run. So the new run takes the next free directory beside it.
    """
    path, n = want, 1
    while (path / "state.json").exists() or (path / "tasks").exists():
        n += 1
        path = want.with_name(f"{want.name}-{n}")
    return path


def cmd_init(a):
    repo = main_checkout()
    # The version of the skill text that each session loaded. A session can
    # run commands on the earlier run first, such as status, so the new run
    # keeps the versions that the earlier run recorded.
    loaded = {}
    if (old := named_run(repo)[0]) is not None:
        st = read(old)
        loaded = st.get("loaded", {})
        busy = in_state(st, "pending", "inflight", "waiting")
        waiting = asks_of(st, states=("open", "accepted"))
        if busy or waiting:
            die(
                f"the run at {old} holds {len(busy)} unfinished task"
                f"{'' if len(busy) == 1 else 's'} and {len(waiting)} unsettled ask"
                f"{'' if len(waiting) == 1 else 's'}. Continue that run. To end it"
                " first, run defer for its asks and `set <ref> noted --note"
                " '<reason>'` for each unfinished task"
            )
    record_loaded(loaded)
    check_project(repo, a.project)
    if a.label:
        check_label(repo, a.label)
    epics = epic_refs(repo, a.epic)
    base = a.base or out("git", "symbolic-ref", "--short", "-q", "HEAD", cwd=repo)
    if not base:
        die("the main checkout has no branch checked out. Pass --base <branch>")
    sh("git", "rev-parse", "--verify", "-q", f"{base}^{{commit}}", cwd=repo)
    run = free_dir(Path(a.run).resolve())
    (run / "tasks").mkdir(parents=True, exist_ok=True)
    st = {
        "config": {
            "repo": repo,
            "project": a.project,
            "base": base,
            "limit": a.limit,
            "pass": a.passes,
            "rounds": a.rounds,
            "manual": a.manual,
            "filters": {
                "status": a.status,
                "priority": a.priority,
                "label": a.label,
                "epic": epics,
            },
            "models": role_models({}, a.model),
            "diskFloorGb": a.disk_floor_gb,
        },
        "session": session(),
        "loaded": loaded,
        "tasks": {},
        "asks": [],
        "nextAsk": 1,
    }
    save(run, st)
    for name in ("rules.md", "notes.md"):
        (run / name).touch()
    try:
        record_run(repo, run)
    except OSError as e:
        die(f"init cannot record the run in {record_file(repo)}: {e}")
    print_status(run, st)


def cmd_config(a):
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        cfg = st["config"]
        if a.limit is not None:
            cfg["limit"] = a.limit
        if a.rounds is not None:
            cfg["rounds"] = a.rounds
        if a.disk_floor_gb is not None:
            cfg["diskFloorGb"] = a.disk_floor_gb
        cfg["models"] = role_models(cfg["models"], a.model)
        print_status(run, st)


def span(seconds):
    minutes = int(seconds // 60)
    return f"{minutes // 60}h{minutes % 60:02d}m" if minutes >= 60 else f"{minutes}m"


def filters_text(cfg):
    flags = []
    for name, value in cfg["filters"].items():
        values = value if isinstance(value, list) else [value]
        flags += [f"--{name} {v}" for v in values if v]
    return " ".join(flags) or "none"


def print_status(run, st):
    cfg = st["config"]
    print(f"run={run}")
    print(
        f"project: {cfg['project']}  base: {cfg['base']}  pass: {cfg['pass']}"
        f"  limit: {cfg['limit']}  rounds: {cfg['rounds']}"
        f"  queue: {'manual' if cfg['manual'] else 'every open task'}"
    )
    print(f"filters: {filters_text(cfg)}")
    held_models = cfg["models"]
    print(
        "models: "
        + (" ".join(f"{r}={m}" for r, m in sorted(held_models.items())) or "none")
    )
    other = " (another session)" if elsewhere(st) else ""
    print(f"session: {st['session'] or 'not recorded'}{other}")
    if st.get("paused"):
        print("paused: next does not start a task until resume")
    if login := st.get("expiredLogin"):
        print(f"expired login: {login['text']}")
    if limit := st.get("usageLimit"):
        print(f"usage limit: {limit['text']} model={limit['model'] or 'unknown'}")
    print("tasks: " + " ".join(f"{s}={len(in_state(st, s))}" for s in STATES))
    now = time.time()
    for state in STATES:
        for ref in order(st, in_state(st, state)):
            t = st["tasks"][ref]
            ran = f" {span(now - t['startedAt'])}" if state == "inflight" else ""
            if ref in stopped_tasks(st):
                ran += " (waits for next)"
            after = blocker(st, ref) if state == "pending" else None
            wait = f" (waits for {after})" if after else ""
            print(f"{state} {ref}{ran} {json.dumps(t['title'])}{wait}")
    for ask in asks_of(st, states=("open", "accepted")):
        file = f" description={ask['data']['file']}" if ask["kind"] == "issue" else ""
        print(
            f"ask {ask['id']} {ask['state']} {ask['kind']} {ask['ref']}:"
            f" {ask_text(ask)}{file}"
        )
    # The user can overturn each answer of the orchestrator, so status
    # lists them after the context of the orchestrator drops them.
    for ask in st["asks"]:
        if ask.get("by") == "orchestrator":
            question = json.dumps(clip(ask["data"]["question"], 80))
            print(
                f"ask {ask['id']} answered by the orchestrator {ask['ref']}: {question}"
                f" answer={json.dumps(clip(ask['outcome'], 80))}"
            )
    if ended(st):
        print("ended: every task is settled, every ask is settled, and the queue is empty")
    else:
        print_action(st, status_action(st))


def cmd_status(a):
    """Print the run.

    A session starts with this command, so the command records the version
    of the skill text that the session loaded. It does not claim the run.
    """
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run, claim=False) as st:
        print_status(run, st)


def split_answer(st, repo, ask, new_ref):
    """The answer that tells a task to drop the content of a filed split issue.

    The task still holds the content of the new task, and the reviser of
    its next launch removes that content. A settled task that moved to
    another project does not get a launch in this run. So the function
    writes the answer into such a task as a note, and it marks the answer
    as noted.
    """
    ref = ask["ref"]
    answer = {
        "question": f'The review found a second change in this task: "{ask["data"]["title"]}".',
        "answer": f"The user moved that change to the new task {new_ref}. Remove its"
        " content from this task, and link the two tasks.",
        "full": True,
    }
    if st["tasks"][ref]["state"] in SETTLED and moved_to(st, shown(repo, ref)):
        note_once(repo, ask, ref, f"{answer['question']}\n\n{answer['answer']}")
        answer["noted"] = True
    return answer


def split_answers(st, repo, issues, new_ref):
    """The split_answer of each second change among issue asks, by ask id.

    The function can write notes. So a caller runs it before its first
    change of the state, because a write that fails must leave each ask
    accepted for a second call. Each ask records its note, so the second
    call writes only the notes that the first call did not write.
    """
    return {
        ask["id"]: split_answer(st, repo, ask, new_ref)
        for ask in issues
        if ask["data"].get("split")
    }


def unfinished(half):
    """What an error says about a task that a stopped file command left."""
    flag = " --merge" if len(half["ids"]) > 1 else ""
    return (
        f"an earlier call created {half['ref']} for {', '.join(half['ids'])}"
        " and did not finish it. Finish it first with file"
        f" {' '.join(half['ids'])}{flag}, or delete it with"
        f" `aven delete {half['ref']}`"
    )


def check_unfinished(repo, asks, ref=None):
    """End the command when it settles an ask whose new task is unfinished.

    The ask holds the only record of a task that a stopped file command
    left without its epic or its links. The function accepts an ask whose
    task is deleted. It also accepts an ask whose task has the given ref
    when the call names every ask of that task. An ask that the call
    leaves out would keep a record that no file command can finish.
    """
    named = {x["id"] for x in asks}
    for ask in asks:
        half = ask.get("filed")
        full = shown(repo, half["ref"]) if half else None
        if full is None or full["task"]["deleted"]:
            continue
        if full["task"]["ref"] != ref or not set(half["ids"]) <= named:
            die(unfinished(half))


def release_deleted(st, repo, asks):
    """Drop the record of each unfinished task that aven shows as deleted.

    The caller deletes the task of a stopped file command to undo it, such
    as after a wrong --merge. The function drops the record from every ask
    of that task, so each of them can get another task. It keeps the
    record when aven does not show the task, because a failed read must
    not lead to a second task for one issue.
    """
    for ask in asks:
        half = ask.get("filed")
        full = shown(repo, half["ref"]) if half else None
        if full and full["task"]["deleted"]:
            for other in st["asks"]:
                if other.get("filed", {}).get("ref") == half["ref"]:
                    del other["filed"]


def settle_issues(st, issues, new_ref, splits, routed):
    """Record the task that covers accepted issue asks.

    The splits argument holds the result of split_answers for the asks.
    The routed argument says whether the user sent the issues to an
    existing task. That task does not carry their descriptions, so its
    next reviser gets each of them as an answer.
    """
    for ask in issues:
        settle(ask, f"created {new_ref}")
        ask["created"] = new_ref
        ask.pop("filed", None)
        origin = st["tasks"][ask["ref"]]
        if answer := splits.get(ask["id"]):
            origin["answers"].append(answer)
            if answer.get("noted"):
                print(f"SPLIT {ask['ref']} got the split of {new_ref} as a note")
            elif origin["state"] in SETTLED:
                origin["state"] = "pending"
        if routed:
            st["tasks"][new_ref]["answers"].append(
                {
                    "question": f'The review of {ask["ref"]} found the issue'
                    f' "{ask["data"]["title"]}":\n\n{ask["data"]["description"]}',
                    "answer": "The user sent this issue to this task. Make sure"
                    " the task covers it, and drop each point that the task"
                    " already settles.",
                    "full": True,
                }
            )


def cmd_add(a):
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        cfg = st["config"]
        if a.issue and len(a.refs) != 1:
            die("--issue takes the one task that covers the accepted issue asks")
        issues = [find_ask(st, i, states=("accepted",)) for i in a.issue or ()]
        for ask in issues:
            if ask["kind"] != "issue":
                die(f"the ask {ask['id']} is not an issue ask")
        found = {}
        for ref in a.refs:
            full = shown(repo, ref)
            if full is None:
                die(f"aven does not know the task {ref}")
            task = full["task"]
            if task["project"] != cfg["project"]:
                die(
                    f"{task['ref']} belongs to the project {task['project']}, and"
                    f" this run reviews the project {cfg['project']}"
                )
            if task["is_epic"]:
                die(
                    f"{task['ref']} is an epic. The review of each child covers it."
                    f" `aven epic list {task['ref']}` prints the children"
                )
            if not is_open(full):
                die(f"{task['ref']} is {task['status']}, so the run does not review it")
            found[task["ref"]] = task
        if issues:
            (new_ref,) = found
            check_unfinished(repo, issues, new_ref)
            splits = split_answers(st, repo, issues, new_ref)
        for ref, task in found.items():
            t = st["tasks"].get(ref)
            if t is None:
                st["tasks"][ref] = new_task(task["title"], task["priority"])
                print(f"added {ref}")
            elif t["state"] in SETTLED:
                t["state"] = "pending"
                t["errors"] = 0
                t["full"] = True
                print(f"added {ref} again, for another review")
            else:
                print(f"kept {ref}, which is {t['state']}")
        if issues:
            settle_issues(st, issues, new_ref, splits, routed=True)
        print_action(st, batch_action(st))


def nested(text, levels):
    """Markdown text with each heading moved down by the given levels.

    A line that starts with # inside a fenced code block is not a heading.
    """
    lines, fence = [], ""
    for line in text.splitlines():
        mark = re.match(r" {0,3}(`{3,}|~{3,})(.*)", line)
        if fence:
            if mark and mark[1].startswith(fence) and not mark[2].strip():
                fence = ""
        elif mark:
            fence = mark[1]
        elif head := re.match(r"(#{1,6})(?=\s|$)", line):
            line = "#" * min(6, len(head[1]) + levels) + line[head.end() :]
        lines.append(line)
    return "\n".join(lines)


def issue_text(asks):
    """The description of the task that covers the given issue asks.

    The first ask gives the description. The reports of the other asks
    follow it under a heading of their own, because each of them can hold
    a fact that the first one lacks.
    """
    texts = []
    for ask in asks:
        try:
            texts.append(Path(ask["data"]["file"]).read_text().strip())
        except OSError as e:
            die(f"the description of the ask {ask['id']} is not readable: {e}")
    parts = [texts[0]]
    if len(asks) > 1:
        parts.append(
            "## Additional reports\n\nOther reports name the same issue. They can"
            " hold facts that the earlier sections do not hold."
        )
    for ask, text in zip(asks[1:], texts[1:]):
        parts.append(
            f"### Report from the review of {ask['ref']}\n\n"
            f"Title: {ask['data']['title']}\n\n{nested(text, 2)}"
        )
    return "\n\n".join(parts) + "\n"


def misc_epic(repo, project):
    """The ref of the open epic that holds the standalone tasks of a project."""
    rows = [
        t
        for t in json.loads(
            out("aven", "list", "--epics", "--json", "--project", project, cwd=repo)
        )
        if t["title"] == MISC and not t["deleted"]
    ]
    for t in rows:
        if t["status"] in AVEN_OPEN:
            return t["ref"]
    if rows:
        fix = f"Reopen it with `aven edit {rows[0]['ref']} --status inbox`"
    else:
        fix = f"File it with `aven add --project {project} {MISC} --epic`"
    die(f"the project {project} has no open {MISC} epic. {fix}, or pass --epic <ref>")


def split_epic(repo, project, ask):
    """The open epic of the task that held a second change, or None.

    The task itself can be an epic by now, such as when a reviser made it
    the epic of its changes. An issue outside the task gives None, because
    the epic of the task says nothing about it. An epic of another project
    also gives None, because aven refuses to link a task to it. The task or
    its epic can move to another project after the review.
    """
    if not ask["data"].get("split"):
        return None
    origin = shown(repo, ask["ref"])
    if origin is None:
        return None
    epic = origin
    if not origin["task"]["is_epic"]:
        parent = origin["task"].get("epic_parent")
        epic = shown(repo, parent["ref"]) if parent else None
    if epic is None or not is_open(epic) or epic["task"]["project"] != project:
        return None
    return epic["task"]["ref"]


def open_epic(repo, project, ref):
    """The ref of an open epic of the project, as aven prints it.

    The function ends the command for every other ref. aven checks the
    epic only when it links a task, and the new task exists by then.
    """
    full = shown(repo, ref)
    if full is None or not full["task"]["is_epic"] or not is_open(full):
        die(f"{ref} is not an open epic. Pass the ref of an open epic with --epic")
    epic = full["task"]
    if epic["project"] != project:
        die(
            f"the epic {epic['ref']} belongs to the project {epic['project']}, and"
            f" this run files tasks in the project {project}. Pass an epic of that"
            " project with --epic"
        )
    return epic["ref"]


def issue_groups(st, repo, ids, merge):
    """The accepted issue asks of each task that the file command files.

    With merge, one task covers every ask. The function leaves out an ask
    whose task an earlier call finished, so a caller can run a command
    again after an error. It ends the command when an ask is not ready,
    or when the groups differ from those of a call that stopped in the
    middle of a task.
    """
    picked = []
    for ask_id in ids:
        ask = find_ask(st, ask_id, states=("open", "accepted", "settled"))
        if ask["kind"] != "issue":
            die(f"the ask {ask['id']} is not an issue ask")
        if ask["state"] == "open":
            die(
                f"the user has not accepted the ask {ask['id']}. Record the answer"
                f" of the user with answer {ask['id']} '{CREATE}' first"
            )
        if ask["state"] == "settled" and not ask.get("created"):
            die(f"the ask {ask['id']} is settled without a task: {ask['outcome']}")
        if ask in picked:
            die(f"the command names the ask {ask['id']} twice")
        picked.append(ask)
    groups = []
    for group in [picked] if merge else [[x] for x in picked]:
        finished = [x for x in group if x["state"] == "settled"]
        rest = [x for x in group if x["state"] == "accepted"]
        if finished and rest:
            ref = finished[0]["created"]
            die(
                f"the ask {finished[0]['id']} already has the task {ref}. To send the"
                f" other asks to that task, run add {ref} --issue"
                f" {' '.join(x['id'] for x in rest)}"
            )
        for ask in finished:
            print(f"kept {ask['id']}, which has the task {ask['created']}")
        release_deleted(st, repo, rest)
        named = {x["id"] for x in rest}
        for ask in rest:
            if (half := ask.get("filed")) and set(half["ids"]) != named:
                die(unfinished(half))
        if rest:
            groups.append(rest)
    return groups


def file_issue(st, run, repo, asks, kind, epic, text):
    """Create the task of accepted issue asks, link it, and add it to the run.

    The function saves the ref, the type, and the epic of the new task
    before the next aven write. When a later write fails, the next call
    continues with that task, and cmd_file reads the type and the epic
    from the ask.
    aven accepts a link that exists already, so the call can repeat one.
    """
    ids = [x["id"] for x in asks]
    title = asks[0]["data"]["title"]
    if "filed" not in asks[0]:
        cmd = ["aven", "add", "--project", st["config"]["project"], "--label", kind]
        cmd += ["--description-stdin", "--", title]
        p = subprocess.run(
            cmd, cwd=repo, input=text, capture_output=True, text=True, check=False
        )
        if p.returncode:
            die(f"{shlex.join(cmd)} failed in {repo}:\n{p.stdout}{p.stderr}")
        made = re.match(r"created (\S+)", p.stdout)
        if not made:
            die(f"aven add printed no ref of the task for {', '.join(ids)}:\n{p.stdout}")
        for ask in asks:
            ask["filed"] = {"ref": made[1], "ids": ids, "type": kind, "epic": epic}
        save(run, st)
    new_ref = asks[0]["filed"]["ref"]
    full = shown(repo, new_ref)
    if full is None:
        die(
            f"aven does not show the new task {new_ref} of {', '.join(ids)}. Run the"
            f" command again, or drop the issue with defer {' '.join(ids)}"
        )
    title = full["task"]["title"]
    if parent := full["task"].get("epic_parent"):
        # An earlier call or a reviser of the task put it in this epic.
        epic = parent["ref"]
    else:
        sh("aven", "epic", "add", new_ref, epic, cwd=repo)
    reporters = list(dict.fromkeys(x["ref"] for x in asks))
    for ref in reporters:
        origin = shown(repo, ref)
        if origin is None or origin["task"]["deleted"]:
            warn(f"{ref} does not exist any more, so {new_ref} has no link to it")
        elif origin["task"]["ref"] != epic:
            sh("aven", "related", "add", new_ref, ref, cwd=repo)
    splits = split_answers(st, repo, asks, new_ref)
    with open(run / "notes.md", "a") as f:
        f.write(
            f"- Filed {new_ref} ({kind}, epic {epic}) for {', '.join(ids)} from the"
            f" review of {', '.join(reporters)}: {title}\n"
        )
    # The queue can have added the task after an earlier call stopped.
    if new_ref not in st["tasks"]:
        st["tasks"][new_ref] = new_task(title, full["task"]["priority"])
    settle_issues(st, asks, new_ref, splits, routed=False)
    save(run, st)
    print(f"FILED {new_ref} for {' '.join(ids)} type={kind} epic={epic} {json.dumps(title)}")


def cmd_file(a):
    """File accepted issue asks as tasks, one per ask or one for all of them.

    The command checks every ask, type, epic, and description before its
    first write, so a refused command files nothing. It does not look for
    duplicates. Two reports of one issue can use different words, so the
    caller compares the issues with the open tasks.
    """
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        project = st["config"]["project"]
        chosen_epic = open_epic(repo, project, a.epic) if a.epic else None
        misc = None
        plans, untyped = [], []
        for asks in issue_groups(st, repo, a.ids, a.merge):
            if half := asks[0].get("filed"):
                # The task exists with its label and its description. The
                # flags of this call can differ from those of the call
                # that stopped, so the record gives the type and the epic.
                epic = chosen_epic or open_epic(repo, project, half["epic"])
                plans.append((asks, half["type"], epic, ""))
                continue
            kind = next((x["data"]["type"] for x in asks if x["data"].get("type")), a.type)
            if not kind:
                untyped += [x["id"] for x in asks]
            splits = (split_epic(repo, project, x) for x in asks)
            epic = chosen_epic or next(filter(None, splits), None)
            if not epic:
                epic = misc = misc or misc_epic(repo, project)
            plans.append((asks, kind, epic, issue_text(asks)))
        if untyped:
            die(
                f"the agents did not give a type for {', '.join(untyped)}. Pass --type with"
                " the Conventional Commits type of the change. File issues of"
                " different types with one command per type"
            )
        # An --epic of this call replaces the recorded epic. Record it
        # before the first write, because this call can stop as well, and
        # the command that finishes the task does not name the epic.
        for asks, _, epic, _ in plans:
            for ask in asks:
                if "filed" in ask:
                    ask["filed"]["epic"] = epic
        save(run, st)
        for kind in sorted({p[1] for p in plans} - label_names(repo)):
            sh("aven", "label", "create", kind, cwd=repo)
        for asks, kind, epic, text in plans:
            file_issue(st, run, repo, asks, kind, epic, text)
        print_action(st, batch_action(st))


def cmd_pause(a):
    """Record that the run is paused.

    Another session can have started the inflight tasks, and status tells
    the caller to continue them as long as that session holds the run. So
    pause and resume leave the session in the state unchanged, and they
    print the action of status.
    """
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run, claim=False) as st:
        st["paused"] = True
        print("paused the run")
        print_action(st, status_action(st))


def cmd_resume(a):
    """End the pause of the run, if it has one."""
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run, claim=False) as st:
        print("resumed the run" if st.pop("paused", False) else "the run is not paused")
        print_action(st, status_action(st))


def cmd_next(a):
    """Start one task per free slot, and each agent that a stop held back.

    In a new session, status_action() names the inflight tasks only while
    the state names the earlier session. So while a cause of STOPS keeps
    the caller from continuing them, the command does not claim the run.
    Otherwise the action of the command names them.
    """
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run, claim=False) as st:
        cfg = st["config"]
        if a.usage_reset:
            st.pop("usageLimit", None)
        if a.signed_in:
            st.pop("expiredLogin", None)
        sync_tasks(st)
        stop = stop_action(st)
        left = ""
        if elsewhere(st) and in_state(st, "inflight"):
            held_back = stopped_tasks(st)
            refs = [r for r in order(st, in_state(st, "inflight")) if r not in held_back]
            if refs:
                left = (
                    f" Another session started {', '.join(refs)}. When that session has"
                    " ended, run `ultrareview.py step <ref>` for each of them, and start"
                    " the agent that it prints."
                )
        if not (stop and elsewhere(st) and in_state(st, "inflight")):
            st["session"] = session() or st["session"]
        for row in unheld(st):
            st["tasks"][row["ref"]] = new_task(row["title"], row["priority"])
        launched = 0
        for ref in [] if stop else order(st, stopped_tasks(st)):
            print_agent(st, held_launch(run, ref))
            del st["tasks"][ref]["stopped"]
            launched += 1
        free = cfg["limit"] - len(in_state(st, "inflight"))
        if free > 0 and not stop and not st.get("paused"):
            for ref in startable(st):
                start(st, run, ref)
                launched += 1
                free -= 1
                if not free:
                    break
        if launched:
            then = ask_again(st) or " Then end the turn."
            print_action(
                st,
                "Start one agent per AGENT line, and pass each field of its object to"
                f" the Agent tool as it stands.{left}{then}",
            )
        elif left and not stop:
            print_action(st, f"{left.strip()} Then: {action(st)}")
        else:
            print_action(st, status_action(st))


# What the caller does with the one AGENT line of a command.
START = (
    "Start the agent of the AGENT line, and pass each field of its object to the Agent"
    " tool as it stands."
)


def cmd_relaunch(a):
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        ref = held(st, a.ref)
        if st["tasks"][ref]["state"] not in ("pending", "inflight"):
            die(
                f"{ref} is {st['tasks'][ref]['state']}. relaunch takes a pending or"
                f" an inflight task. Run add {ref} to review a settled task again"
            )
        if st.get("paused") and st["tasks"][ref]["state"] == "pending":
            die(
                f"the run is paused, and {ref} is pending. While the run is paused,"
                " relaunch takes only an inflight task. When the user asks to"
                " continue the run, run resume"
            )
        if stop := stop_action(st):
            die(f"{ref} cannot start yet, so the command changed nothing. {stop}")
        start(st, run, ref)
        print_action(st, START + ask_again(st))


def typed(issue):
    """Give an issue of a result a type out of TYPES, or no type.

    The ISSUE schema of review_task.py requires the type. An agent can
    still put the type in a Conventional Commits prefix of the title, such
    as `fix(scan): ...`, or a scope in the type, such as `docs(claude)`.
    The title loses its prefix, and an issue without a valid type takes
    the type of that prefix or drops its scope. An issue that still has no
    type of TYPES loses its type field, and the orchestrator picks the
    type when it files the task.
    """
    kind = re.fullmatch(r"\s*([a-z]+)(\([^)]*\))?!?\s*", str(issue.get("type") or ""))
    found = kind[1] if kind and kind[1] in TYPES else None
    prefix = re.fullmatch(r"([a-z]+)(\([^)]*\))?!?:\s*(\S.*)", issue["title"].strip(), re.S)
    if prefix and prefix[1] in TYPES:
        rest = prefix[3]
        issue["title"] = rest[0].upper() + rest[1:]
        found = found or prefix[1]
    if found:
        issue["type"] = found
    else:
        issue.pop("type", None)


def proposal_of(res, full):
    """The fields of a proposal that differ from the task, or None."""
    p = res.get("proposal") or {}
    task = full["task"]
    data = {}
    if p.get("status") in AVEN_OPEN and p["status"] != task["status"]:
        data["status"] = p["status"]
    if p.get("priority") in PRIORITY and p["priority"] != task["priority"]:
        data["priority"] = p["priority"]
    if p.get("project") and p["project"] != task["project"]:
        data["project"] = p["project"]
    if not data:
        return None
    data["reason"] = p.get("reason", "")
    return data


def findings_text(res):
    lines = []
    for n, f in enumerate(res.get("findings") or [], 1):
        lines.append(
            f"{n}. [{f.get('severity', 'major')}] {f.get('location', '')}:"
            f" {f.get('problem', '')}\n   Evidence: {f.get('evidence', '')}"
            f"\n   Fix: {f.get('fix', '')}"
        )
    return "\n".join(lines)


def raise_asks(st, d, ref, res, questions, full):
    """Store each decision of a result that belongs to the user as an ask.

    The asks of this result replace the asks of an earlier launch of the
    task. A result with the unreviewed field comes from a launch that
    ended after its first reviser, before a reviewer ran. Such a launch
    does not check the status, the priority, or the project. So the
    proposal of the earlier review stands when the result does not hold
    one, whatever its status. The proposal also stands when a launch
    without a proposal ends in an error, because the review did not
    finish.

    The unfinished field marks the proposal of a launch that ended in an
    error. The relaunch does not get that proposal, and history.md holds
    its finding as answered, so the relaunch has no reason to propose it
    again. Only a later proposal replaces such an ask.

    The full argument holds the task as aven shows it, or None when aven
    does not know the task of an error.

    An agent can write the (Recommended) mark into a label. The ask holds
    the label without the mark, so that an answer matches the label and
    the orchestrator does not add a second mark.
    """
    t = st["tasks"][ref]
    data = proposal_of(res, full) if full is not None else None
    partial = res.get("unreviewed") or res["status"] == "error"
    for ask in asks_of(st, ref, kinds=(*OWN, "proposal")):
        if ask["kind"] == "proposal" and data is None and (partial or ask.get("unfinished")):
            continue
        settle(ask, "a later launch replaced the ask")
    for q in questions:
        new_ask(
            st,
            "question",
            ref,
            {
                "question": q["question"],
                "header": q.get("header", ""),
                "options": [
                    {
                        "label": plain(o["label"]),
                        "description": o.get("description", ""),
                        **({"closes": o["closes"]} if o.get("closes") else {}),
                    }
                    for o in q["options"]
                ],
            },
        )
        t["asked"].append(q["question"])
    if res["status"] == "close":
        new_ask(st, "close", ref, dict(res["close"]))
    if data is not None:
        ask = new_ask(st, "proposal", ref, data)
        if res["status"] == "error":
            ask["unfinished"] = True
    known = {a["data"]["title"].lower() for a in st["asks"] if a["kind"] == "issue"}
    (d / "issues").mkdir(exist_ok=True)
    for issue in res.get("issues") or []:
        if issue["title"].lower() in known:
            continue
        known.add(issue["title"].lower())
        n = len(list((d / "issues").glob("*.md"))) + 1
        file = d / "issues" / f"{n}.md"
        file.write_text(issue["description"].rstrip() + "\n")
        data = {
            "title": issue["title"],
            "description": issue["description"],
            "split": bool(issue.get("split")),
            "file": str(file),
        }
        # typed() leaves an issue without a type when its agent
        # gave none, and the orchestrator then picks the type.
        if issue.get("type"):
            data["type"] = issue["type"]
        new_ask(st, "issue", ref, data)
        t["reported"].append(issue["title"])


def hand_fixes(st, repo, ref, res, step):
    """Hand each fix of a result to its task, one time per launch."""
    for fix in res.get("fixes") or []:
        step(
            f"fix {fix['ref']} {fix['problem']}",
            lambda fix=fix: hand_fix(st, repo, ref, fix),
        )


def cmd_step(a):
    """Record how the last agent of a launch ended, and print what follows.

    Without an output file, no notification of the agent exists, such as
    after an interrupted session. The command then records the result only
    when the agent wrote one, and otherwise it prints the same agent again.
    """
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        ref = held(st, a.ref)
        t = st["tasks"][ref]
        if t["state"] != "inflight":
            die(
                f"{ref} is {t['state']}, and step takes only an inflight task."
                " An earlier command already applied the result of its last"
                " launch or ended its review, so do not act on the notification"
            )
        current = held_launch(run, ref)
        took = None
        try:
            if a.output_file:
                took = current.take(Path(a.output_file), a.error)
            else:
                current.finished()
        except launch.LaunchError as e:
            die(str(e))
        if not current.call:
            apply_result(st, run, repo, ref, current.value)
            return
        if isinstance(took, str):
            print(f"{ref}: {took}, so the command changed nothing")
            print_action(st)
            return
        if isinstance(took, dict):
            st[took["cause"]] = {"text": took["text"], "model": took["model"]}
        if stop_action(st):
            t["stopped"] = True
            print(f"{ref} remains inflight, and it waits for the agent {current.call.label}")
            print_action(st)
            return
        t.pop("stopped", None)
        print_agent(st, current)
        print_action(st, START + (ask_again(st) or " Then end the turn."))


def apply_result(st, run, repo, ref, res):
    """Write the result of a launch into the run and into aven, and print it.

    A failed aven command ends the command before it saves the run, and the
    next step command applies the result again.
    """
    t = st["tasks"][ref]
    d = run / "tasks" / ref
    for issue in res.get("issues") or []:
        typed(issue)
    status = res["status"]
    summary = (res.get("summary") or "").strip()
    notes = (res.get("notes") or "").strip()

    def step(name, write):
        """Run one aven write of the result, one time per launch."""
        if name not in t["applied"]:
            write()
            t["applied"].append(name)

    def unmark():
        if t["marked"]:
            sh("aven", "edit", ref, "--remove-metadata", MARKER, cwd=repo)

    full = shown(repo, ref)
    if full is None and status != "error":
        die(f"aven does not know the task {ref}")
    original = d / "before-description.md"
    if (
        full is not None
        and not t["snapshot"]
        and original.is_file()
        and original.read_text().strip()
        and original.read_text().strip() != (full.get("description") or "").strip()
    ):
        step(
            "snapshot",
            lambda: aven_note(
                repo,
                ref,
                "The review rewrote the description of this task. The"
                f" description before the review:\n\n{original.read_text()}",
            ),
        )
        t["snapshot"] = True
    unsent = [x for x in t["answers"] if not x.get("sent")]

    if status == "error":
        # The questions of the agents that finished. The relaunch
        # waits for their answers, because the agents of a relaunch do
        # not raise an earlier question again.
        questions = res.get("questions") or []
        again = bool(questions or t["errors"] + 1 < 2)
        # The round of the agent that failed. The relaunch repeats that
        # round, because history.md holds the rounds before it.
        reached = max(int(res.get("rounds") or 0), t["round"])
        # Whether an agent of the launch changed the task and no
        # reviewer read the change.
        unread = bool(res.get("applied")) or reached > t["round"]
        if unread and full is not None:
            step("unmark", unmark)
        if res.get("applied"):
            # The task holds the answers that the launch got, so the
            # next launch does not apply them again.
            t["answers"] = unsent
        if not again:
            step(
                "note",
                lambda: aven_note(
                    repo,
                    ref,
                    "The review stopped, because two launches in a row ended"
                    f" without a result. {notes}".strip(),
                ),
            )
            note_answers(st, repo, ref)
        raise_asks(st, d, ref, res, questions, full)
        hand_fixes(st, repo, ref, res, step)
        t["errors"] += 1
        for answer in t["answers"]:
            answer.pop("sent", None)
        t["round"] = reached
        if unread:
            t["full"] = True
        if unread or not again:
            t["passed"] = False
        if questions:
            t["state"], outcome = "waiting", "waiting for the user"
        elif again:
            t["state"], outcome = "pending", "pending, for one relaunch"
        else:
            t["state"], outcome = "noted", "noted"
    else:
        # The questions that the user gets from this result. A task
        # with one waits, and the launch after the answers also gets
        # each answer that no launch has applied.
        questions = []
        if status in ("needs-user", "unconverged"):
            questions = res.get("questions") or []
        # An answer that arrived during the launch needs a launch
        # of its own, so the task does not settle before it.
        again = (
            bool(unsent) and not questions and status in ("approved", "unconverged")
        )
        # Fixes from the reviews of other tasks do not undo an
        # approval. The task passes now, and a light launch then
        # applies them.
        passed = status == "approved" and all(x.get("from") for x in unsent)
        if passed:
            count = t["count"] + 1
            step(
                "marker",
                lambda: sh(
                    "aven", "edit", ref, "--metadata", f"{MARKER}={count}", cwd=repo
                ),
            )
            # A final review can settle the task with minor findings,
            # and no reviser applies them, so the note keeps them.
            verdict = (
                f"Review {count} still stands after the fixes from the reviews of"
                " other tasks."
                if res.get("unreviewed")
                else f"Review {count} passed."
            )
            body = f"{verdict} {summary}".strip()
            if res.get("findings"):
                body += (
                    "\n\nThe final review left these minor findings open:"
                    f"\n\n{findings_text(res)}"
                )
            step("note", lambda: aven_note(repo, ref, body))
        else:
            step("unmark", unmark)
        if status == "unconverged" and not again:
            body = (
                "The review did not converge, so the task has open findings."
                f" {notes}".rstrip() + f"\n\n{findings_text(res)}"
            ).strip()
            step("note", lambda: aven_note(repo, ref, body))
        raise_asks(st, d, ref, res, questions, full)
        hand_fixes(st, repo, ref, res, step)
        t["answers"] = unsent
        t["errors"] = 0
        t["round"] = max(int(res.get("rounds") or 0) + 1, t["round"])
        t["full"] = False
        t["passed"] = passed
        if again and passed:
            t["state"], outcome = "pending", "pending, for the new fixes"
        elif again:
            t["state"], outcome = "pending", "pending, for the new answers"
        elif status == "approved":
            t["state"], outcome = "reviewed", f"reviewed {MARKER}={t['count'] + 1}"
        elif status == "unconverged" and not questions:
            t["state"], outcome = "noted", "noted, with its open findings"
        else:
            t["state"], outcome = "waiting", "waiting for the user"
    t["applied"] = []
    drop_worktree(repo, worktree(run, ref))
    if t["state"] == "reviewed":
        drop_scratch(repo, run, ref)
    print(f"RESULT {ref} {outcome}")
    print_action(st)


def cmd_asks(a):
    """Print every open ask, so the caller can compare them before it asks.

    The reviews of two tasks can report the same issue, or ask questions
    whose answers conflict. The caller sees each open ask at once, asks
    one question for each group of asks that ask the same thing, and
    passes each answer to every ask of its group.

    With --short, the command prints one line per ask, so many asks do not
    fill the context of the caller. The caller then reads the whole data
    of the asks of one dialog by their ids. The batch holds every open ask
    in each form, because the user is answering the whole run.
    """
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        sync_tasks(st)
        batch = asks_of(st)
        if not batch:
            print("no ask is open")
            print_action(st)
            return
        picked = [find_ask(st, i) for i in dict.fromkeys(a.ids)] or batch
        st["batch"] = [x["id"] for x in batch]
        if a.short:
            for x in picked:
                title = json.dumps(st["tasks"][x["ref"]]["title"])
                split = " split" if x["data"].get("split") else ""
                print(f"{x['id']} {x['kind']} {x['ref']} {title}: {ask_text(x)}{split}")
            print_action(
                st,
                f"Follow {reference('questions.md')}. Group the asks by their"
                " lines. Then run `ultrareview.py asks <id>...` with the ids of the"
                " asks that the next dialog covers, and take its action.",
            )
            return
        print(
            json.dumps(
                {
                    "ids": [x["id"] for x in picked],
                    "asks": [ask_view(st, x) for x in picked],
                },
                indent=1,
            )
        )
        print_action(
            st,
            f"Follow {reference('questions.md')}. Settle each question of the"
            " agents that your session already"
            " answers, with `ultrareview.py answer <id>... '<answer>' --orchestrator"
            " '<reason>'`. Compare the other asks. Asks that ask the same thing, or whose"
            " answers conflict, get one question that names each of their tasks"
            " and the conflict. Write the questions, and call AskUserQuestion with"
            f" at most {BATCH} of them: a header of at most {HEADER} characters,"
            f" and {OPTIONS[0]} to {OPTIONS[1]} options each. Name the tasks and"
            " the evidence in each question. Put the option that you recommend"
            " first, with (Recommended) after its label. For each question, run"
            " `ultrareview.py answer <id>... '<answer>'` with each ask that it"
            " covered, and with the label of the chosen option or the text that"
            " the user typed. Pass `--asked '<question>'` when the question covered"
            " several asks or asked something else than its ask. If the user"
            " dismisses the dialog or asks to stop the questions, run"
            " `ultrareview.py defer`.",
        )


def plain(text):
    """An answer or a label without the mark of a recommended option.

    The orchestrator marks the option that it recommends with
    (Recommended) after the label, and the answer then repeats the mark.
    """
    return re.sub(r"\s*\(recommended\)\s*$", "", text.strip(), flags=re.I)


def chosen(text, *labels):
    """The label that an answer names, or None for the user's own text."""
    for label in labels:
        if plain(text).lower() == label.lower():
            return label
    return None


def overturn(st, repo, ask, text, seen):
    """Replace an answer that the orchestrator gave with the user's answer.

    The orchestrator lists each ask that it settled, and the user can
    answer one of them again. The note of the user overturns the note of
    the orchestrator, and the next launch of the task applies the answer
    of the user. A launch that already applied the answer of the
    orchestrator settled the task, so the task returns to pending. A task
    that moved to another project does not return, and the note holds the
    answer for its next reader.
    """
    ref, d = ask["ref"], ask["data"]
    t = st["tasks"][ref]
    earlier = ask["outcome"]
    aven_note(
        repo,
        ref,
        decision(
            f"the review asked: {d['question']}{seen} The orchestrator of the review"
            f" had answered: {earlier} The user overturned that answer, and answered:"
            f" {text}"
        ),
    )
    # The answer of the orchestrator leaves the next launch when no
    # launch sent it yet.
    t["answers"] = [
        x
        for x in t["answers"]
        if x.get("sent") or not (x.get("reason") and x["question"] == d["question"])
    ]
    t["answers"].append(
        {
            "question": f"{d['question']}{seen}",
            "answer": f"{text} (The user overturned the earlier answer of the"
            f" orchestrator: {earlier})",
            "noted": True,
        }
    )
    ask["outcome"] = text
    ask["by"] = "user"
    ask.pop("reason", None)
    if t["state"] in SETTLED and t["state"] != "closed":
        if project := moved_to(st, shown(repo, ref)):
            return (
                f" {ref} moved to the project {project}, so this run does not review"
                " it again. A note on the task holds the answer."
            )
        t["state"] = "pending"
        t["errors"] = 0
    return ""


def answer_ask(st, run, repo, ask, text, seen, reason=""):
    """Apply one answer to one ask, and return the extra action.

    seen holds the sentence that names the question that the user saw,
    or an empty string when the user saw the question of the ask. reason
    holds why the orchestrator answered the ask from the context of its
    session, or an empty string for an answer of the user. An open ask
    gets the answer. An ask that the orchestrator settled gets the
    answer of the user in place of the answer of the orchestrator.

    A move to another project also ends the review of an inflight task,
    whose agent can still run.
    """
    ref, d = ask["ref"], ask["data"]
    t = st["tasks"][ref]
    if ask["kind"] == "question":
        # The note names the option as the agents wrote it, whatever
        # the case of the answer.
        text = chosen(text, *(o["label"] for o in d["options"])) or text
    if ask["state"] == "settled":
        return overturn(st, repo, ask, text, seen)
    if reason:
        aven_note(
            repo,
            ref,
            f"{ORCHESTRATOR} the review asked: {d['question']} The orchestrator of"
            f" the review answered from the context of its session, and the user"
            f" did not see the question. The answer: {text} The reason: {reason}",
        )
        t["answers"].append(
            {"question": d["question"], "answer": text, "reason": reason, "noted": True}
        )
        settle(ask, text)
        ask["by"], ask["reason"] = "orchestrator", reason
        release(st, ref)
        return ""
    if ask["kind"] == "question":
        aven_note(
            repo,
            ref,
            decision(f"the review asked: {d['question']}{seen} The user answered: {text}"),
        )
        t["answers"].append(
            {"question": f"{d['question']}{seen}", "answer": text, "noted": True}
        )
        settle(ask, text)
        release(st, ref)
        return ""
    if ask["kind"] == "close":
        if chosen(text, CLOSE):
            close_task(
                st,
                repo,
                ask,
                ref,
                d["kind"],
                d.get("duplicate_of"),
                f"the user closed this task as {close_as(d)}. {d['evidence']}{seen}",
            )
            settle(ask, text)
            return ""
        aven_note(
            repo,
            ref,
            decision(
                f"the review proposed to close this task as {close_as(d)}."
                f" {d['evidence']}{seen} The user answered: {text}"
            ),
        )
        t["answers"].append(
            {
                "question": f"The review proposed to close this task as"
                f" {close_as(d)}. {d['evidence']}{seen}",
                "answer": text,
                "noted": True,
                # The launch that proposed the close did not review
                # the task as one that remains open.
                "full": True,
            }
        )
        settle(ask, text)
        release(st, ref)
        if chosen(text, KEEP_OPEN):
            return ""
        return (
            " The user answered in their own words, and the script"
            f" kept {ref} open for another review. When the answer asks"
            " for more, such as a close of another kind, act on it"
            " yourself."
        )
    if ask["kind"] == "proposal":
        what = proposal_text(d)
        extra = ""
        if chosen(text, APPLY):
            note_once(
                repo, ask, ref, decision(f"the user set {what}. {d['reason']}{seen}")
            )
            flags = []
            for field in ("status", "priority", "project"):
                if d.get(field):
                    flags += [f"--{field}", d[field]]
            moved = d.get("project") and t["state"] not in SETTLED
            if moved:
                # The ref changes with the project, so the notes go
                # to the task before the move.
                note_answers(st, repo, ref)
                note_open(st, repo, ref)
            sh("aven", "edit", ref, *flags, cwd=repo)
            if moved:
                # The task left the project of the run, and its ref
                # changed with the project.
                inflight = t["state"] == "inflight"
                t["state"] = "noted"
                print_ended(leave(st, ref, BY_MOVE))
                extra = (
                    f" {ref} moved to the project {d['project']}, so this run"
                    " stops its review. A run in that project reviews it."
                )
                if inflight:
                    extra += end_launch(repo, run, ref, "this run stopped its review")
        else:
            aven_note(
                repo,
                ref,
                decision(
                    f"the review proposed {what}. {d['reason']}{seen} The user kept"
                    f" the task as it is, with the answer: {text}"
                ),
            )
            if not chosen(text, KEEP):
                extra = (
                    " The user answered in their own words, and the script"
                    f" changed no field of {ref}. Act on that answer yourself."
                )
        settle(ask, text)
        return extra
    if chosen(text, CREATE):
        ask["state"] = "accepted"
        return ""
    aven_note(
        repo,
        ref,
        decision(
            f'the review reported "{d["title"]}".{seen} The user chose not'
            f" to file it, with the answer: {text}\n\n{d['description']}"
        ),
    )
    settle(ask, text)
    if chosen(text, SKIP):
        return ""
    return (
        " The user answered in their own words, and the script"
        f' did not file "{d["title"]}". Act on that answer yourself.'
    )


def file_action(accepted):
    """The action that files the issue asks that one answer accepted."""
    ids = " ".join(x["id"] for x in accepted)
    titles = ", ".join(json.dumps(x["data"]["title"]) for x in accepted)
    if len(accepted) == 1:
        text = f" Then file the issue with `ultrareview.py file {ids}`."
    else:
        text = (
            " Then file one task for each issue with"
            f" `ultrareview.py file {ids}`. When several of the asks report one"
            " issue, file one task for them with `ultrareview.py file <id>..."
            " --merge`, and leave them out of the other command."
        )
    # An issue lacks a type when its agent did not give one, or when the
    # run stored it before issues carried a type. The orchestrator then
    # picks the type.
    if untyped := [x["id"] for x in accepted if not x["data"].get("type")]:
        text += (
            f" The agents did not give a type for {', '.join(untyped)}, so pass --type with"
            " its Conventional Commits type."
        )
    return (
        f" Search the open tasks for a duplicate of {titles}.{text}"
        f" {reference('issues.md')} gives the steps."
    )


def ended_action(asks, event):
    """The action after an event, such as a close, ended asks without an answer."""
    ids = ", ".join(x["id"] for x in asks)
    return (
        f" The {event} ended {ids} without an answer. Tell the user the question of each"
        " ENDED line. When the user already answered it in this dialog, do not run"
        " `ultrareview.py answer` for it, but write the answer into its task with"
        " `aven note`, and do what the answer asks. When it still matters, ask the user."
        f" {reference('questions.md')} gives the steps."
    )


def option_closes(repo, picked, text):
    """The closes of the options that an answer names, by the ref of the task.

    Each value holds the ask, its option, the kind of the close, and the
    surviving task. A duplicate without a surviving task of its own is a
    duplicate of the task under review. The function leaves out a task
    that is not open.
    """
    found = {}
    for ask in picked:
        option = option_of(ask, text) or {}
        for close in option.get("closes") or []:
            task = shown(repo, close["ref"].strip())
            if task is None or not is_open(task):
                warn(f"the answer closes {close['ref']}, which is not an open task of aven")
                continue
            survivor = (close.get("duplicate_of") or "").strip() or ask["ref"]
            found.setdefault(
                task["task"]["ref"], (ask, option, close["kind"], survivor)
            )
    return found


def check_survivor(repo, ask, ref, survivor, closing, instead):
    """Refuse the close of a duplicate whose surviving task does not remain open."""
    task = shown(repo, survivor)
    if task is None or not is_open(task) or task["task"]["ref"] in closing:
        die(
            f"{ref} is a duplicate of {survivor}, and {survivor} is not an open"
            f" task that this answer keeps. Closing both loses the issue. {instead},"
            f" or run defer {ask['id']}"
        )


def close_options(st, run, repo, picked, text, closing, seen):
    """Close each task of option_closes, and return the extra action.

    A close also ends the review of an inflight task, whose agent can still
    run.
    """
    extra = ""
    for ref, (ask, option, kind, survivor) in closing.items():
        described = option.get("description")
        inflight = st["tasks"].get(ref, {}).get("state") == "inflight"
        close_task(
            st,
            repo,
            ask,
            ref,
            kind,
            survivor,
            f"the user closed this task as {kind}"
            + (f" of {survivor}" if kind == "duplicate" else "")
            + f". The review of {ask['ref']} asked: {ask['data']['question']}{seen}"
            f" The user answered: {option['label']}" + (f": {described}" if described else ""),
            keep=picked,
        )
        print(f"CLOSE {ref} {CLOSE_STATUS[kind]}")
        if inflight:
            extra += end_launch(repo, run, ref, "the task is closed")
    # An answer in other words can still decide a close, and only the
    # orchestrator can read it.
    unread = {
        close["ref"].strip().upper()
        for ask in picked
        if ask["kind"] == "question" and option_of(ask, text) is None
        for option in ask["data"]["options"]
        for close in option.get("closes") or []
    } - {ref.upper() for ref in closing}
    if unread:
        extra += (
            f" An option of the question closes {', '.join(sorted(unread))}, and the"
            " answer is not the label of an option, so the script closed no such"
            " task. When the user decided to close one, close it as"
            f" {reference('questions.md')} says."
        )
    return extra


def cmd_answer(a):
    """Apply one answer to each ask that its question covered.

    One question of the dialog can cover several asks, such as the same
    issue that the reviews of two tasks reported, or two questions whose
    answers conflict. Each ask gets the same answer, and each task records
    the decision in a note of its own.

    With --orchestrator, the orchestrator answers questions of the agents
    from the context of its session, and the notes credit the
    orchestrator. Without it, the answer can also name an ask that the
    orchestrator settled, and the answer of the user then replaces the
    answer of the orchestrator.

    The label of an option with a closes list also closes each task of
    that list. The orchestrator cannot give such an answer, because only
    the user closes a task. When a close or a move to another project ends
    other questions of a task, the action tells the orchestrator to report
    them to the user.
    """
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        reason = (a.orchestrator or "").strip()
        if a.orchestrator is not None and not reason:
            die("--orchestrator takes the reason why the session answers the ask")
        if reason and a.asked:
            die(
                "--asked names the question that the user saw, and --orchestrator"
                " answers an ask that the user did not see. Pass one of them"
            )
        picked = []
        for ask_id in a.ids:
            ask = find_ask(st, ask_id, states=("open", "settled"))
            if ask["state"] == "settled" and (ask.get("by") != "orchestrator" or reason):
                die(
                    f"the ask {ask['id']} is settled, not open. answer takes a settled"
                    " ask only for the user's answer to an ask that the orchestrator"
                    " settled"
                )
            if ask in picked:
                die(f"the answer names the ask {ask['id']} twice")
            picked.append(ask)
        if reason and (kind := next((x["kind"] for x in picked if x["kind"] != "question"), None)):
            die(
                f"the orchestrator answers only questions of the agents, and a {kind}"
                " ask needs the user. Ask the user"
            )
        kinds = {x["kind"] for x in picked}
        if len(kinds) > 1:
            die(
                "one answer takes asks of one kind, and these asks are of the kinds"
                f" {', '.join(sorted(kinds))}. Run answer for each kind with the"
                " label or the text that fits it"
            )
        text = plain(a.text)
        if not text:
            die("the answer is empty. To end an ask without an answer, run defer")
        if kinds == {"close"} and chosen(text, CLOSE):
            # Check each close before the first write, so that a refused
            # answer closes no task.
            refs = {x["ref"] for x in picked}
            for ask in picked:
                if ask["data"]["kind"] == "duplicate":
                    check_survivor(
                        repo,
                        ask,
                        ask["ref"],
                        ask["data"]["duplicate_of"],
                        refs,
                        f"Answer `{KEEP_OPEN}` instead",
                    )
        closing = {}
        if kinds == {"question"}:
            if reason and any((option_of(x, text) or {}).get("closes") for x in picked):
                die(
                    f"the option `{text}` closes a task, and only the user closes a"
                    " task. Ask the user"
                )
            closing = option_closes(repo, picked, text)
            for ref, (ask, _, kind, survivor) in closing.items():
                if kind == "duplicate":
                    check_survivor(
                        repo, ask, ref, survivor, closing, "Ask the user for another option"
                    )
        asked = (a.asked or "").strip()
        seen = f" The user saw the question: {asked}" if asked else ""
        extras = []
        others = [x for x in asks_of(st, kinds=OWN) if x not in picked]
        # The closes come before the answers, because a write that fails
        # must leave each ask open for a second call.
        if kinds == {"question"} and not reason:
            extras.append(close_options(st, run, repo, picked, text, closing, seen))
        for ask in picked:
            overturned = ask["state"] == "settled"
            extra = answer_ask(st, run, repo, ask, text, seen, reason)
            if extra and extra not in extras:
                extras.append(extra)
            how = " by the orchestrator" if reason else " again by the user" if overturned else ""
            print(f"ANSWER {ask['id']} {ask['state']}{how}")
        # A close ends the Close ask of its task without a report, as
        # close_task() says.
        if lost := [
            x for x in others if x.get("outcome") == BY_CLOSE and x["kind"] == "question"
        ]:
            extras.append(ended_action(lost, "close"))
        if lost := [x for x in others if x.get("outcome") == BY_MOVE]:
            extras.append(ended_action(lost, "move"))
        if reason:
            extras.append(
                " In your next message to the user, list each ask that you settled,"
                " with its id, its task, your answer, and your reason. The user can"
                " overturn one, and you then pass the user's answer with"
                " `ultrareview.py answer <id> '<answer>'`."
            )
        if accepted := [x for x in picked if x["state"] == "accepted"]:
            extras.append(file_action(accepted))
        then = batch_action(st)
        extra = "".join(extras).strip()
        print_action(st, f"{extra} Then: {then}" if extra else then)


def cmd_defer(a):
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        if a.ids:
            picked = [find_ask(st, i, states=("open", "accepted")) for i in a.ids]
        else:
            picked = asks_of(st, states=("open", "accepted"))
        check_unfinished(repo, picked)
        for ask in picked:
            ref, d = ask["ref"], ask["data"]
            body = ""
            if ask["kind"] in OWN:
                note_unanswered(repo, ask)
            elif ask["kind"] == "proposal":
                body = (
                    f"the review proposed {proposal_text(d)}, and the user has not"
                    f" decided. {d['reason']}"
                )
            elif ask["state"] == "accepted":
                body = (
                    f'the review reported "{d["title"]}", and the user accepted the'
                    " issue for a task of its own. The run ended the question before"
                    f" anyone filed that task.\n\n{d['description']}"
                )
            else:
                body = (
                    f'the review reported "{d["title"]}", and the user has not'
                    f" decided whether to file it.\n\n{d['description']}"
                )
            if body:
                aven_note(repo, ref, decision(body))
            settle(ask, "deferred")
            print(f"deferred {ask['id']}")
        for ref in in_state(st, "waiting"):
            if not asks_of(st, ref, kinds=OWN):
                note_answers(st, repo, ref)
                st["tasks"][ref]["state"] = "noted"
                print(f"noted {ref}")
        print_action(st, batch_action(st))


def cmd_set(a):
    repo = main_checkout()
    run = run_dir(repo)
    with edited(run) as st:
        ref = held(st, a.ref)
        t = st["tasks"][ref]
        if t["state"] in SETTLED:
            die(f"{ref} is already {t['state']}")
        note_answers(st, repo, ref)
        note_open(st, repo, ref)
        # The run does not record this note, so it must be the last aven
        # write. When a write after it fails, a second call writes the
        # note again.
        aven_note(repo, ref, a.note)
        lost = leave(st, ref, "the caller noted the task")
        t["state"] = "noted"
        drop_worktree(repo, worktree(run, ref))
        print_ended(lost)
        print(f"noted {ref}")
        then = batch_action(st)
        if lost:
            then = f"{ended_action(lost, 'set command').strip()} Then: {then}"
        print_action(st, then)


# Arguments


def positive(text):
    try:
        n = int(text)
    except ValueError:
        n = 0
    if n < 1:
        raise argparse.ArgumentTypeError(f"{text!r} is not a number of 1 or more")
    return n


def role_model(text):
    role, sep, model = text.partition("=")
    model = model.strip()
    if not sep or role not in (*ROLES, DEFAULT_ROLE) or model not in (*launch.MODELS, ""):
        raise argparse.ArgumentTypeError(
            f"{text!r} is not ROLE=MODEL with a role out of"
            f" {', '.join((*ROLES, DEFAULT_ROLE))}, and a model out of"
            f" {', '.join(launch.MODELS)}. The Agent tool takes no model id"
        )
    return role, model


MODEL_HELP = (
    "the model of the agents of one role, out of reviewer, reviser, and default."
    f" MODEL is one of {', '.join(launch.MODELS)}. An empty MODEL removes the model of"
    " the role"
)
FLOOR_HELP = (
    "each action names a low disk when fewer than N GB of the disk of the home"
    " directory are free"
)


def main():
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    sub = p.add_subparsers(dest="cmd", required=True)

    s = sub.add_parser("init", help="start a run")
    s.add_argument(
        "--run",
        required=True,
        metavar="DIR",
        help="the directory of the new run. When DIR holds an earlier run, the"
        " run takes the next free directory beside it, such as DIR-2",
    )
    s.add_argument(
        "--project",
        required=True,
        metavar="KEY",
        help="the key of the aven project of the repository, not the prefix of its refs",
    )
    s.add_argument("--limit", type=positive, default=5, help="tasks at the same time")
    s.add_argument(
        "--pass",
        dest="passes",
        type=positive,
        default=1,
        metavar="N",
        help="review each open task that has passed fewer than N reviews",
    )
    s.add_argument("--rounds", type=positive, default=2, help="review rounds per launch")
    s.add_argument(
        "--base",
        metavar="BRANCH",
        help="the branch that the agents verify against. The default is the"
        " branch of the main checkout",
    )
    s.add_argument(
        "--manual",
        action="store_true",
        help="review only the tasks of the add command",
    )
    s.add_argument("--status", choices=AVEN_OPEN, help="review only tasks of this status")
    s.add_argument(
        "--priority", choices=tuple(PRIORITY), help="review only tasks of this priority"
    )
    s.add_argument("--label", help="review only tasks that carry this label")
    s.add_argument(
        "--epic",
        action="append",
        default=[],
        metavar="REF",
        help="review only the children of this epic. Repeat the flag to review the"
        " children of several epics",
    )
    s.add_argument(
        "--model", type=role_model, action="append", metavar="ROLE=MODEL", help=MODEL_HELP
    )
    s.add_argument(
        "--disk-floor-gb",
        type=int,
        default=DISK_FLOOR_GB,
        metavar="N",
        help=f"{FLOOR_HELP}. The default is {DISK_FLOOR_GB}",
    )
    s.set_defaults(fn=cmd_init)

    s = sub.add_parser(
        "config", help="change the limit, the rounds, the models, and the disk floor"
    )
    s.add_argument("--limit", type=positive)
    s.add_argument("--rounds", type=positive)
    s.add_argument(
        "--model", type=role_model, action="append", metavar="ROLE=MODEL", help=MODEL_HELP
    )
    s.add_argument("--disk-floor-gb", type=int, metavar="N", help=FLOOR_HELP)
    s.set_defaults(fn=cmd_config)

    s = sub.add_parser("status", help="print the run")
    s.set_defaults(fn=cmd_status)

    s = sub.add_parser("add", help="hold the named tasks, whatever their count")
    s.add_argument("refs", nargs="+", metavar="REF")
    s.add_argument(
        "--issue",
        nargs="+",
        metavar="ID",
        help="the accepted issue asks that the task of the one REF covers",
    )
    s.set_defaults(fn=cmd_add)

    s = sub.add_parser(
        "file", help="file accepted issue asks as tasks, and add the tasks to the run"
    )
    s.add_argument("ids", nargs="+", metavar="ID", help="the accepted issue asks")
    s.add_argument(
        "--merge",
        action="store_true",
        help="file one task for all the asks, because they report one issue. The"
        " first ask gives the title and the start of the description. The default"
        " is one task per ask",
    )
    s.add_argument(
        "--epic",
        metavar="REF",
        help="the open epic of each new task. The default for a second change of a"
        " task is the epic of that task, and the default for every other issue is"
        f" the {MISC} epic of the project",
    )
    s.add_argument(
        "--type",
        choices=TYPES,
        help="the type label of each issue whose agent did not give a type",
    )
    s.set_defaults(fn=cmd_file)

    s = sub.add_parser("next", help="start at most one task per free slot")
    s.add_argument(
        "--usage-reset",
        action="store_true",
        help="start tasks again after a usage limit stopped a launch. Pass it"
        " only after an agent on the model of the limit replied",
    )
    s.add_argument(
        "--signed-in",
        action="store_true",
        help="start tasks again after an expired login stopped a launch. Pass it"
        " only after the user signed in with /login",
    )
    s.set_defaults(fn=cmd_next)

    s = sub.add_parser("pause", help="keep next from starting a task until resume")
    s.set_defaults(fn=cmd_pause)

    s = sub.add_parser("resume", help="end the pause of the run")
    s.set_defaults(fn=cmd_resume)

    s = sub.add_parser("relaunch", help="start a new launch of one pending or inflight task")
    s.add_argument("ref")
    s.set_defaults(fn=cmd_relaunch)

    s = sub.add_parser(
        "step",
        help="continue the launch of a task after its agent ended",
        description="Record how the agent of an inflight task ended, and print the next"
        " agent of the launch. After the last agent, apply the result of the launch. An"
        " agent without a valid result gets one retry. When a usage limit or an expired"
        " login stopped the agent, the launch waits for the same agent, and next prints"
        " it again.",
    )
    s.add_argument("ref")
    s.add_argument(
        "output_file",
        nargs="?",
        metavar="output-file",
        help="the path that the <output-file> tag of the notification names. Leave it"
        " out when no notification comes, such as in a new session. The command then"
        " prints the same agent again unless that agent wrote its result",
    )
    s.add_argument(
        "--error",
        metavar="TEXT",
        help="the error that the notification names, for an output file that holds no"
        " transcript",
    )
    s.set_defaults(fn=cmd_step)

    s = sub.add_parser("asks", help="print the open asks for AskUserQuestion")
    s.add_argument("ids", nargs="*", metavar="ID", help="the default is every open ask")
    s.add_argument("--short", action="store_true", help="print one line per ask")
    s.set_defaults(fn=cmd_asks)

    s = sub.add_parser(
        "answer", help="apply one answer of the user to each ask that its question covered"
    )
    s.add_argument("ids", nargs="+", metavar="ID", help="the asks of one kind that the question covered")
    s.add_argument("text", help="the label of the chosen option, or the user's own text")
    s.add_argument(
        "--orchestrator",
        metavar="REASON",
        help="answer questions of the agents from the context of the session, for"
        " the reason given. The note credits the orchestrator, not the user",
    )
    s.add_argument(
        "--asked",
        metavar="QUESTION",
        help="the question that the user saw, when it covered several asks or"
        " asked something else than the ask",
    )
    s.set_defaults(fn=cmd_answer)

    s = sub.add_parser(
        "defer", help="end open asks, and accepted issue asks whose task nobody filed"
    )
    s.add_argument("ids", nargs="*", metavar="ID", help="the default is every ask")
    s.set_defaults(fn=cmd_defer)

    s = sub.add_parser("set", help="note a task by hand")
    s.add_argument("ref")
    s.add_argument("state", choices=("noted",))
    s.add_argument("--note", required=True, help="the reason, which the task gets as a note")
    s.set_defaults(fn=cmd_set)

    a = p.parse_args()
    a.fn(a)


if __name__ == "__main__":
    main()

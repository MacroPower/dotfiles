#!/usr/bin/env python3
"""Find friction that recurs across past Claude Code sessions.

The script reads audit.db, the database that the claude-audit command
writes. Run claude-audit first, so that the database holds the latest
sessions. The script also reads events.db, in which hook-router records
its decisions and the run time of each call. The groups and slow
commands join the two databases on the ID of the call. Without
events.db, or for a call that it does not hold, they use audit.db
alone. The script does not change either database.

The groups command groups the errors and the denials of a period by
their message. The group that most sessions hold comes first. Messages
that differ only in values such as a path, a number, or a quoted command
share one group. The rules line of a group counts the hook-router rules
that denied its calls, or that asked for an approval that a call did not
get. A rule is missing when events.db does not link it to the call. The
projects line counts the sessions of the group in each project. The
command leaves out these calls and counts them in its last lines:

- Bash commands that exited nonzero without a line that names a
  problem. Many of those exits are normal, such as a search without a
  match or a diff that found a change.
- Calls of a group that fewer than --min-sessions sessions hold.

It also leaves out the calls that the user rejected or that something
interrupted or cancelled, without a count. The corrections command
covers the ones that the user stopped.

The corrections command finds what the user typed around the calls that
the user rejected or interrupted. For each one, it prints the prompt
before the call and the first prompt after it. It does not find a
correction that the user typed after a turn finished.

The slow command lists the calls whose time is at least --min-seconds,
the longest first. The time is the run time from events.db, which does
not include the wait for an approval. When events.db does not hold a run
time, the time is the one from the call to its result, which includes
that wait. A separate list holds those calls, and marks each time as an
upper bound with "at most". The command leaves out the calls that did
not run, and the tools that wait for an answer of the user.

The large command lists the calls whose result put at least --min-tokens
into the context, the largest first. Before the list, it totals these
calls for each tool. The transcript does not record the tokens of a
result, so the script estimates them from the characters of its text. An
image does not count. The result of a subagent call fills only the
context of that subagent, and the list marks the call with "subagent".

The groups, slow, and large commands cover one session with --session.

The sessions command lists the sessions of a period, the latest first,
with the number of entries in the main transcript of each one. An entry
is a prompt, a text of Claude, a call, or a result. The first line holds
the totals. It also counts the sessions whose transcript file does not
exist, which the list leaves out.

The transcript command prints the number of entries in the main
transcript of a session. Then it prints each entry on one line, after
its number. The entries do not include the transcripts of subagents.

The excerpt command prints the part of a transcript around one call,
also when a subagent made the call. The groups, corrections, slow,
large, and transcript commands print the ID of each call that they
list.
"""

import argparse
import json
import os
import re
import sqlite3
import sys
from collections import Counter
from contextlib import closing
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from pathlib import Path

DEFAULT_PERIOD = "30d"
UNITS = {"h": "hours", "d": "days", "w": "weeks"}
# A call that the user rejected. Claude Code also records the kind
# user-rejected for a call that needed an approval in a session where
# nobody could answer the prompt. The source of that refusal is config.
REJECTED = (
    "(ifnull(denial_kind, '') = 'user-rejected' AND ifnull(permission_source, '') != 'config')"
)
# A call that something stopped. The message does not name a problem, so
# these calls do not form a useful group.
STOPPED = f"({REJECTED} OR ifnull(denial_kind, '') IN ('interrupted', 'cancelled'))"
# The calls whose prompts the corrections command reads. An interrupted
# call of a subagent does not count, because the agent that started the
# subagent can stop it too.
CORRECTED = f"({REJECTED} OR (denial_kind = 'interrupted' AND NOT subagent))"
# The calls that ran. Claude Code can interrupt a call that runs, and
# every other kind of denial stops the call before it starts. The time of
# the two tools is the time that the user takes to answer.
RAN = (
    "(ifnull(denial_kind, 'interrupted') = 'interrupted'"
    " AND tool NOT IN ('AskUserQuestion', 'ExitPlanMode'))"
)
# The views of events.db, with at most one row for each call. The rules of
# a call are the ones that denied it or asked for an approval.
EVENT_VIEWS = """
CREATE TEMP VIEW call_rules AS
SELECT tool_use_id, max(action = 'deny') AS denied,
    group_concat(DISTINCT rule || iif(pattern = '', '', ' (' || pattern || ')')) AS rules
FROM events.decisions WHERE action IN ('deny', 'ask') GROUP BY tool_use_id;
CREATE TEMP VIEW run_times AS
SELECT tool_use_id, max(duration_ms) / 1000.0 AS run_seconds
FROM events.tool_calls GROUP BY tool_use_id;
"""
# The same views without events.db.
EMPTY_VIEWS = """
CREATE TEMP VIEW call_rules AS
SELECT NULL AS tool_use_id, NULL AS denied, NULL AS rules WHERE false;
CREATE TEMP VIEW run_times AS
SELECT NULL AS tool_use_id, NULL AS run_seconds WHERE false;
"""
# The characters of a tool result for each token. Results of Bash held a
# median of 2.4 characters for each token that the context grew, and most
# of them held between 1.9 and 2.7.
CHARS_PER_TOKEN = 2.4
# The length of the message of a group. Two messages that differ only
# after it share a group.
MESSAGE = 200
# The length of each input, prompt, and transcript entry in the output.
INPUT = 160
PROMPT = 400
ENTRY = 600
# The length of the call and of its result in an excerpt.
CALL = 2000
# The length of each entry that the transcript command prints.
LINE = 300

ANSI = re.compile(r"\x1b\[[0-9;?]*[A-Za-z]?")
# The text that Claude Code puts before the message of a hook or a tool.
WRAPPER = re.compile(r"^(?:<tool_use_error>|\w+:\S+ hook error: )|</tool_use_error>$")
# The end of the project of a session in a worktree. Claude Code names a
# project by the path of its directory, with a hyphen in place of each
# slash and period.
WORKTREE = re.compile(r"-(?:-claude)?-worktrees-.*")
EXIT = re.compile(r"^Exit code \d+\b")
# A line of the output of a command that names a problem.
PROBLEM = re.compile(
    r"\b(?:\w*(?:error|exception)(?=[:\s\[]|$)|fatal|panic|denied|refused|cannot|can't|could not"
    r"|unable to|not found|no such|unknown|unexpected|invalid|unrecognized"
    r"|unsupported|timed out|read-only|usage:)(?!\w)",
    re.I,
)
# What the user typed into the dialog in which the user rejected a call.
SAID = re.compile(r"\bthe user said:\s*(.+)", re.S)
# Each pattern matches a value that differs between two reports of the
# same problem. The order matters, because a path can hold a number.
VALUES = (
    (re.compile(r"(Permission to use \S+ with command ).*", re.S), r"\1<command>"),
    (re.compile(r"\bhttps?://[^\s'\"`]+"), "<url>"),
    # A quoted value that is one plain word, such as `spacectl`, names
    # the subject of the message, so it is not a value. The pattern still
    # matches it, so that its closing backquote does not open a match.
    (
        re.compile(r"`([^`]*)(?:`|$)"),
        lambda m: "<text>" if re.search(r"[\s/$\"]", m[1]) else m[0],
    ),
    (re.compile(r"(?<!\w)'[^'\n]*[\s/$\"][^'\n]*'(?!\w)"), "<text>"),
    (re.compile(r'(?<!\w)"[^"\n]*[\s/$][^"\n]*"(?!\w)'), "<text>"),
    (re.compile(r"(?<![\w<>/])(?:[\w.@+~-]*/)[^\s'\"`,;:()\[\]]+"), "<path>"),
    (re.compile(r"\b(?=[0-9a-f-]*\d)[0-9a-f][0-9a-f-]{6,}\b"), "<id>"),
    # The number of a status or of an exit code names the problem.
    (re.compile(r"(?<![\w.])(?<!status )(?<!code )\d+(?:[.,:]\d+)*"), "<n>"),
    # A count of one gives a singular noun.
    (re.compile(r"(<n> [a-z]{2,}?)(?:(?<=ch)es|(?<!s)s)\b"), r"\1"),
    # Some messages repeat one report for each bad value of the input.
    (re.compile(r"(\S.{7,}?)(?:[,;\s]+\1)+(?!\w)"), r"\1"),
)


def fail(message):
    sys.exit(f"history: {message}")


def period(text):
    """Parse a period such as 30d into a timedelta."""
    match = re.fullmatch(r"(\d+)([hdw])", text)
    if not match:
        raise argparse.ArgumentTypeError(
            f"{text!r} is not a number of hours, days, or weeks, such as 12h, 30d, or 2w"
        )
    try:
        value = timedelta(**{UNITS[match[2]]: int(match[1])})
        # The subtraction overflows when the period starts before year 1.
        datetime.now(UTC) - value
    except OverflowError:
        raise argparse.ArgumentTypeError(f"{text!r} is too long") from None
    return value


def positive(text):
    if not re.fullmatch(r"0*[1-9]\d*", text):
        raise argparse.ArgumentTypeError(f"{text!r} is not a positive number")
    return int(text)


def start_of(since):
    """Return the start of a period in the time format of a transcript."""
    return (datetime.now(UTC) - since).strftime("%Y-%m-%dT%H:%M:%S.000Z")


def state_dir():
    return Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local" / "state")


def read_only(path):
    """Return the URI that opens a database without write access."""
    return f"{path.resolve().as_uri()}?mode=ro"


def connect(path):
    if not path.is_file():
        fail(f"{path} does not exist. Run claude-audit to create it.")
    db = sqlite3.connect(read_only(path), uri=True)
    db.row_factory = sqlite3.Row
    return db


def attach_events(db, path):
    """Create the views of events.db, which are empty without that file."""
    # A fault in audit.db raises an error here, so that the handler below
    # does not name events.db for it.
    db.execute("SELECT 1 FROM main.sqlite_schema LIMIT 1")
    if not path.is_file():
        db.executescript(EMPTY_VIEWS)
        return
    try:
        db.execute("ATTACH DATABASE ? AS events", (read_only(path),))
        db.executescript(EVENT_VIEWS)
        # SQLite looks for the tables of a view only when a query reads it.
        db.execute("SELECT 1 FROM call_rules, run_times LIMIT 0")
    except sqlite3.Error as err:
        fail(f"reading {path}: {err}")


def cut(text, length):
    """Return text on one line, with at most length characters."""
    text = " ".join(text.split())
    return text if len(text) <= length else (text[: max(0, length - 3)] + "...")[:length]


def project_of(call):
    """Return the project of a call, which a worktree shares with its repository."""
    return WORKTREE.sub("", call["project"])


def problem(error):
    """Return the part of an error that names the problem.

    It returns None for the output of a command that does not name one.
    """
    error = WRAPPER.sub("", ANSI.sub("", error).strip()).strip()
    lines = [line.strip() for line in error.splitlines() if line.strip()]
    if not lines:
        return None
    if EXIT.match(lines[0]):
        return next((line for line in lines[1:] if PROBLEM.search(line)), None)
    # The first line of some messages is an introduction to the next ones.
    if lines[0].endswith((":", "[", "{")):
        return " ".join(lines)
    return lines[0]


def normalize(message):
    """Replace each value that differs between reports of one problem."""
    for pattern, name in VALUES:
        message = pattern.sub(name, message)
    return cut(message, MESSAGE)


@dataclass
class Group:
    """The calls whose errors or denials share a message."""

    message: str
    calls: int = 0
    tools: Counter = field(default_factory=Counter)
    rules: Counter = field(default_factory=Counter)
    # The latest call of each session, with the latest session last.
    sessions: dict = field(default_factory=dict)
    first: str = ""
    last: str = ""

    def add(self, call):
        self.calls += 1
        self.tools[call["tool"]] += 1
        if call["rules"]:
            self.rules[call["rules"]] += 1
        self.sessions.pop(call["session_id"], None)
        self.sessions[call["session_id"]] = call
        self.first = self.first or call["started_at"]
        self.last = call["started_at"]


def group_calls(db, start, session=None):
    """Group the errors since start, of every session or of one.

    Returns the groups, with the group of the most sessions first, and
    the number of errors that do not name a problem.
    """
    # An ask rule is behind the error of a call only when the call did not
    # get the approval. An approved call can fail for any other reason.
    calls = db.execute(
        "SELECT calls.*, iif(denied OR denial_kind IS NOT NULL, rules, NULL) AS rules"
        " FROM main.tool_calls AS calls LEFT JOIN call_rules USING (tool_use_id)"
        f" WHERE is_error AND started_at >= ? AND NOT {STOPPED}"
        " AND session_id = ifnull(?, session_id)"
        " ORDER BY started_at, tool_use_id",
        (start, session),
    )
    groups = {}
    unnamed = 0
    for call in calls:
        message = problem(call["error"] or "")
        if message is None:
            unnamed += 1
            continue
        message = normalize(message)
        groups.setdefault(message, Group(message)).add(call)
    ranked = sorted(groups.values(), key=lambda g: (-len(g.sessions), -g.calls, g.message))
    return ranked, unnamed


def counts(counter):
    return ", ".join(f"{name} {count}" for name, count in counter.most_common(5))


def print_groups(args, db):
    start = start_of(args.since)
    groups, unnamed = group_calls(db, start, args.session)
    recurring = [g for g in groups if len(g.sessions) >= args.min_sessions]
    shown = recurring[: args.limit]
    sessions = db.execute(
        "SELECT count(DISTINCT session_id) FROM tool_calls"
        " WHERE started_at >= ? AND session_id = ifnull(?, session_id)",
        (start, args.session),
    ).fetchone()[0]
    print(f"Errors and denials since {start[:10]}, in {sessions} sessions with tool calls.")
    for number, group in enumerate(shown, 1):
        print(
            f"\n{number}. sessions: {len(group.sessions)}, calls: {group.calls},"
            f" first: {group.first[:10]}, last: {group.last[:10]}, tools: {counts(group.tools)}"
        )
        print(f"   {group.message}")
        if group.rules:
            print(f"   rules: {counts(group.rules)}")
        # One session can repeat a call many times, so the line counts
        # sessions.
        projects = Counter(project_of(call) for call in group.sessions.values())
        print(f"   projects: {counts(projects)}")
        for call in list(group.sessions.values())[: -args.examples - 1 : -1]:
            print(f"   - {call['tool_use_id']} {cut(call['input'], INPUT)}")
    print(f"\nRecurring groups not shown: {len(recurring) - len(shown)}")
    print(f"Groups in fewer than {args.min_sessions} sessions: {len(groups) - len(recurring)}")
    print(f"Errors without a line that names a problem: {unnamed}")


def prompt_beside(db, call, after):
    """Return the prompt of the session next to the start of a call."""
    side, order = (">=", "ASC") if after else ("<", "DESC")
    return db.execute(
        f"SELECT * FROM prompts WHERE session_id = ? AND timestamp {side} ?"
        f" ORDER BY timestamp {order} LIMIT 1",
        (call["session_id"], call["started_at"]),
    ).fetchone()


def find_corrections(db, start):
    """Return the calls that the user stopped since start, latest first.

    Calls between the same two prompts share one entry, because the user
    stops parallel calls together. Each entry holds the calls, the prompt
    before them, the prompt after them, and what the user typed into the
    dialogs of the calls. A call without any reply of the user does not
    get an entry, and the second value counts those calls.
    """
    entries = {}
    silent = 0
    for call in db.execute(
        f"SELECT * FROM tool_calls WHERE {CORRECTED} AND started_at >= ?"
        " ORDER BY started_at DESC, tool_use_id",
        (start,),
    ):
        said = SAID.search(call["error"] or "")
        after = prompt_beside(db, call, after=True)
        if not said and not after:
            silent += 1
            continue
        before = prompt_beside(db, call, after=False)
        key = (call["session_id"], before and before["uuid"], after and after["uuid"])
        entry = entries.setdefault(
            key, {"calls": [], "before": before, "after": after, "said": []}
        )
        entry["calls"].append(call)
        if said:
            entry["said"].append(said[1])
    return list(entries.values()), silent


def print_corrections(args, db):
    start = start_of(args.since)
    entries, silent = find_corrections(db, start)
    print(f"Calls since {start[:10]} that the user rejected or interrupted.")
    for number, entry in enumerate(entries[: args.limit], 1):
        call = entry["calls"][0]
        print(f"\n{number}. session: {call['session_id']}, project: {project_of(call)}")
        if entry["before"]:
            print(f"   before: {cut(entry['before']['prompt'], PROMPT)}")
        for call in entry["calls"]:
            print(
                f"   - {call['tool_use_id']} {call['started_at'][:19]}"
                f" {call['tool']} {cut(call['input'], INPUT)}"
            )
        for said in entry["said"]:
            print(f"   said in the dialog: {cut(said, PROMPT)}")
        if entry["after"]:
            after = entry["after"]
            print(f"   after, {after['timestamp'][:19]}: {cut(after['prompt'], PROMPT)}")
    print(f"\nEntries not shown: {max(0, len(entries) - args.limit)}")
    print(f"Stopped calls without a later prompt: {silent}")


def slow_calls(db, start, seconds, session=None):
    """Return the calls since start whose time is at least seconds.

    The longest call comes first. Its time is exact when events.db holds
    the run time, and an upper bound otherwise.
    """
    return db.execute(
        "SELECT calls.*, run_seconds IS NOT NULL AS exact, ifnull(run_seconds, seconds) AS time"
        " FROM main.tool_calls AS calls LEFT JOIN run_times USING (tool_use_id)"
        f" WHERE {RAN} AND started_at >= ? AND ifnull(run_seconds, seconds) >= ?"
        " AND session_id = ifnull(?, session_id)"
        " ORDER BY time DESC, tool_use_id",
        (start, seconds, session),
    ).fetchall()


def print_slow(args, db):
    start = start_of(args.since)
    calls = slow_calls(db, start, args.min_seconds, args.session)
    print(f"Calls since {start[:10]} with a time of at least {args.min_seconds}s.")
    # One approval can wait for hours, so a joint list would show the
    # longest waits instead of the longest runs.
    for exact, title, mark in (
        (True, "Exact run times", ""),
        (False, "Upper bounds, which include the wait for an approval", "at most "),
    ):
        listed = [call for call in calls if call["exact"] == exact]
        print(f"\n{title}:")
        for call in listed[: args.limit]:
            print(
                f"- {mark}{call['time']:.1f}s {call['tool_use_id']} {call['started_at'][:10]}"
                f" session: {call['session_id']} project: {project_of(call)}"
                f" {call['tool']} {cut(call['input'], INPUT)}"
            )
        print(f"Calls not shown: {max(0, len(listed) - args.limit)}")


def tokens(chars):
    """Return the estimate of the tokens in a text of chars characters."""
    return f"~{chars / CHARS_PER_TOKEN / 1000:,.1f}k tokens"


def print_large(args, db):
    start = start_of(args.since)
    scope = "started_at >= ? AND session_id = ifnull(?, session_id) AND tool = ifnull(?, tool)"
    values = (start, args.session, args.tool)
    calls = db.execute(
        f"SELECT * FROM tool_calls WHERE {scope} AND result_chars >= ?"
        " ORDER BY result_chars DESC, tool_use_id",
        (*values, args.min_tokens * CHARS_PER_TOKEN),
    ).fetchall()
    unknown = db.execute(
        f"SELECT count(*) FROM tool_calls WHERE {scope}"
        " AND is_error IS NOT NULL AND result_chars IS NULL",
        values,
    ).fetchone()[0]
    print(f"Calls since {start[:10]} with a result of at least {args.min_tokens} tokens.")
    tools = {}
    for call in calls:
        tools.setdefault(call["tool"], []).append(call)
    sums = {tool: sum(call["result_chars"] for call in of) for tool, of in tools.items()}
    print("\nTotals by tool:")
    for tool in sorted(tools, key=lambda tool: (-sums[tool], tool)):
        sessions = len({call["session_id"] for call in tools[tool]})
        print(
            f"- {tool} {tokens(sums[tool])}, sessions: {sessions}, calls: {len(tools[tool])}"
        )
    print("\nLargest results:")
    for call in calls[: args.limit]:
        subagent = " subagent" if call["subagent"] else ""
        print(
            f"- {tokens(call['result_chars'])} {call['tool_use_id']} {call['started_at'][:10]}"
            f" session: {call['session_id']}{subagent} project: {project_of(call)}"
            f" {call['tool']} {cut(call['input'], INPUT)}"
        )
    print(f"Calls not shown: {max(0, len(calls) - args.limit)}")
    print(f"Results without a recorded size: {unknown}")


def transcript_of(projects, call):
    """Return the path of the transcript that holds a call."""
    session = projects / call["project"] / call["session_id"]
    if not call["agent_id"]:
        return session.with_name(f"{session.name}.jsonl")
    # The subagents of a Workflow have a directory of their own.
    paths = sorted(session.rglob(f"agent-{call['agent_id']}.jsonl"))
    return paths[0] if paths else session / f"agent-{call['agent_id']}.jsonl"


def text_of(content):
    if isinstance(content, str):
        return content
    return "\n".join(b.get("text", "") for b in content or [] if b.get("type") == "text")


def entries_of(line):
    """Yield the label, the tool use ID, and the text of each entry."""
    attachment = line.get("attachment") or {}
    if attachment.get("type") == "queued_command":
        yield "user", None, text_of(attachment.get("prompt"))
        return
    if line.get("type") not in ("user", "assistant"):
        return
    content = (line.get("message") or {}).get("content") or []
    if isinstance(content, str):
        content = [{"type": "text", "text": content}]
    for block in content:
        match block.get("type"):
            case "text":
                yield line["type"], None, block["text"]
            case "tool_use":
                yield f"call {block['name']}", block["id"], json.dumps(block["input"])
            case "tool_result":
                yield "result", block["tool_use_id"], text_of(block.get("content"))


def read_entries(path):
    entries = []
    with path.open(encoding="utf-8") as file:
        for text in file:
            try:
                line = json.loads(text)
            except json.JSONDecodeError:
                # Claude Code can be writing the last line.
                continue
            entries.extend(entries_of(line))
    return entries


def find_sessions(db, start="", session=None):
    """Return the sessions with a call or a prompt since start, latest first.

    Each row works as the call of transcript_of, which then returns the
    path of the main transcript.
    """
    return db.execute(
        "SELECT session_id, project, NULL AS agent_id, max(time) AS last FROM ("
        "SELECT session_id, project, started_at AS time FROM main.tool_calls"
        " UNION ALL SELECT session_id, project, timestamp FROM main.prompts)"
        " WHERE time >= ? AND session_id = ifnull(?, session_id)"
        " GROUP BY session_id ORDER BY last DESC, session_id",
        (start, session),
    ).fetchall()


def print_sessions(args, db):
    start = start_of(args.since)
    lines = []
    total = missing = 0
    for session in find_sessions(db, start):
        try:
            count = len(read_entries(transcript_of(args.projects, session)))
        except FileNotFoundError:
            missing += 1
            continue
        total += count
        lines.append(
            f"- {session['session_id']} entries: {count},"
            f" last: {session['last'][:19]}, project: {project_of(session)}"
        )
    print(
        f"Sessions since {start[:10]}: {len(lines)}, entries: {total},"
        f" sessions without a transcript file: {missing}"
    )
    for line in lines:
        print(line)


def print_transcript(args, db):
    sessions = find_sessions(db, session=args.session_id)
    if not sessions:
        fail(f"the database does not hold the session {args.session_id}")
    path = transcript_of(args.projects, sessions[0])
    try:
        entries = read_entries(path)
    except FileNotFoundError:
        fail(f"{path} does not exist. Claude Code deletes old transcripts.")
    print(f"{path}, entries: {len(entries)}")
    for number, (label, ref, text) in enumerate(entries, 1):
        if args.first <= number <= (args.last or number):
            name = f"{label} {ref}" if ref else label
            print(f"{number} {name}: {cut(text, args.chars)}")


def print_excerpt(args, db):
    call = db.execute(
        "SELECT * FROM tool_calls WHERE tool_use_id = ?", (args.tool_use_id,)
    ).fetchone()
    if not call:
        fail(f"the database does not hold the call {args.tool_use_id}")
    path = transcript_of(args.projects, call)
    try:
        entries = read_entries(path)
    except FileNotFoundError:
        fail(f"{path} does not exist. Claude Code deletes old transcripts.")
    places = [i for i, entry in enumerate(entries) if entry[1] == args.tool_use_id]
    if not places:
        fail(f"{path} does not hold the call {args.tool_use_id}")
    first, last = places[0], places[-1]
    print(f"{path}, {call['started_at']}")
    # Other calls and their results can lie between a call and its
    # result, so the excerpt leaves them out.
    for i in (
        *range(max(0, first - args.context), first),
        *places,
        *range(last + 1, min(len(entries), last + 1 + args.context)),
    ):
        label, _, text = entries[i]
        mark = ">" if i in places else " "
        print(f"{mark} {label}: {cut(text, CALL if i in places else ENTRY)}")


def parse(argv):
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument(
        "--db",
        type=Path,
        default=state_dir() / "claude-audit" / "audit.db",
        help="path of the database (default: $XDG_STATE_HOME/claude-audit/audit.db)",
    )
    parser.add_argument(
        "--events-db",
        type=Path,
        default=state_dir() / "hook-router" / "events.db",
        help="path of the hook-router database, which can be missing"
        " (default: $XDG_STATE_HOME/hook-router/events.db)",
    )
    commands = parser.add_subparsers(dest="command", required=True)

    of_period = argparse.ArgumentParser(add_help=False)
    of_period.add_argument(
        "--since",
        type=period,
        default=DEFAULT_PERIOD,
        metavar="PERIOD",
        help="period up to now, such as 12h, 30d, or 2w (default: %(default)s)",
    )

    of_session = argparse.ArgumentParser(add_help=False)
    of_session.add_argument("--session", metavar="ID", help="cover only this session")

    of_projects = argparse.ArgumentParser(add_help=False)
    of_projects.add_argument(
        "--projects",
        type=Path,
        default=Path.home() / ".claude" / "projects",
        help="directory of the transcripts (default: ~/.claude/projects)",
    )

    groups = commands.add_parser(
        "groups",
        parents=[of_period, of_session],
        help="group the errors and the denials by message",
    )
    groups.add_argument("--limit", type=positive, default=20, help="groups to print")
    groups.add_argument(
        "--min-sessions", type=positive, default=2, help="sessions that a group needs"
    )
    groups.add_argument("--examples", type=positive, default=3, help="calls per group")
    groups.set_defaults(run=print_groups)

    corrections = commands.add_parser(
        "corrections",
        parents=[of_period],
        help="print the prompts around calls that the user rejected or interrupted",
    )
    corrections.add_argument("--limit", type=positive, default=40, help="entries to print")
    corrections.set_defaults(run=print_corrections)

    slow = commands.add_parser(
        "slow",
        parents=[of_period, of_session],
        help="list the calls that took the longest time",
    )
    slow.add_argument("--limit", type=positive, default=20, help="calls per list")
    slow.add_argument(
        "--min-seconds", type=positive, default=60, help="time that a call needs"
    )
    slow.set_defaults(run=print_slow)

    large = commands.add_parser(
        "large",
        parents=[of_period, of_session],
        help="list the calls whose results put the most tokens into the context",
    )
    large.add_argument("--limit", type=positive, default=20, help="calls to print")
    large.add_argument(
        "--min-tokens",
        type=positive,
        default=5000,
        help="estimated tokens that a result needs (default: %(default)s)",
    )
    large.add_argument("--tool", metavar="NAME", help="cover only this tool")
    large.set_defaults(run=print_large)

    sessions = commands.add_parser(
        "sessions",
        parents=[of_period, of_projects],
        help="list the sessions and the number of entries in each transcript",
    )
    sessions.set_defaults(run=print_sessions)

    transcript = commands.add_parser(
        "transcript",
        parents=[of_projects],
        help="print the entries of the main transcript of a session",
    )
    transcript.add_argument("session_id")
    transcript.add_argument(
        "--first", type=positive, default=1, metavar="N", help="number of the first entry"
    )
    transcript.add_argument(
        "--last",
        type=positive,
        metavar="N",
        help="number of the last entry (default: the last one of the transcript)",
    )
    transcript.add_argument(
        "--chars",
        type=positive,
        default=LINE,
        help="characters to print of each entry (default: %(default)s)",
    )
    transcript.set_defaults(run=print_transcript)

    excerpt = commands.add_parser(
        "excerpt", parents=[of_projects], help="print the transcript around one call"
    )
    excerpt.add_argument("tool_use_id")
    excerpt.add_argument(
        "--context", type=positive, default=4, help="entries before and after the call"
    )
    excerpt.set_defaults(run=print_excerpt)
    return parser.parse_args(argv)


def main(argv=None):
    args = parse(argv)
    try:
        with closing(connect(args.db)) as db:
            attach_events(db, args.events_db)
            args.run(args, db)
    except sqlite3.Error as err:
        fail(f"reading {args.db}: {err}")


if __name__ == "__main__":
    main()

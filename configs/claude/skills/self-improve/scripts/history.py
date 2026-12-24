#!/usr/bin/env python3
"""Find friction that recurs across past Claude Code sessions.

The script reads audit.db, the database that the claude-audit command
writes. Run claude-audit first, so that the database holds the latest
sessions. The script does not change the database.

The groups command groups the errors and the denials of a period by
their message. The group that most sessions hold comes first. Messages
that differ only in values such as a path, a number, or a quoted command
share one group. The command leaves out these calls and counts them in
its last lines:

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

The excerpt command prints the part of a transcript around one call.
The other two commands print the ID of each call that they list.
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
# The length of the message of a group. Two messages that differ only
# after it share a group.
MESSAGE = 200
# The length of each input, prompt, and transcript entry in the output.
INPUT = 160
PROMPT = 400
ENTRY = 600
# The length of the call and of its result in an excerpt.
CALL = 2000

ANSI = re.compile(r"\x1b\[[0-9;?]*[A-Za-z]?")
# The text that Claude Code puts before the message of a hook or a tool.
WRAPPER = re.compile(r"^(?:<tool_use_error>|\w+:\S+ hook error: )|</tool_use_error>$")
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


def default_db():
    state = os.environ.get("XDG_STATE_HOME") or Path.home() / ".local" / "state"
    return Path(state) / "claude-audit" / "audit.db"


def connect(path):
    if not path.is_file():
        fail(f"{path} does not exist. Run claude-audit to create it.")
    db = sqlite3.connect(f"{path.resolve().as_uri()}?mode=ro", uri=True)
    db.row_factory = sqlite3.Row
    return db


def cut(text, length):
    """Return text on one line, with at most length characters."""
    text = " ".join(text.split())
    return text if len(text) <= length else text[: length - 3] + "..."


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
    # The latest call of each session, with the latest session last.
    sessions: dict = field(default_factory=dict)
    first: str = ""
    last: str = ""

    def add(self, call):
        self.calls += 1
        self.tools[call["tool"]] += 1
        self.sessions.pop(call["session_id"], None)
        self.sessions[call["session_id"]] = call
        self.first = self.first or call["started_at"]
        self.last = call["started_at"]


def group_calls(db, start):
    """Group the errors since start.

    Returns the groups, with the group of the most sessions first, and
    the number of errors that do not name a problem.
    """
    calls = db.execute(
        f"SELECT * FROM tool_calls WHERE is_error AND started_at >= ? AND NOT {STOPPED}"
        " ORDER BY started_at, tool_use_id",
        (start,),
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


def print_groups(args, db):
    start = start_of(args.since)
    groups, unnamed = group_calls(db, start)
    recurring = [g for g in groups if len(g.sessions) >= args.min_sessions]
    shown = recurring[: args.limit]
    sessions = db.execute(
        "SELECT count(DISTINCT session_id) FROM tool_calls WHERE started_at >= ?", (start,)
    ).fetchone()[0]
    print(f"Errors and denials since {start[:10]}, in {sessions} sessions with tool calls.")
    for number, group in enumerate(shown, 1):
        tools = ", ".join(f"{tool} {count}" for tool, count in group.tools.most_common(5))
        print(
            f"\n{number}. sessions: {len(group.sessions)}, calls: {group.calls},"
            f" first: {group.first[:10]}, last: {group.last[:10]}, tools: {tools}"
        )
        print(f"   {group.message}")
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
        print(f"\n{number}. session: {call['session_id']}, project: {call['project']}")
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
        default=default_db(),
        help="path of the database (default: $XDG_STATE_HOME/claude-audit/audit.db)",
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

    groups = commands.add_parser(
        "groups", parents=[of_period], help="group the errors and the denials by message"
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

    excerpt = commands.add_parser("excerpt", help="print the transcript around one call")
    excerpt.add_argument("tool_use_id")
    excerpt.add_argument(
        "--context", type=positive, default=4, help="entries before and after the call"
    )
    excerpt.add_argument(
        "--projects",
        type=Path,
        default=Path.home() / ".claude" / "projects",
        help="directory of the transcripts (default: ~/.claude/projects)",
    )
    excerpt.set_defaults(run=print_excerpt)
    return parser.parse_args(argv)


def main(argv=None):
    args = parse(argv)
    try:
        with closing(connect(args.db)) as db:
            args.run(args, db)
    except sqlite3.Error as err:
        fail(f"reading {args.db}: {err}")


if __name__ == "__main__":
    main()

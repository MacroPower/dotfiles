"""Tests for history.py, the script of the self-improve history mode.

The tests create the databases with the schemas of claude-audit and
hook-router, which they read from the Go source of each tool. So a change
to a schema that breaks a query of history.py fails a test.

Run with: python3 test_history.py. `task py:test` runs them.
"""

import argparse
import contextlib
import io
import json
import re
import sqlite3
import string
import tempfile
import unittest
import unittest.mock
from datetime import UTC, datetime, timedelta
from pathlib import Path

import history

REPO = Path(__file__).resolve().parents[5]


def schema_of(source):
    """Return the schema in a Go source file under tools/."""
    return re.search(r"const schema = `(.*?)`", (REPO / "tools" / source).read_text(), re.S)[1]


SCHEMA = schema_of("claude-audit/store/store.go")
EVENTS_SCHEMA = schema_of("hook-router/events/events.go")

REJECTED = "The user doesn't want to proceed with this tool use."


def ago(**period):
    """Return a past time in the format of a transcript."""
    return (datetime.now(UTC) - timedelta(**period)).strftime("%Y-%m-%dT%H:%M:%S.000Z")


class NormalizeTest(unittest.TestCase):
    """Two reports of one problem get the same message."""

    CASES = {
        "prose-lint denial with another count of findings": (
            "PreToolUse:Bash hook error: prose-lint: 1 finding in the commit message."
            " Line numbers count from 1.\n<stdin>:1:2: Passive voice.",
            "prose-lint: 3 findings in the commit message."
            " Line numbers count from 1.\n<stdin>:9:4: Wall of text.",
            "prose-lint: <n> finding in the commit message. Line numbers count from <n>.",
        ),
        "path": (
            "robots.txt disallows this URL: /a/commits/main",
            "robots.txt disallows this URL: /b/c.html",
            "robots.txt disallows this URL: <path>",
        ),
        "URL": (
            'fetching URL: Get "https://a.example/x?y=1": deadline exceeded',
            'fetching URL: Get "https://b.example/": deadline exceeded',
            'fetching URL: Get "<url>": deadline exceeded',
        ),
        "quoted command": (
            "Foreground sleep is denied: `sleep 60` blocks this session for 60s.",
            "Foreground sleep is denied: `x; sleep 9` blocks this session for 9s.",
            "Foreground sleep is denied: <text> blocks this session for <n>s.",
        ),
        "plain word and quoted command": (
            "`sleep` is denied: `sleep 60; a` blocks",
            "`sleep` is denied: `sleep 5; b` blocks",
            "`sleep` is denied: <text> blocks",
        ),
        "command of a permission rule": (
            "Permission to use Bash with command ls\ncat 'x' has been denied.",
            "Permission to use Bash with command date has been denied.",
            "Permission to use Bash with command <command>",
        ),
        "detail after the first line": (
            "<tool_use_error>String to replace not found in file.\nString: a</tool_use_error>",
            "<tool_use_error>String to replace not found in file.\nString: b</tool_use_error>",
            "String to replace not found in file.",
        ),
        "tag that closes the first line": (
            "<tool_use_error>No changes to make.</tool_use_error>",
            "No changes to make.",
            "No changes to make.",
        ),
        "commit ID": (
            "fetching: couldn't find remote ref edee2f91616c",
            "fetching: couldn't find remote ref 0cb3a9d",
            "fetching: couldn't find remote ref <id>",
        ),
        "report for each bad value": (
            "Bad output: /findings/0: must have 'x', /findings/1: must have 'x'",
            "Bad output: /findings/0: must have 'x'",
            "Bad output: <path>: must have 'x'",
        ),
        "plural that ends in es": (
            "Found 2 matches of the string",
            "Found 1 match of the string",
            "Found <n> match of the string",
        ),
        "output before the problem": (
            "Exit code 2\nchecking 14 files\nls: cannot access '/a/b': No such file or directory",
            "Exit code 1\n\x1b[31mls: cannot access '/c d': No such file or directory\x1b[0m",
            "ls: cannot access <text>: No such file or directory",
        ),
    }

    def test_same_problem(self):
        for name, (a, b, want) in self.CASES.items():
            with self.subTest(name):
                self.assertEqual(history.normalize(history.problem(a)), want)
                self.assertEqual(history.normalize(history.problem(b)), want)

    def test_other_problem(self):
        cases = {
            "HTTP status": ("HTTP error: status 404", "HTTP error: status 403"),
            "plain word in backquotes": (
                "Do not invoke `spacectl` directly.",
                "Do not invoke `kubectl` directly.",
            ),
            "first line that introduces the next ones": (
                'InputValidationError: [\n{"code": "too_big"}\n]',
                'InputValidationError: [\n{"code": "invalid_type"}\n]',
            ),
        }
        for name, (a, b) in cases.items():
            with self.subTest(name):
                self.assertNotEqual(
                    history.normalize(history.problem(a)), history.normalize(history.problem(b))
                )

    def test_plain_word(self):
        """The text around a plain word in backquotes does not change."""
        for message in (
            "Do not invoke `spacectl` directly.",
            "The required parameter `path` is missing",
            "The required parameter `path` must not be empty",
            "Pass `name` or `path` to the tool",
        ):
            with self.subTest(message):
                self.assertEqual(history.normalize(message), message)

    def test_length(self):
        self.assertEqual(len(history.normalize(" ".join(string.ascii_letters) * 3)), history.MESSAGE)

    def test_no_problem(self):
        cases = {
            "search without a match": "Exit code 1",
            "diff that found a change": "Exit code 1\n-old line\n+new line",
            "code that holds the word error": "Exit code 1\n12:func Open() (*File, error) {",
            "no text": "",
        }
        for name, error in cases.items():
            with self.subTest(name):
                self.assertIsNone(history.problem(error))


class PeriodTest(unittest.TestCase):
    def test_period(self):
        for text, want in {
            "12h": timedelta(hours=12),
            "30d": timedelta(days=30),
            "2w": timedelta(weeks=2),
        }.items():
            with self.subTest(text):
                self.assertEqual(history.period(text), want)

    def test_invalid(self):
        for text in ("", "30", "d", "3m", "-1d", "99999999999d", "999999d"):
            with self.subTest(text), self.assertRaises(argparse.ArgumentTypeError):
                history.period(text)


class PositiveTest(unittest.TestCase):
    def test_positive(self):
        self.assertEqual(history.positive("3"), 3)

    def test_invalid(self):
        for text in ("0", "-1", "x", ""):
            with self.subTest(text), self.assertRaises(argparse.ArgumentTypeError):
                history.positive(text)


class DatabaseTestCase(unittest.TestCase):
    """Give each test an empty audit database and a projects directory.

    The event database exists only after a test calls create_events.
    """

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name)
        self.path = self.dir / "audit.db"
        self.events_path = self.dir / "events.db"
        self.db = sqlite3.connect(self.path, autocommit=True)
        self.addCleanup(self.db.close)
        self.db.executescript(SCHEMA)
        self.count = 0

    def call(
        self,
        error=None,
        *,
        session="s1",
        project="-repo",
        at=None,
        tool="Bash",
        kind=None,
        source=None,
        agent=None,
        seconds=1,
        chars=10,
    ):
        self.count += 1
        ref = f"toolu_{self.count}"
        self.db.execute(
            "INSERT INTO tool_calls (tool_use_id, session_id, project, agent_id, started_at,"
            " tool, input, seconds, is_error, error, denial_kind, permission_source, result_chars)"
            " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
            (
                ref,
                session,
                project,
                agent,
                at or ago(hours=1),
                tool,
                json.dumps({"command": f"input of {ref}"}),
                seconds,
                error is not None,
                error,
                kind,
                source,
                chars,
            ),
        )
        return ref

    def prompt(self, text, at, session="s1"):
        self.count += 1
        self.db.execute(
            "INSERT INTO prompts (uuid, session_id, project, timestamp, prompt)"
            " VALUES (?, ?, '-repo', ?, ?)",
            (f"p{self.count}", session, at, text),
        )

    def create_events(self):
        """Create the event database in the journal mode of hook-router."""
        self.events = sqlite3.connect(self.events_path, autocommit=True)
        self.addCleanup(self.events.close)
        self.events.execute("PRAGMA journal_mode = WAL")
        self.events.executescript(EVENTS_SCHEMA)

    def decision(self, ref, rule, pattern="", action="deny"):
        self.events.execute(
            "INSERT INTO decisions (session_id, agent_id, tool_use_id, tool, rule, pattern, action)"
            " VALUES ('s1', '', ?, 'Bash', ?, ?, ?)",
            (ref, rule, pattern, action),
        )

    def run_time(self, ref, duration_ms):
        self.events.execute(
            "INSERT INTO tool_calls (session_id, agent_id, tool_use_id, tool, duration_ms, result)"
            " VALUES ('s1', '', ?, 'Bash', ?, 'success')",
            (ref, duration_ms),
        )

    def run_history(self, *args):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            history.main(
                ["--db", str(self.path), "--events-db", str(self.events_path), *args]
            )
        return out.getvalue()


class GroupsTest(DatabaseTestCase):
    def test_counts_sessions(self):
        """The rank follows the sessions, not the calls."""
        for _ in range(5):
            self.call("HTTP error: status 404", session="s1", tool="mcp__fetch__fetch")
        self.call("HTTP error: status 404", session="s2", tool="mcp__fetch__fetch")
        for n, session in enumerate(("s1", "s2", "s3"), 1):
            self.call(
                f"prose-lint: {n} findings in the commit message.",
                session=session,
                kind="permission-rule",
                agent="a1" if n == 1 else None,
            )
        got = self.run_history("groups")
        self.assertIn("in 3 sessions with tool calls", got)
        self.assertRegex(
            got,
            r"\n1\. sessions: 3, calls: 3, .*tools: Bash 3\n"
            r"   prose-lint: <n> finding in the commit message\.\n",
        )
        self.assertRegex(
            got,
            r"\n2\. sessions: 2, calls: 6, .*tools: mcp__fetch__fetch 6\n"
            r"   HTTP error: status 404\n",
        )

    def test_tools_share_a_group(self):
        self.call("Non-ASCII characters in /a.", session="s1", tool="Write")
        self.call("Non-ASCII characters in /b.", session="s2", tool="Edit")
        self.assertRegex(
            self.run_history("groups"), r"1\. sessions: 2, calls: 2, .*tools: Write 1, Edit 1\n"
        )

    def test_examples(self):
        """Each example comes from another session, the latest one first."""
        for days in (5, 4, 3, 2):
            self.call("HTTP error: status 404", session=f"s{days}", at=ago(days=days))
        repeated = self.call("HTTP error: status 404", session="s5", at=ago(days=1))
        got = self.run_history("groups", "--examples", "3")
        self.assertEqual(re.findall(r"- (toolu_\d+)", got), [repeated, "toolu_4", "toolu_3"])
        self.assertIn('{"command": "input of toolu_5"}', got)
        self.assertIn(f"first: {ago(days=5)[:10]}, last: {ago(days=1)[:10]}", got)

    def test_projects(self):
        """The projects line counts sessions, and joins the worktrees."""
        for session, project in (
            ("s1", "-repos-app"),
            ("s1", "-repos-app"),
            ("s2", "-repos-app--worktrees-fix-a"),
            ("s3", "-repos-app--claude-worktrees-fix-b"),
            ("s4", "-repos-worktrees-tool"),
        ):
            self.call("HTTP error: status 404", session=session, project=project)
        self.assertIn(
            "\n   projects: -repos-app 3, -repos-worktrees-tool 1\n",
            self.run_history("groups"),
        )

    def test_period(self):
        """A call without --since covers the last 30 days."""
        for days, message in ((31, "too old"), (29, "in the period")):
            for session in ("s1", "s2"):
                self.call(message, session=session, at=ago(days=days))
        got = self.run_history("groups")
        self.assertIn("in the period", got)
        self.assertNotIn("too old", got)
        self.assertIn("too old", self.run_history("groups", "--since", "5w"))
        self.assertNotIn("in the period", self.run_history("groups", "--since", "4w"))

    def test_left_out(self):
        """The output counts the calls that it does not show."""
        for session in ("s1", "s2"):
            self.call("Exit code 1", session=session)
            self.call("first problem", session=session)
            self.call("second problem", session=session)
            self.call(REJECTED, session=session, kind="user-rejected")
            self.call(REJECTED, session=session, kind="user-rejected", source="user_reject")
            # A rule allowed these calls before something stopped them.
            self.call("[Skipped]", session=session, kind="cancelled", source="config")
            self.call("[Stopped]", session=session, kind="interrupted", source="config")
            self.call(None, session=session)
        self.call("one session", session="s1")
        got = self.run_history("groups", "--limit", "1")
        self.assertIn("1. sessions: 2, calls: 2", got)
        self.assertIn("first problem", got)
        self.assertNotIn("\n2. ", got)
        self.assertTrue(
            got.endswith(
                "Recurring groups not shown: 1\n"
                "Groups in fewer than 2 sessions: 1\n"
                "Errors without a line that names a problem: 2\n"
            ),
            got,
        )
        self.assertIn("one session", self.run_history("groups", "--min-sessions", "1"))

    def test_refused_without_an_answer(self):
        """A call that a rule refused is not one that the user rejected."""
        for session in ("s1", "s2"):
            self.call(
                "This command requires approval",
                session=session,
                kind="user-rejected",
                source="config",
            )
        self.assertRegex(
            self.run_history("groups"),
            r"\n1\. sessions: 2, calls: 2, .*\n   This command requires approval\n",
        )


    def test_session(self):
        """One session holds the errors of its subagents too."""
        self.call("first problem", session="s1")
        ref = self.call("second problem", session="s1", agent="a1")
        self.call("second problem", session="s2")
        self.call("third problem", session="s2")
        got = self.run_history("groups", "--session", "s1", "--min-sessions", "1")
        self.assertIn("in 1 sessions with tool calls", got)
        self.assertIn("first problem", got)
        self.assertRegex(got, rf"sessions: 1, calls: 1, .*\n   second problem\n.*\n   - {ref} ")
        self.assertNotIn("third problem", got)


class RulesTest(DatabaseTestCase):
    """The rules line of a group names the hook-router rules."""

    def test_denials(self):
        self.create_events()
        denied = [
            self.call(f"Denied by rule {n}.", session=f"s{n}", kind="permission-rule")
            for n in range(1, 5)
        ]
        self.decision(denied[0], "command-deny", "gh api")
        self.decision(denied[1], "command-deny", "gh api")
        self.decision(denied[2], "message-lint")
        # A PermissionRequest event does not carry the ID of its call.
        self.decision("", "unattended-prompt")
        self.assertRegex(
            self.run_history("groups"),
            r"\n1\. sessions: 4, calls: 4, .*\n"
            r"   Denied by rule <n>\.\n"
            r"   rules: command-deny \(gh api\) 2, message-lint 1\n"
            r"   projects: -repo 4\n"
            r"   - toolu_4 ",
        )

    def test_two_decisions(self):
        """A call with two decisions still counts as one call."""
        self.create_events()
        for session in ("s1", "s2"):
            ref = self.call("Denied.", session=session, kind="permission-rule")
            self.decision(ref, "message-lint")
            self.decision(ref, "message-lint")
        got = self.run_history("groups")
        self.assertIn("sessions: 2, calls: 2, ", got)
        self.assertIn("   rules: message-lint 2\n", got)

    def test_denial_without_a_kind(self):
        """A deny rule names a denial that the transcript does not mark."""
        self.create_events()
        for session in ("s1", "s2"):
            ref = self.call("Denied.", session=session)
            self.decision(ref, "message-lint")
            self.decision(ref, "mcp-ask", action="ask")
        self.assertRegex(self.run_history("groups"), r"\n   rules: .*\bmessage-lint\b")

    def test_ask(self):
        """An ask is behind an error only when the call was not approved."""
        self.create_events()
        for session in ("s1", "s2"):
            ref = self.call(
                "needs approval", session=session, kind="user-rejected", source="config"
            )
            self.decision(ref, "command-ask", "git push", action="ask")
            ref = self.call("HTTP error: status 404", session=session)
            self.decision(ref, "mcp-ask", action="ask")
            # A deny rule of the settings stops a call that a hook allowed.
            ref = self.call("denied by settings", session=session, kind="permission-rule")
            self.decision(ref, "sandbox-auto-allow", action="allow")
        got = self.run_history("groups")
        self.assertIn("   needs approval\n   rules: command-ask (git push) 2\n", got)
        self.assertEqual(got.count("rules:"), 1, got)

    def test_without_events(self):
        for session in ("s1", "s2"):
            self.call("Denied.", session=session, kind="permission-rule")
        got = self.run_history("groups")
        self.assertIn("sessions: 2, calls: 2, ", got)
        self.assertNotIn("rules:", got)
        self.assertFalse(self.events_path.exists())


class SlowTest(DatabaseTestCase):
    def lists(self, *args):
        """Return the time and the ID of each call in the two lists."""
        exact, bounds = self.run_history("slow", *args).split("\nUpper bounds")
        return [re.findall(r"^- (.*s) (toolu_\d+) ", text, re.M) for text in (exact, bounds)]

    def test_run_time(self):
        """The run time of hook-router replaces the time to the result."""
        self.create_events()
        waited = self.call(seconds=900)
        self.run_time(waited, 1500)
        slow = self.call(seconds=700)
        self.run_time(slow, 90_250)
        # A call with two run times is one entry, with the longer time.
        self.run_time(slow, 70_000)
        without_result = self.call(seconds=None)
        self.run_time(without_result, 120_000)
        without_duration = self.call(seconds=300)
        self.run_time(without_duration, None)
        not_recorded = self.call("Exit code 1", seconds=400)
        self.assertEqual(
            self.lists(),
            [
                [("120.0s", without_result), ("90.2s", slow)],
                [("at most 400.0s", not_recorded), ("at most 300.0s", without_duration)],
            ],
        )

    def test_without_events(self):
        ref = self.call(seconds=75)
        self.assertEqual(self.lists(), [[], [("at most 75.0s", ref)]])

    def test_project(self):
        self.call(seconds=75, project="-repos-app--worktrees-fix-a")
        self.assertIn(" session: s1 project: -repos-app Bash ", self.run_history("slow"))

    def test_calls_that_did_not_run(self):
        for kind in ("permission-rule", "user-rejected", "cancelled"):
            self.call("denied", kind=kind, seconds=500)
        for tool in ("AskUserQuestion", "ExitPlanMode"):
            self.call(tool=tool, seconds=500)
        interrupted = self.call("[Stopped]", kind="interrupted", seconds=500)
        self.assertEqual(self.lists(), [[], [("at most 500.0s", interrupted)]])

    def test_options(self):
        self.create_events()
        for seconds in (59, 60, 70, 80):
            self.call(seconds=seconds)
            self.run_time(self.call(seconds=999), seconds * 1000)
        self.call(seconds=500, at=ago(days=31))
        self.assertEqual([len(calls) for calls in self.lists()], [3, 3])
        self.assertEqual([len(calls) for calls in self.lists("--min-seconds", "80")], [1, 1])
        self.assertEqual([len(calls) for calls in self.lists("--since", "5w")], [3, 4])
        got = self.run_history("slow", "--limit", "1")
        self.assertEqual(re.findall(r"^- (.*?s) ", got, re.M), ["80.0s", "at most 80.0s"])
        self.assertEqual(got.count("Calls not shown: 2\n"), 2)

    def test_line(self):
        ref = self.call(seconds=75, tool="Bash", session="s7")
        self.assertIn(
            f"- at most 75.0s {ref} {ago(hours=1)[:10]} session: s7 project: -repo Bash"
            f' {{"command": "input of {ref}"}}\n',
            self.run_history("slow"),
        )

    def test_session(self):
        self.call(seconds=75, session="s1")
        ref = self.call(seconds=75, session="s2")
        self.assertEqual(self.lists("--session", "s2"), [[], [("at most 75.0s", ref)]])


class LargeTest(DatabaseTestCase):
    def ids(self, *args):
        return re.findall(r"^- ~.* (toolu_\d+) ", self.run_history("large", *args), re.M)

    def test_output(self):
        self.call(chars=24_000, tool="Read", session="s1")
        self.call(chars=36_000, tool="Read", session="s2", agent="a1")
        self.call(chars=48_000, session="s1", project="-repos-app--worktrees-fix-a")
        self.call(chars=11_999)
        self.call(chars=None)
        day = ago(hours=1)[:10]
        got = self.run_history("large", "--limit", "2")
        self.assertIn(
            "\nTotals by tool:\n"
            "- Read ~25.0k tokens, sessions: 2, calls: 2\n"
            "- Bash ~20.0k tokens, sessions: 1, calls: 1\n"
            "\nLargest results:\n"
            f"- ~20.0k tokens toolu_3 {day} session: s1 project: -repos-app Bash"
            ' {"command": "input of toolu_3"}\n'
            f"- ~15.0k tokens toolu_2 {day} session: s2 subagent project: -repo Read"
            ' {"command": "input of toolu_2"}\n'
            "Calls not shown: 1\n"
            "Results without a recorded size: 1\n",
            got,
        )

    def test_options(self):
        first = self.call(chars=12_000, session="s1")
        read = self.call(chars=24_000, session="s2", tool="Read")
        old = self.call(chars=36_000, session="s2", at=ago(days=31))
        self.assertEqual(self.ids(), [read, first])
        self.assertEqual(self.ids("--session", "s1"), [first])
        self.assertEqual(self.ids("--tool", "Read"), [read])
        self.assertEqual(self.ids("--min-tokens", "5001"), [read])
        self.assertEqual(self.ids("--since", "5w"), [old, read, first])


class CorrectionsTest(DatabaseTestCase):
    def test_prompts_beside_the_call(self):
        self.prompt("an old request", ago(hours=9))
        self.prompt("open a pull request", ago(hours=5))
        first = self.call(REJECTED, kind="user-rejected", at=ago(hours=4))
        second = self.call("[Stopped]", kind="interrupted", at=ago(hours=4))
        self.prompt("use the draft flag", ago(hours=3))
        self.prompt("a later request", ago(hours=2))
        self.prompt("another session", ago(hours=4), session="s2")
        got = self.run_history("corrections")
        self.assertRegex(
            got,
            r"\n1\. session: s1, project: -repo\n"
            r"   before: open a pull request\n"
            rf"   - {first} .*\n"
            rf"   - {second} .*\n"
            r"   after, .*: use the draft flag\n",
        )
        for other in ("an old request", "a later request", "another session", "\n2. "):
            self.assertNotIn(other, got)

    def test_said_in_the_dialog(self):
        self.call(
            f"{REJECTED} To tell you how to proceed, the user said:\nsplit\nthe plan",
            kind="user-rejected",
        )
        self.assertIn(
            "   said in the dialog: split the plan\n", self.run_history("corrections")
        )

    def test_other_calls(self):
        """Only a call that the user stopped leads to a correction."""
        self.call("denied", kind="permission-rule", at=ago(hours=2))
        self.call("[Skipped]", kind="cancelled", at=ago(hours=2))
        self.call("[Stopped]", kind="interrupted", agent="a1", at=ago(hours=2))
        self.call("Exit code 1", at=ago(hours=2))
        self.call("needs approval", kind="user-rejected", source="config", at=ago(hours=2))
        self.call("needs approval", kind="user-rejected", source="config", session="s2")
        self.call(REJECTED, kind="user-rejected", at=ago(days=31))
        self.prompt("a request", ago(hours=1))
        got = self.run_history("corrections")
        self.assertNotIn("a request", got)
        self.assertIn("Stopped calls without a later prompt: 0", got)

    def test_no_reply(self):
        self.prompt("the last prompt", ago(hours=2))
        self.call(REJECTED, kind="user-rejected", at=ago(hours=1))
        got = self.run_history("corrections")
        self.assertNotIn("the last prompt", got)
        self.assertIn("Stopped calls without a later prompt: 1", got)

    def test_limit(self):
        for hours in (6, 4, 2):
            self.call(REJECTED, kind="user-rejected", at=ago(hours=hours))
            self.prompt(f"reply {hours}", ago(hours=hours - 1))
        got = self.run_history("corrections", "--limit", "1")
        self.assertIn("reply 2", got)
        self.assertNotIn("reply 6", got)
        self.assertIn("Entries not shown: 2", got)


class ExcerptTest(DatabaseTestCase):
    def transcript(self, path, ref):
        """Write a transcript in which another result splits a call from its result."""

        def message(role, *blocks):
            return {"type": role, "message": {"role": role, "content": list(blocks)}}

        def result(tool_use_id, text):
            return {"type": "tool_result", "tool_use_id": tool_use_id, "content": text}

        lines = [
            {"type": "user", "message": {"role": "user", "content": "far before"}},
            message("assistant", {"type": "text", "text": "just before"}),
            message(
                "assistant",
                {"type": "tool_use", "id": ref, "name": "Bash", "input": {"command": "x"}},
            ),
            message("user", result("other", "between")),
            message("user", result(ref, [{"type": "text", "text": "the full error"}])),
            {"type": "system", "subtype": "turn_duration"},
            {
                "type": "attachment",
                "attachment": {"type": "queued_command", "prompt": "just after"},
            },
            message("assistant", {"type": "text", "text": "far after"}),
        ]
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("".join(json.dumps(line) + "\n" for line in lines) + '{"type"')

    def excerpt(self, ref, *args):
        return self.run_history("excerpt", ref, "--projects", str(self.dir), *args)

    def test_excerpt(self):
        agents = "-repo/s1/subagents"
        cases = {
            "main conversation": (None, "-repo/s1.jsonl"),
            "subagent": ("a1", f"{agents}/agent-a1.jsonl"),
            "subagent of a Workflow": ("a2", f"{agents}/workflows/wf_1/agent-a2.jsonl"),
        }
        for name, (agent, path) in cases.items():
            with self.subTest(name):
                ref = self.call("error", agent=agent)
                self.transcript(self.dir / path, ref)
                got = self.excerpt(ref, "--context", "1").splitlines()
                self.assertTrue(got[0].startswith(str(self.dir / path)), got[0])
                self.assertEqual(
                    got[1:],
                    [
                        "  assistant: just before",
                        '> call Bash: {"command": "x"}',
                        "> result: the full error",
                        "  user: just after",
                    ],
                )

    def test_errors(self):
        deleted = self.call("error", session="deleted")
        deleted_agent = self.call("error", session="deleted", agent="a1")
        missing = self.call("error", session="s1")
        self.transcript(self.dir / "-repo" / "s1.jsonl", "other call")
        for ref, want in {
            "unknown": "the database does not hold the call unknown",
            deleted: "deleted.jsonl does not exist. Claude Code deletes old transcripts",
            deleted_agent: "agent-a1.jsonl does not exist. Claude Code deletes old transcripts",
            missing: f"does not hold the call {missing}",
        }.items():
            with self.subTest(want), self.assertRaisesRegex(SystemExit, want):
                self.excerpt(ref)


class TranscriptTest(DatabaseTestCase):
    """The commands that read whole transcripts: transcript and sessions."""

    def write(self, count, session="s1", project="-repo"):
        """Write a transcript of count prompts, the first of which is long."""
        path = self.dir / project / f"{session}.jsonl"
        path.parent.mkdir(exist_ok=True)
        texts = ["x" * 1000, *(f"prompt {n}" for n in range(2, count + 1))]
        lines = [{"type": "user", "message": {"content": text}} for text in texts]
        # This line does not hold an entry.
        lines.append({"type": "system", "subtype": "turn_duration"})
        path.write_text("".join(json.dumps(line) + "\n" for line in lines))
        return path

    def transcript(self, *args):
        got = self.run_history("transcript", *args, "--projects", str(self.dir))
        return got.splitlines()

    def sessions(self, *args):
        got = self.run_history("sessions", *args, "--projects", str(self.dir))
        return got.splitlines()

    def test_range(self):
        path = self.write(30)
        self.call()
        got = self.transcript("s1", "--first", "10", "--last", "20")
        self.assertEqual(got[0], f"{path}, entries: 30")
        self.assertEqual(got[1:], [f"{n} user: prompt {n}" for n in range(10, 21)])
        self.assertEqual(self.transcript("s1", "--first", "30")[1:], ["30 user: prompt 30"])
        self.assertEqual(len(self.transcript("s1")), 31)

    def test_cut(self):
        self.write(1)
        self.call()
        self.assertEqual(self.transcript("s1")[1], f"1 user: {'x' * 297}...")
        self.assertEqual(self.transcript("s1", "--chars", "9")[1], "1 user: xxxxxx...")
        self.assertEqual(self.transcript("s1", "--chars", "1")[1], "1 user: .")

    def test_calls(self):
        """The line of a call and the line of its result hold its ID."""
        ref = self.call()
        use = {"type": "tool_use", "id": ref, "name": "Bash", "input": {"command": "x"}}
        result = {"type": "tool_result", "tool_use_id": ref, "content": "a\nb"}
        path = self.write(1)
        path.write_text(
            json.dumps({"type": "assistant", "message": {"content": [use]}})
            + "\n"
            + json.dumps({"type": "user", "message": {"content": [result]}})
        )
        self.assertEqual(
            self.transcript("s1")[1:],
            [f'1 call Bash {ref}: {{"command": "x"}}', f"2 result {ref}: a b"],
        )

    def test_errors(self):
        self.call(session="deleted")
        for session, want in {
            "unknown": "the database does not hold the session unknown",
            "deleted": "deleted.jsonl does not exist. Claude Code deletes old transcripts",
        }.items():
            with self.subTest(session), self.assertRaisesRegex(SystemExit, want):
                self.transcript(session)

    def test_sessions(self):
        """The list holds the latest session first, and leaves out a lost transcript."""
        worktree = "-repo--worktrees-fix-a"
        self.write(3, "s1", worktree)
        self.write(5, "s2")
        self.write(7, "old")
        # The last call of a session sets its place, also when a subagent made it.
        self.call(session="s1", project=worktree, at=ago(hours=9))
        self.call(session="s1", project=worktree, at=ago(hours=2), agent="a1")
        self.prompt("a session without a call", ago(hours=5), session="s2")
        self.call(session="lost", at=ago(hours=3))
        self.call(session="old", at=ago(days=31))
        got = self.sessions()
        self.assertEqual(
            got[0],
            f"Sessions since {ago(days=30)[:10]}: 2, entries: 8,"
            " sessions without a transcript file: 1",
        )
        self.assertRegex(got[1], r"^- s1 entries: 3, last: \S+, project: -repo$")
        self.assertRegex(got[2], r"^- s2 entries: 5, last: \S+, project: -repo$")
        self.assertEqual(len(got), 3)
        self.assertIn(": 3, entries: 15,", self.sessions("--since", "5w")[0])

    def test_same_count(self):
        """Both commands count the entries of a transcript in the same way."""
        counts = {"s1": 3, "s2": 5}
        for session, count in counts.items():
            self.write(count, session)
            self.call(session=session)
        first, *lines = self.sessions()
        for line in lines:
            session, count = re.match(r"- (\S+) entries: (\d+),", line).groups()
            self.assertRegex(self.transcript(session)[0], rf", entries: {count}$")
            self.assertEqual(int(count), counts.pop(session))
        self.assertEqual(counts, {})
        self.assertIn(" entries: 8,", first)


class DatabaseTest(DatabaseTestCase):
    def test_missing(self):
        self.path = self.dir / "none.db"
        with self.assertRaisesRegex(SystemExit, "Run claude-audit"):
            self.run_history("groups")
        self.assertFalse(self.path.exists())

    def test_not_a_database(self):
        self.path = self.dir / "text.db"
        self.path.write_text("This text is not a database.\n" * 100)
        with self.assertRaisesRegex(SystemExit, r"reading .*text\.db: file is not a database"):
            self.run_history("groups")
        self.create_events()
        with self.assertRaisesRegex(SystemExit, r"reading .*text\.db: file is not a database"):
            self.run_history("groups")

    def test_events_not_a_database(self):
        self.events_path.write_text("This text is not a database.\n" * 100)
        with self.assertRaisesRegex(SystemExit, r"reading .*events\.db: file is not a database"):
            self.run_history("groups")

    def test_events_without_tables(self):
        self.events_path.touch()
        with self.assertRaisesRegex(SystemExit, r"reading .*events\.db: no such table"):
            self.run_history("groups")

    def test_events_not_open_elsewhere(self):
        """The script reads the event database after its last writer closed it."""
        self.create_events()
        self.run_time(self.call(), 90_000)
        self.events.close()
        self.assertIn("- 90.0s toolu_1 ", self.run_history("slow"))

    def test_path_with_reserved_characters(self):
        self.create_events()
        self.run_time(self.call(), 90_000)
        for name, db in (("a?b#c%20.db", self.db), ("d?e#f%20.db", self.events)):
            db.execute("VACUUM INTO ?", (str(self.dir / name),))
        self.path = self.dir / "a?b#c%20.db"
        self.events_path = self.dir / "d?e#f%20.db"
        self.assertIn("- 90.0s toolu_1 ", self.run_history("slow"))

    def test_default_paths(self):
        """Without flags, the script reads both databases of XDG_STATE_HOME."""
        self.create_events()
        self.run_time(self.call(), 90_000)
        for name, db in (
            ("claude-audit/audit.db", self.db),
            ("hook-router/events.db", self.events),
        ):
            (self.dir / name).parent.mkdir()
            db.execute("VACUUM INTO ?", (str(self.dir / name),))
        out = io.StringIO()
        with (
            unittest.mock.patch.dict("os.environ", XDG_STATE_HOME=str(self.dir)),
            contextlib.redirect_stdout(out),
        ):
            history.main(["slow"])
        self.assertIn("- 90.0s toolu_1 ", out.getvalue())


if __name__ == "__main__":
    unittest.main()

"""Tests for history.py, the script of the self-improve history mode.

The tests create the database with the schema of claude-audit, which
they read from the Go source of its store package. So a change to that
schema that breaks a query of history.py fails a test.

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
from datetime import UTC, datetime, timedelta
from pathlib import Path

import history

REPO = Path(__file__).resolve().parents[5]
STORE = REPO / "tools" / "claude-audit" / "store" / "store.go"
SCHEMA = re.search(r"const schema = `(.*?)`", STORE.read_text(), re.S)[1]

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
    """Give each test an empty audit database and a projects directory."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name)
        self.path = self.dir / "audit.db"
        self.db = sqlite3.connect(self.path, autocommit=True)
        self.addCleanup(self.db.close)
        self.db.executescript(SCHEMA)
        self.count = 0

    def call(
        self,
        error=None,
        *,
        session="s1",
        at=None,
        tool="Bash",
        kind=None,
        source=None,
        agent=None,
    ):
        self.count += 1
        ref = f"toolu_{self.count}"
        self.db.execute(
            "INSERT INTO tool_calls (tool_use_id, session_id, project, agent_id, started_at,"
            " tool, input, seconds, is_error, error, denial_kind, permission_source)"
            " VALUES (?, ?, '-repo', ?, ?, ?, ?, 1, ?, ?, ?, ?)",
            (
                ref,
                session,
                agent,
                at or ago(hours=1),
                tool,
                json.dumps({"command": f"input of {ref}"}),
                error is not None,
                error,
                kind,
                source,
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

    def run_history(self, *args):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            history.main(["--db", str(self.path), *args])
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


class DatabaseTest(DatabaseTestCase):
    def test_missing(self):
        self.path = self.dir / "none.db"
        with self.assertRaisesRegex(SystemExit, "Run claude-audit"):
            self.run_history("groups")
        self.assertFalse(self.path.exists())

    def test_not_a_database(self):
        self.path = self.dir / "text.db"
        self.path.write_text("This text is not a database.\n" * 100)
        with self.assertRaisesRegex(SystemExit, "reading .*: file is not a database"):
            self.run_history("groups")

    def test_path_with_reserved_characters(self):
        self.db.execute("VACUUM INTO ?", (str(self.dir / "a?b#c%20.db"),))
        self.path = self.dir / "a?b#c%20.db"
        self.assertIn("in 0 sessions", self.run_history("groups"))


if __name__ == "__main__":
    unittest.main()

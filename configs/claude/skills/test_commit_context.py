"""Tests for the commands of the commit, commit-push-pr, and wm-merge skills.

Claude Code runs each !`command` of a skill before it loads the skill,
and the load fails when one command exits nonzero. The tests run the
commands of the Context section of each skill in temporary repositories
that hold a staged change and an unstaged one. They also fail when a
skill holds a command that they do not run, or when no rule of its
allowed-tools list covers a run of show_diff.py.

The tests also run show_diff.py, which prints the diffs of the skills,
on diffs that exceed its limit.

The tests also run the example command that creates a branch in
commit-push-pr. They check that a Bash(prefix:*) rule of its
allowed-tools list starts that command. They do not cover the
permission check that Claude Code runs on each command.

Run with: python3 test_commit_context.py. `task py:test` runs them.
"""

import os
import re
import shlex
import subprocess
import tempfile
import unittest
from pathlib import Path

SKILLS = Path(__file__).resolve().parent
SKILL_NAMES = ("commit", "commit-push-pr")
# wm-merge comes from upstream, and it shows one diff against HEAD.
DIFF_SKILL_NAMES = (*SKILL_NAMES, "wm-merge")
SHOW_DIFF = SKILLS / "commit" / "scripts" / "show_diff.py"
# Claude Code runs each !`command` that starts a line or follows a space,
# and each block that a ```! fence opens.
SUBSTITUTION = re.compile(r"(?<!\S)!`[^`]+`|```!")
MAX_CHARS = int(re.search(r"^MAX_CHARS = (\w+)$", SHOW_DIFF.read_text(), re.MULTILINE)[1])


def skill_text(skill):
    """Return SKILL.md with the substitution that Claude Code makes."""
    text = (SKILLS / skill / "SKILL.md").read_text()
    return text.replace("${CLAUDE_SKILL_DIR}", str(SKILLS / skill))


def context_commands(skill):
    """Map each label of the Context section of a skill to its command."""
    section = re.split(r"\n##+ Context\n", skill_text(skill))[1]
    section = re.split(r"\n##+ ", section)[0]
    return dict(re.findall(r"^- (.+?): !`([^`]+)`$", section, re.MULTILINE))


def allowed_bash_prefixes(skill):
    """Return the prefix of each Bash(prefix:*) rule that a skill allows."""
    frontmatter = skill_text(skill).split("\n---\n", 1)[0]
    return re.findall(r"^  - Bash\((.+):\*\)$", frontmatter, re.MULTILINE)


class RepoTestCase(unittest.TestCase):
    """Give each test an empty repository on the branch main."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.repo = Path(tmp.name)
        # A git hook sets variables such as GIT_DIR, which point git at
        # the repository of the hook.
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        self.env.update(
            HOME=tmp.name,
            XDG_CONFIG_HOME=tmp.name,
            GIT_CONFIG_NOSYSTEM="1",
            GIT_AUTHOR_NAME="Test",
            GIT_AUTHOR_EMAIL="test@example.com",
            GIT_COMMITTER_NAME="Test",
            GIT_COMMITTER_EMAIL="test@example.com",
        )
        self.run_command("git init -q -b main")

    def run_command(self, command):
        result = subprocess.run(
            ["bash", "-c", command],
            cwd=self.repo,
            env=self.env,
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(result.returncode, 0, f"{command}: {result.stderr}")
        return result.stdout

    def write_files(self, files):
        """Write each path of files, relative to the repository."""
        for name, text in files.items():
            path = self.repo / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)

    def commit_files(self, files):
        self.write_files(files)
        self.run_command("git add -A && git commit -q -m files")


class ContextCommandsTest(RepoTestCase):
    def change_file(self):
        """Stage one line of a file, then add a line that remains unstaged."""
        path = self.repo / "file"
        path.write_text("staged line\n")
        self.run_command("git add file")
        path.write_text("staged line\nunstaged line\n")

    def context(self, skill):
        """Run each context command of a skill and map its label to the output."""
        commands = context_commands(skill)
        return {label: self.run_command(cmd) for label, cmd in commands.items()}

    def assert_diffs(self, context):
        self.assertIn("+staged line", context["Staged changes"])
        self.assertNotIn("+unstaged line", context["Staged changes"])
        self.assertIn("+unstaged line", context["Unstaged changes"])
        self.assertNotIn("+staged line", context["Unstaged changes"])

    def test_every_command_is_a_context_command(self):
        # The other tests run only what context_commands returns.
        for skill in DIFF_SKILL_NAMES:
            with self.subTest(skill=skill):
                found = SUBSTITUTION.findall(skill_text(skill))
                self.assertEqual(len(context_commands(skill)), len(found), found)

    def test_diff_commands_are_allowed(self):
        # Claude Code does not load a skill with a command that needs an
        # approval. It needs one for each command that is not read-only.
        for skill in SKILL_NAMES:
            prefixes = allowed_bash_prefixes(skill)
            for command in context_commands(skill).values():
                if command.startswith("git "):
                    continue
                with self.subTest(skill=skill, command=command):
                    allowed = any(f"{command} ".startswith(f"{p} ") for p in prefixes)
                    self.assertTrue(allowed, f"not covered by {prefixes}")

    def test_every_skill_limits_its_diffs(self):
        self.commit_files({"file": "old\n"})
        self.write_files({"file": "staged\n" * MAX_CHARS})
        self.run_command("git add file")
        self.write_files({"file": "unstaged\n" * MAX_CHARS})
        for skill in DIFF_SKILL_NAMES:
            for label, output in self.context(skill).items():
                with self.subTest(skill=skill, label=label):
                    self.assertLess(len(output), 2000)

    def test_wm_merge_shows_staged_and_unstaged_changes(self):
        self.commit_files({"file": "old\n"})
        self.change_file()
        context = self.context("wm-merge")
        diff = context["Current git diff (staged and unstaged changes)"]
        self.assertIn("-old\n+staged line\n+unstaged line\n", diff)

    def test_repo_without_commits(self):
        self.change_file()
        for skill in SKILL_NAMES:
            with self.subTest(skill=skill):
                context = self.context(skill)
                self.assert_diffs(context)
                self.assertEqual(context["Recent commits"], "")

    def test_repo_with_commits(self):
        for number in range(1, 12):
            self.run_command(f"git commit -q --allow-empty -m 'commit {number:02}'")
        self.run_command("git switch -q -c other")
        self.run_command("git commit -q --allow-empty -m 'other branch'")
        self.run_command("git switch -q main")
        self.change_file()
        want = [f"commit {number:02}" for number in range(11, 1, -1)]
        for skill in SKILL_NAMES:
            with self.subTest(skill=skill):
                context = self.context(skill)
                self.assert_diffs(context)
                log = context["Recent commits"].splitlines()
                self.assertEqual([line.split(" ", 1)[1] for line in log], want)


class ShowDiffTest(RepoTestCase):
    LONG = "line\n" * MAX_CHARS

    def show_diff(self, *args, cwd="."):
        return self.run_command(shlex.join(["cd", cwd]) + f" && {SHOW_DIFF} {shlex.join(args)}")

    def assert_summary_names(self, output, *names):
        summary = output.split("\n\n", 1)[0]
        for name in names:
            self.assertRegex(summary, rf"(?m)^ {re.escape(name)} +\|")

    def test_no_change_prints_nothing(self):
        self.commit_files({"file": "old\n"})
        self.assertEqual(self.show_diff(), "")

    def test_small_diff_is_whole(self):
        # A small diff includes the lockfiles.
        self.commit_files({"file": "# a comment\ncode\n", "flake.lock": "old\n"})
        self.write_files({"file": "code\n", "flake.lock": "new\n"})
        output = self.show_diff()
        self.assert_summary_names(output, "file", "flake.lock")
        self.assertTrue(output.endswith("\n\n" + self.run_command("git diff")), output)
        self.assertIn("-# a comment\n", output)
        self.assertIn("+new\n", output)

    def test_limit(self):
        self.commit_files({"file": ""})
        self.write_files({"file": "x\n"})
        extra = MAX_CHARS - len(self.run_command("git diff"))
        self.write_files({"file": "x" * (extra + 1) + "\n"})
        self.assertIn("+xx", self.show_diff())
        self.write_files({"file": "x" * (extra + 2) + "\n"})
        self.assertNotIn("+xx", self.show_diff())

    def test_large_diff_shows_the_summary_and_the_command(self):
        name = "/".join(["a long directory name"] * 6 + ["file"])
        self.commit_files({name: "", "café": "old\n"})
        self.write_files({name: self.LONG, "café": "new\n"})
        self.run_command("git add -A")
        output = self.show_diff("--cached")
        self.assert_summary_names(output, name, "café")
        self.assertNotIn("+line", output)
        self.assertNotIn("+new", output)
        self.assertLess(len(output), 2000)
        # The command of the note reads a path of the summary, also from
        # another directory than the root.
        command = re.search(r"`(git diff --cached [^`]+)`", output)[1]
        command = command.replace("<path>", "café")
        directory = shlex.quote(name.split("/")[0])
        self.assertIn("+new\n", self.run_command(f"cd {directory} && {command}"))

    def test_large_diff_shows_the_command_for_a_rename(self):
        lines = [f"line {number}\n" for number in range(3000)]
        for large in ("large", "flake.lock"):
            with self.subTest(large=large):
                old, new = f"{large}.d/old.py", f"{large}.d/new.py"
                self.commit_files({old: "".join(lines), large: "old\n"})
                self.write_files({large: self.LONG})
                self.run_command("git add -A")
                self.assertNotIn("<old path>", self.show_diff("--cached"))

                self.run_command(f"git mv {old} {new}")
                self.write_files({new: "".join(["edited\n", *lines[1:]])})
                self.run_command("git add -A")
                output = self.show_diff("--cached")
                self.assert_summary_names(output, f"{large}.d/{{old.py => new.py}}")
                command = re.search(r"`(git diff [^`]+<old path>[^`]+)`", output)[1]
                command = command.replace("<old path>", old).replace("<new path>", new)
                diff = self.run_command(command)
                self.assertIn(f"rename from {old}\n", diff)
                self.assertIn("-line 0\n+edited\n", diff)
                self.assertLess(len(diff), 1000)
                self.run_command("git commit -q -m rename")

    def test_large_diff_leaves_out_lockfiles_and_generated_files(self):
        left_out = ["go.sum", "sub/Cargo.lock", "sub/package-lock.json", "a.gen", "sub/b.pb"]
        attributes = "*.gen linguist-generated\n*.pb linguist-generated=true\n"
        self.commit_files(
            {".gitattributes": attributes, "code": "old\n", "sub/code": "old\n"}
            | dict.fromkeys(left_out, "")
        )
        self.write_files(
            {"code": "new\n", "sub/code": "new\n"} | dict.fromkeys(left_out, self.LONG)
        )
        for args in ([], ["HEAD"], ["--cached"]):
            if args == ["--cached"]:
                self.run_command("git add -A")
            for cwd in (".", "sub"):
                with self.subTest(args=args, cwd=cwd):
                    output = self.show_diff(*args, cwd=cwd)
                    self.assert_summary_names(output, "code", "sub/code", *left_out)
                    self.assertIn("leaves out the lockfiles", output)
                    shown = re.findall(r"^diff --git a/(\S+)", output, re.MULTILINE)
                    self.assertEqual(shown, ["code", "sub/code"])

    def test_large_diff_of_lockfiles_only_shows_the_summary(self):
        self.commit_files({"flake.lock": ""})
        self.write_files({"flake.lock": self.LONG})
        output = self.show_diff()
        self.assert_summary_names(output, "flake.lock")
        self.assertIn("only the summary is shown", output)

    def test_text_that_is_not_utf8(self):
        self.commit_files({"file": "old\n"})
        (self.repo / "file").write_bytes(b"caf\xe9\n")
        self.assertIn("+caf\ufffd\n", self.show_diff())

    def test_git_failure_fails_the_script(self):
        result = subprocess.run(
            [SHOW_DIFF, "no-such-revision"],
            cwd=self.repo,
            env=self.env,
            capture_output=True,
            check=False,
        )
        self.assertEqual(result.returncode, 128)


class BranchCommandTest(RepoTestCase):
    def test_example_is_allowed_and_creates_the_branch(self):
        text = skill_text("commit-push-pr")
        example = re.search(r"such as `(git [^`]+ (\S+/\S+))`", text)
        self.assertIsNotNone(example, "no example command creates a branch")
        command, branch = example.groups()
        prefixes = allowed_bash_prefixes("commit-push-pr")
        allowed = any(command.startswith(f"{prefix} ") for prefix in prefixes)
        self.assertTrue(allowed, f"{command} starts with none of {prefixes}")
        self.run_command(command)
        current = self.run_command("git branch --show-current")
        self.assertEqual(current.strip(), branch)


if __name__ == "__main__":
    unittest.main()

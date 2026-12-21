"""Tests for the commands of the commit and commit-push-pr skills.

Claude Code runs each !`command` of a skill before it loads the skill,
and the load fails when one command exits nonzero. The tests run the
commands of the Context section of each skill in temporary repositories
that hold a staged change and an unstaged one. They also fail when a
skill holds a command that they do not run.

The tests also run the example command that creates a branch in
commit-push-pr. They check that a Bash(prefix:*) rule of its
allowed-tools list starts that command. They do not cover the
permission check that Claude Code runs on each command.

Run with: python3 test_commit_context.py. No dagger check runs them.
"""

import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

SKILLS = Path(__file__).resolve().parent
SKILL_NAMES = ("commit", "commit-push-pr")
# Claude Code runs each !`command` that starts a line or follows a space,
# and each block that a ```! fence opens.
SUBSTITUTION = re.compile(r"(?<!\S)!`[^`]+`|```!")


def skill_text(skill):
    return (SKILLS / skill / "SKILL.md").read_text()


def context_commands(skill):
    """Map each label of the Context section of a skill to its command."""
    section = skill_text(skill).split("\n## Context\n", 1)[1].split("\n## ", 1)[0]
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
        for skill in SKILL_NAMES:
            with self.subTest(skill=skill):
                found = SUBSTITUTION.findall(skill_text(skill))
                self.assertEqual(len(context_commands(skill)), len(found), found)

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

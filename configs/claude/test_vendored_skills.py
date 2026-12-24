"""Tests for the list of vendored skills in vendored-skills.json.

The flake-upgrade skill reads each entry of the list to find what
changed upstream. The tests fail when an entry names a skill that the
repository does not hold, or when a field is missing, unknown, or
malformed. They do not reach the network, so they do not check that the
upstream repository holds the path and the revision of an entry.

Run with: python3 test_vendored_skills.py. `task py:test` runs them.
"""

import json
import re
import unittest
from pathlib import Path

CLAUDE = Path(__file__).resolve().parent
ROOT = CLAUDE.parents[1]
SKILLS = CLAUDE / "skills"
MANIFEST = CLAUDE / "vendored-skills.json"
UPGRADE_SKILL = ROOT / ".claude/skills/flake-upgrade/SKILL.md"

# The form of each field. Every entry holds the required fields.
REQUIRED = {
    "repo": r"https://github\.com/[\w.-]+/[\w.-]+",
    "path": r"[\w.-]+(/[\w.-]+)*",
    "revision": r"[0-9a-f]{40}",
}
OPTIONAL = {
    "package": r"[\w-]+",
    "updateScript": r"pkgs/[\w-]+-update\.sh",
}


class VendoredSkillsTest(unittest.TestCase):
    def setUp(self):
        self.entries = json.loads(MANIFEST.read_text())

    def test_entries_name_installed_skills(self):
        for name in self.entries:
            with self.subTest(skill=name):
                self.assertTrue((SKILLS / name / "SKILL.md").is_file())

    def test_fields(self):
        forms = REQUIRED | OPTIONAL
        for name, entry in self.entries.items():
            with self.subTest(skill=name):
                self.assertLessEqual(REQUIRED.keys(), entry.keys())
                self.assertLessEqual(entry.keys(), forms.keys())
                for field, value in entry.items():
                    self.assertRegex(value, rf"\A{forms[field]}\Z", field)

    def test_update_scripts_exist(self):
        for name, entry in self.entries.items():
            if "updateScript" in entry:
                with self.subTest(skill=name):
                    self.assertTrue((ROOT / entry["updateScript"]).is_file())

    def test_playwright_cli_revision_matches_package(self):
        """The skill files of playwright-cli come from the commit of its package."""
        package = (ROOT / "pkgs/playwright-cli.nix").read_text()
        revision = re.search(r'\brev = "([^"]+)"', package)[1]
        self.assertEqual(self.entries["playwright-cli"]["revision"], revision)

    def test_flake_upgrade_reads_the_list(self):
        self.assertIn(
            str(MANIFEST.relative_to(ROOT)), UPGRADE_SKILL.read_text()
        )


if __name__ == "__main__":
    unittest.main()

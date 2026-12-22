"""Tests for the `inventory` flake output of this repository and the
README table that inventory.jq makes from it.

The tests evaluate the flake with the real `nix`, so the first run
fetches the flake inputs that the store does not hold.

Run with: python3 test_inventory.py.
"""

import json
import subprocess
import unittest
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parents[2]
HOST = "terrarium-x86_64"


def nix_eval(attr: str) -> str:
    proc = subprocess.run(["nix", "eval", "--raw", f".#{attr}"], cwd=REPO_ROOT, capture_output=True, text=True)
    if proc.returncode != 0:
        raise AssertionError(f"nix eval of {attr} failed:\n{proc.stderr}")
    return proc.stdout


# Name of each inventory entry that
# test_lists_derived_packages_with_their_versions checks, and the
# attribute of the package that gives the entry its version. The helm
# wrapper also holds the Helm plugins.
VERSION_SOURCES = {
    "comma": "comma",
    "copilot-api-proxy": "copilot-api-proxy",
    "fira-code-symbols": "nerd-fonts.fira-code",
    "helm": "kubernetes-helm",
    "helm-diff": "kubernetes-helmPlugins.helm-diff",
    "helm-schema": "helm-schema",
    "helm-unittest": "kubernetes-helmPlugins.helm-unittest",
    "nix-index": "nix-index-unwrapped",
    "tflint": "tflint",
    "tfswitch": "tfswitch",
    "workmux": "workmux-bin",
}


class InventoryTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.inventory = nix_eval("inventory")

    def test_lists_derived_packages_with_their_versions(self) -> None:
        packages = json.loads(self.inventory)[HOST]["nixPackages"]
        for name, attr in VERSION_SOURCES.items():
            with self.subTest(name):
                versions = [p["version"] for p in packages if p["name"] == name]
                want = nix_eval(f"nixosConfigurations.{HOST}.pkgs.{attr}.version")
                self.assertEqual(versions, [want])

    def test_table_lists_carapace_once_with_its_version(self) -> None:
        # home-manager installs a wrapper named carapace-wrapped, which has
        # no version. The table merges it into the entry of the program.
        table = subprocess.run(
            ["jq", "-r", "-f", str(SCRIPT_DIR / "inventory.jq")],
            input=self.inventory,
            capture_output=True,
            text=True,
            check=True,
        ).stdout
        rows = [[cell.strip() for cell in line.split("|")[1:3]] for line in table.splitlines() if "carapace" in line]
        self.assertEqual(len(rows), 1, rows)
        name, version = rows[0]
        self.assertRegex(name, r"^\[carapace\]\(")
        self.assertEqual(version, nix_eval(f"nixosConfigurations.{HOST}.pkgs.carapace.version"))


if __name__ == "__main__":
    unittest.main()

"""Tests for the `inventory` flake output of this repository.

The tests evaluate the flake with the real `nix`, so the first run
fetches the flake inputs that the store does not hold.

Run with: python3 test_inventory.py.
"""

import json
import subprocess
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
HOST = "terrarium-x86_64"


def nix_eval(attr: str) -> str:
    proc = subprocess.run(["nix", "eval", "--raw", f".#{attr}"], cwd=REPO_ROOT, capture_output=True, text=True)
    if proc.returncode != 0:
        raise AssertionError(f"nix eval of {attr} failed:\n{proc.stderr}")
    return proc.stdout


class InventoryTest(unittest.TestCase):
    def test_lists_workmux_with_its_version(self) -> None:
        packages = json.loads(nix_eval("inventory"))[HOST]["nixPackages"]
        versions = [p["version"] for p in packages if p["name"] == "workmux"]
        want = nix_eval(f"nixosConfigurations.{HOST}.pkgs.workmux-bin.version")
        self.assertEqual(versions, [want])


if __name__ == "__main__":
    unittest.main()
